-- AIM Logto 统一认证与多设备登录（0012）
-- 背景：AIM 原先只有「用户 + Redis Token 白名单」这一层认证，没有账户中心映射、没有独立设备模型、
--       没有可轮的 Refresh Token，也没有 Web/Desktop 扫码授权。本迁移补齐持久化结构：
--   1) users 增加 account_id（Logto sub）。唯一、允许 NULL，历史用户不回填任何虚假值；
--   2) devices：独立设备模型，device_id 全局唯一，一台设备同一时间只绑定一个有效用户；
--   3) auth_sessions：AIM 会话（一个设备一次登录 = 一个会话），供 Token 声明与撤销使用；
--   4) auth_refresh_tokens：Refresh Token 只存 SHA-256 哈希，每次刷新轮换，旧记录保留用于重放检测；
--   5) auth_qr_logins：Web/Desktop 扫码登录状态机（WAITING→SCANNED→CONFIRMED→COMPLETED，
--      另有 REJECTED/EXPIRED/CANCELLED）。
-- 说明：不新建身份映射表，account_id 直接落在 users 上；不改动既有 IM 协议表。

-- ---------- 1. users.account_id ----------
alter table users add column if not exists account_id text;

comment on column users.account_id is 'Logto 账户唯一标识（sub），历史用户可能为空';

create unique index if not exists users_account_id_uidx
    on users (account_id)
 where account_id is not null;

-- ---------- 2. devices ----------
create table if not exists devices (
    id             text        primary key,
    user_id        text        not null,
    device_id      text        not null,
    device_type    text        not null,
    device_name    text        not null default '',
    platform       text        not null default '',
    os_version     text        not null default '',
    app_version    text        not null default '',
    status         text        not null default 'active',
    first_login_at timestamptz not null default now(),
    last_login_at  timestamptz not null default now(),
    last_active_at timestamptz not null default now(),
    created_at     timestamptz not null default now(),
    updated_at     timestamptz not null default now(),
    constraint devices_device_type_ck check (device_type in ('android', 'ios', 'web', 'desktop')),
    constraint devices_status_ck check (status in ('active', 'revoked'))
);

comment on table devices is 'AIM 登录设备；device_id 由客户端生成并持久化，全局唯一';
comment on column devices.id is 'AIM 内部设备主键，不对外暴露';
comment on column devices.status is 'active=可用，revoked=已被用户或管理端撤销';

create unique index if not exists devices_device_id_uidx on devices (device_id);
create index if not exists devices_user_id_idx on devices (user_id);

-- ---------- 3. auth_sessions ----------
create table if not exists auth_sessions (
    id              text        primary key,
    user_id         text        not null,
    device_id       text        not null,
    platform        text        not null,
    status          text        not null default 'active',
    created_at      timestamptz not null default now(),
    last_refresh_at timestamptz,
    expires_at      timestamptz not null,
    revoked_at      timestamptz,
    revoke_reason   text        not null default '',
    constraint auth_sessions_status_ck check (status in ('active', 'revoked', 'expired'))
);

comment on table auth_sessions is 'AIM 会话；撤销设备时按 device_id 批量置为 revoked';

create index if not exists auth_sessions_user_id_idx on auth_sessions (user_id);
create index if not exists auth_sessions_device_id_idx on auth_sessions (device_id);

-- ---------- 4. auth_refresh_tokens ----------
create table if not exists auth_refresh_tokens (
    id            text        primary key,
    session_id    text        not null,
    user_id       text        not null,
    device_id     text        not null,
    token_hash    text        not null,
    issued_at     timestamptz not null default now(),
    expires_at    timestamptz not null,
    used_at       timestamptz,
    rotated_to    text        not null default '',
    revoked_at    timestamptz,
    revoke_reason text        not null default ''
);

comment on table auth_refresh_tokens is 'Refresh Token 哈希表：只存 SHA-256 哈希，每次刷新轮换，旧 token 立即失效';

create unique index if not exists auth_refresh_tokens_hash_uidx on auth_refresh_tokens (token_hash);
create index if not exists auth_refresh_tokens_session_idx on auth_refresh_tokens (session_id);
create index if not exists auth_refresh_tokens_user_idx on auth_refresh_tokens (user_id);

-- ---------- 5. auth_qr_logins ----------
create table if not exists auth_qr_logins (
    qr_login_id      text        primary key,
    ticket           text        not null,
    status           text        not null default 'WAITING',
    user_id          text        not null default '',
    poll_secret_hash text        not null,
    device_id        text        not null default '',
    device_type      text        not null default '',
    device_name      text        not null default '',
    platform         text        not null default '',
    os_version       text        not null default '',
    app_version      text        not null default '',
    ip               text        not null default '',
    client_ua        text        not null default '',
    session_id       text        not null default '',
    created_at       timestamptz not null default now(),
    expires_at       timestamptz not null,
    scanned_at       timestamptz,
    confirmed_at     timestamptz,
    completed_at     timestamptz,
    rejected_at      timestamptz,
    cancelled_at     timestamptz,
    claimed_at       timestamptz,
    constraint auth_qr_logins_status_ck check (status in
        ('WAITING', 'SCANNED', 'CONFIRMED', 'COMPLETED', 'REJECTED', 'EXPIRED', 'CANCELLED'))
);

comment on table auth_qr_logins is 'Web/Desktop 扫码登录状态机；poll_secret 只存哈希，Token 只能领取一次';

create unique index if not exists auth_qr_logins_ticket_uidx on auth_qr_logins (ticket);
create index if not exists auth_qr_logins_expires_at_idx on auth_qr_logins (expires_at);
