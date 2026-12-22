-- 0015: QR 邀请凭证模块。
-- 原始 Token 只在创建时返回给客户端，数据库仅保存 SHA256(token) 十六进制摘要。
create table if not exists im_invite_code (
    id                bigserial    primary key,
    code_hash         varchar(64)  not null,
    invite_type       smallint     not null,
    creator_user_id   text         not null,
    target_id         text         not null,
    expire_at         bigint       not null default 0,
    usage_limit       integer      not null default 0,
    usage_count       integer      not null default 0,
    approval_required boolean      not null default false,
    status            smallint     not null default 1,
    created_at        bigint       not null,
    updated_at        bigint       not null,
    constraint im_invite_code_code_hash_uq unique (code_hash),
    constraint im_invite_code_type_ck check (invite_type in (1, 2)),
    constraint im_invite_code_status_ck check (status in (1, 2, 3, 4)),
    constraint im_invite_code_usage_ck check (usage_limit >= 0 and usage_count >= 0)
);

-- 个人邀请复用、刷新与列表查询。
create index if not exists im_invite_code_creator_type_status_idx
    on im_invite_code (creator_user_id, invite_type, status);
create index if not exists im_invite_code_creator_created_idx
    on im_invite_code (creator_user_id, created_at desc);
create index if not exists im_invite_code_target_idx
    on im_invite_code (invite_type, target_id, status);

-- 邀请使用审计 / 次数预占与补偿记录。
create table if not exists im_invite_usage (
    id          bigserial primary key,
    invite_id   bigint    not null references im_invite_code (id) on delete cascade,
    code_hash   varchar(64) not null,
    user_id     text      not null,
    action      text      not null,
    business_id text      not null default '',
    status      smallint  not null default 1,
    created_at  bigint    not null,
    updated_at  bigint    not null,
    constraint im_invite_usage_status_ck check (status in (1, 2, 3))
);
create index if not exists im_invite_usage_invite_idx on im_invite_usage (invite_id, created_at desc);
create index if not exists im_invite_usage_user_idx on im_invite_usage (user_id, created_at desc);

-- 群封禁记录：供 QR 入群校验使用。当前群管理模块尚未提供封禁接口，先建立数据源与校验路径。
create table if not exists im_group_ban (
    group_id   text   not null,
    user_id    text   not null,
    reason     text   not null default '',
    banned_by  text   not null default '',
    created_at bigint not null,
    primary key (group_id, user_id)
);