-- 0033_official_accounts.sql
-- AIM 官方账号平台（Official Accounts）P1 + P2 数据结构。
--
-- 设计要点：
--   1) 官方账号是独立业务主体（official_account_id, UUIDv7），不是特殊 im_user，
--      也不要求每个官方账号占用一个可登录的普通账号。各表通过 official_account_id 关联。
--   2) im_user_id 只是「消息传输身份」：复用既有消息/会话/未读/同步/Push 链路时，
--      服务端以该身份代发消息（MsgFrom=SysMsgType），客户端展示身份仍由官方账号接口解析。
--      AIM Team 预置账号直接复用 u_aim_team，不新建第二个 AIM Team。
--   3) 关注关系独立表，与好友关系无关；主键 (official_account_id, user_id) 保证幂等。
--   4) 广播按「任务 + 投递记录」建模，绝不向关注者写普通 IM 消息；
--      投递表主键 (broadcast_id, user_id) 是幂等兜底。
--   5) 审计日志只追加（无 update 接口），必须同时记录官方账号 ID 与实际操作人 ID。
--   6) menu / auto_reply 表为 P3 结构预留，本轮不提供 API，避免以后改表。
--
-- 回滚（仅测试库使用）：
--   drop table if exists im_official_account_auto_reply, im_official_account_menu,
--     im_official_account_report, im_official_account_audit_log,
--     im_official_account_broadcast_delivery, im_official_account_broadcast,
--     im_official_account_post, im_official_account_verification_record,
--     im_official_account_verification, im_official_account_follower,
--     im_official_account_member, im_official_account;

-- ---------- 1. 官方账号主体 ----------
create table if not exists im_official_account (
    official_account_id    text        primary key,
    username               text        not null,
    name                   text        not null,
    avatar_url             text        not null default '',
    description            text        not null default '',
    category               text        not null default 'BUSINESS',
    verification_status    text        not null default 'UNVERIFIED',
    account_status         text        not null default 'ACTIVE',
    owner_type             text        not null default 'PLATFORM',
    owner_id               text        not null default '',
    owner_name             text        not null default '',
    -- 消息传输身份（im_user.user_id）。空表示尚未开通私聊，服务端拒绝代发。
    im_user_id             text        not null default '',
    -- 能力开关（JSON）：post/broadcast/direct_message/auto_reply/menu/service_team/open_api/analytics
    -- 权限判断只看能力 + 成员角色，绝不依据 category 硬编码。
    capabilities           jsonb       not null default '{}'::jsonb,
    verified_at            timestamptz,
    verification_expires_at timestamptz,
    follower_count         bigint      not null default 0,
    post_count             bigint      not null default 0,
    recommended            boolean     not null default false,
    sort_weight            integer     not null default 0,
    created_by             text        not null default '',
    created_at             timestamptz not null default now(),
    updated_at             timestamptz not null default now(),
    constraint ck_im_official_account_category check (
        category in ('PLATFORM', 'BUSINESS', 'BRAND', 'MEDIA', 'ORGANIZATION', 'CREATOR')),
    constraint ck_im_official_account_verification check (
        verification_status in ('UNVERIFIED', 'PENDING', 'VERIFIED', 'REJECTED', 'EXPIRED', 'REVOKED')),
    constraint ck_im_official_account_status check (
        account_status in ('ACTIVE', 'DISABLED', 'ARCHIVED')),
    constraint ck_im_official_account_owner_type check (
        owner_type in ('PLATFORM', 'BUSINESS', 'ORGANIZATION', 'BRAND')),
    constraint ck_im_official_account_username_len check (char_length(username) between 3 and 32)
);

-- username 公开唯一（大小写不敏感由写入侧统一小写保证）
create unique index if not exists uk_im_official_account_username
    on im_official_account (lower(username));
-- 消息传输身份反查（客户端拿到 sendID 后解析官方身份）
create unique index if not exists uk_im_official_account_im_user
    on im_official_account (im_user_id) where im_user_id <> '';
create index if not exists idx_im_official_account_discover
    on im_official_account (account_status, verification_status, sort_weight desc, follower_count desc);
create index if not exists idx_im_official_account_category
    on im_official_account (account_status, category, follower_count desc);
create index if not exists idx_im_official_account_name_trgm
    on im_official_account (lower(name));
create index if not exists idx_im_official_account_owner
    on im_official_account (owner_type, owner_id);

-- ---------- 2. 成员与角色 ----------
create table if not exists im_official_account_member (
    official_account_id text        not null references im_official_account (official_account_id) on delete cascade,
    user_id             text        not null,
    role                text        not null default 'OPERATOR',
    status              text        not null default 'ACTIVE',
    invited_by          text        not null default '',
    created_at          timestamptz not null default now(),
    updated_at          timestamptz not null default now(),
    primary key (official_account_id, user_id),
    constraint ck_im_official_account_member_role check (
        role in ('OWNER', 'ADMIN', 'EDITOR', 'OPERATOR', 'ANALYST')),
    constraint ck_im_official_account_member_status check (status in ('ACTIVE', 'REVOKED'))
);
create index if not exists idx_im_official_account_member_user
    on im_official_account_member (user_id, status);

-- ---------- 3. 关注关系（与好友无关） ----------
create table if not exists im_official_account_follower (
    official_account_id text        not null references im_official_account (official_account_id) on delete cascade,
    user_id             text        not null,
    source              text        not null default '',
    -- 分类型通知偏好：{"post":true,"activity":true,"marketing":false,"announcement":true}
    notify_policy       jsonb       not null default '{"post":true,"activity":true,"marketing":false,"announcement":true}'::jsonb,
    followed_at         timestamptz not null default now(),
    updated_at          timestamptz not null default now(),
    primary key (official_account_id, user_id)
);
create index if not exists idx_im_official_account_follower_user
    on im_official_account_follower (user_id, followed_at desc);

-- ---------- 4. 认证申请与审核记录 ----------
create table if not exists im_official_account_verification (
    verification_id     text        primary key,
    official_account_id text        not null references im_official_account (official_account_id) on delete cascade,
    status              text        not null default 'PENDING',
    attempt_no          integer     not null default 1,
    legal_name          text        not null default '',
    contact_name        text        not null default '',
    contact_phone       text        not null default '',
    contact_email       text        not null default '',
    -- 材料只存对象存储 key / asset_id，不存短期签名 URL
    documents           jsonb       not null default '[]'::jsonb,
    reason              text        not null default '',
    submitted_by        text        not null default '',
    submitted_at        timestamptz not null default now(),
    reviewed_by         text        not null default '',
    reviewed_at         timestamptz,
    valid_until         timestamptz,
    constraint ck_im_official_account_verification_status check (
        status in ('PENDING', 'VERIFIED', 'REJECTED', 'EXPIRED', 'REVOKED'))
);
create index if not exists idx_im_official_account_verification_account
    on im_official_account_verification (official_account_id, submitted_at desc);
create index if not exists idx_im_official_account_verification_status
    on im_official_account_verification (status, submitted_at asc);

create table if not exists im_official_account_verification_record (
    record_id           text        primary key,
    official_account_id text        not null,
    verification_id     text        not null default '',
    action              text        not null,
    from_status         text        not null default '',
    to_status           text        not null default '',
    operator_id         text        not null default '',
    reason              text        not null default '',
    created_at          timestamptz not null default now(),
    constraint ck_im_official_account_verification_record_action check (
        action in ('SUBMIT', 'APPROVE', 'REJECT', 'REVOKE', 'EXPIRE'))
);
create index if not exists idx_im_official_account_verification_record_account
    on im_official_account_verification_record (official_account_id, created_at desc);

-- ---------- 5. 官方内容（动态 / 文章） ----------
create table if not exists im_official_account_post (
    post_id             text        primary key,
    official_account_id text        not null references im_official_account (official_account_id) on delete cascade,
    author_user_id      text        not null default '',
    title               text        not null default '',
    summary             text        not null default '',
    body                text        not null default '',
    content_type        text        not null default 'TEXT',
    -- 媒体只存 {"assetID":"...","objectKey":"...","type":"image","width":0,"height":0} 之类的稳定引用
    media               jsonb       not null default '[]'::jsonb,
    visibility          text        not null default 'PUBLIC',
    status              text        not null default 'DRAFT',
    is_broadcast_source boolean     not null default false,
    publish_at          timestamptz,
    created_at          timestamptz not null default now(),
    updated_at          timestamptz not null default now(),
    constraint ck_im_official_account_post_content_type check (
        content_type in ('TEXT', 'IMAGE', 'VIDEO', 'ARTICLE', 'ANNOUNCEMENT', 'ACTIVITY')),
    constraint ck_im_official_account_post_status check (
        status in ('DRAFT', 'PUBLISHED', 'SCHEDULED', 'WITHDRAWN', 'DELETED')),
    constraint ck_im_official_account_post_visibility check (visibility in ('PUBLIC', 'FOLLOWERS'))
);
create index if not exists idx_im_official_account_post_timeline
    on im_official_account_post (official_account_id, status, publish_at desc);
create index if not exists idx_im_official_account_post_published
    on im_official_account_post (status, publish_at desc, post_id);

-- ---------- 6. 广播任务与投递 ----------
create table if not exists im_official_account_broadcast (
    broadcast_id        text        primary key,
    official_account_id text        not null references im_official_account (official_account_id) on delete cascade,
    post_id             text        not null references im_official_account_post (post_id) on delete cascade,
    created_by          text        not null default '',
    -- 受众过滤：{"notify_key":"post","include_unverified":false}
    audience_filter     jsonb       not null default '{}'::jsonb,
    status              text        not null default 'DRAFT',
    total_targets       bigint      not null default 0,
    delivered_count     bigint      not null default 0,
    failed_count        bigint      not null default 0,
    skipped_count       bigint      not null default 0,
    last_error          text        not null default '',
    created_at          timestamptz not null default now(),
    started_at          timestamptz,
    finished_at         timestamptz,
    constraint ck_im_official_account_broadcast_status check (
        status in ('DRAFT', 'RUNNING', 'DONE', 'CANCELED', 'FAILED'))
);
create index if not exists idx_im_official_account_broadcast_account
    on im_official_account_broadcast (official_account_id, created_at desc);

create table if not exists im_official_account_broadcast_delivery (
    broadcast_id        text        not null references im_official_account_broadcast (broadcast_id) on delete cascade,
    official_account_id text        not null,
    user_id             text        not null,
    status              text        not null default 'PENDING',
    attempts            integer     not null default 0,
    last_error          text        not null default '',
    delivered_at        timestamptz,
    created_at          timestamptz not null default now(),
    primary key (broadcast_id, user_id),
    constraint ck_im_official_account_broadcast_delivery_status check (
        status in ('PENDING', 'DELIVERED', 'FAILED', 'SKIPPED'))
);
create index if not exists idx_im_official_account_broadcast_delivery_status
    on im_official_account_broadcast_delivery (broadcast_id, status);
create index if not exists idx_im_official_account_broadcast_delivery_user
    on im_official_account_broadcast_delivery (user_id, created_at desc);

-- ---------- 7. 审计日志（只追加） ----------
create table if not exists im_official_account_audit_log (
    log_id              text        primary key,
    official_account_id text        not null default '',
    actor_user_id       text        not null default '',
    actor_role          text        not null default '',
    action              text        not null,
    target_type         text        not null default '',
    target_id           text        not null default '',
    detail              jsonb       not null default '{}'::jsonb,
    source              text        not null default '',
    ip                  text        not null default '',
    user_agent          text        not null default '',
    created_at          timestamptz not null default now()
);
create index if not exists idx_im_official_account_audit_log_account
    on im_official_account_audit_log (official_account_id, created_at desc);
create index if not exists idx_im_official_account_audit_log_actor
    on im_official_account_audit_log (actor_user_id, created_at desc);

-- ---------- 8. 举报 ----------
create table if not exists im_official_account_report (
    report_id           text        primary key,
    official_account_id text        not null,
    post_id             text        not null default '',
    reporter_user_id    text        not null,
    reason              text        not null,
    detail              text        not null default '',
    status              text        not null default 'PENDING',
    handled_by          text        not null default '',
    handled_at          timestamptz,
    handle_note         text        not null default '',
    created_at          timestamptz not null default now(),
    constraint ck_im_official_account_report_status check (
        status in ('PENDING', 'REVIEWING', 'RESOLVED', 'REJECTED'))
);
create unique index if not exists uk_im_official_account_report_once
    on im_official_account_report (reporter_user_id, post_id) where post_id <> '';
create index if not exists idx_im_official_account_report_status
    on im_official_account_report (status, created_at asc);

-- ---------- 9. P3 结构预留（本轮无 API） ----------
create table if not exists im_official_account_menu (
    menu_id             text        primary key,
    official_account_id text        not null references im_official_account (official_account_id) on delete cascade,
    name                text        not null default '',
    image_asset         text        not null default '',
    areas               jsonb       not null default '[]'::jsonb,
    status              text        not null default 'DRAFT',
    active_from         timestamptz,
    active_to           timestamptz,
    created_at          timestamptz not null default now(),
    constraint ck_im_official_account_menu_status check (status in ('DRAFT', 'ACTIVE', 'INACTIVE'))
);

create table if not exists im_official_account_auto_reply (
    rule_id             text        primary key,
    official_account_id text        not null references im_official_account (official_account_id) on delete cascade,
    kind                text        not null default 'KEYWORD',
    keyword             text        not null default '',
    reply               jsonb       not null default '{}'::jsonb,
    priority            integer     not null default 0,
    enabled             boolean     not null default true,
    created_at          timestamptz not null default now(),
    constraint ck_im_official_account_auto_reply_kind check (
        kind in ('WELCOME', 'KEYWORD', 'DEFAULT', 'OFF_HOURS'))
);

-- ---------- 10. AIM Team 预置为平台官方账号 ----------
-- 复用 0031 已创建的 u_aim_team，不新建第二个 AIM Team；只补一条官方账号主体记录。
insert into im_official_account (
    official_account_id, username, name, avatar_url, description, category,
    verification_status, account_status, owner_type, owner_id, owner_name, im_user_id,
    capabilities, verified_at, recommended, sort_weight, created_by
) values (
    'oa_aim_team', 'aim_team', 'AIM 团队', '',
    'AIM 官方账号：产品公告、安全通知与功能更新。', 'PLATFORM',
    'VERIFIED', 'ACTIVE', 'PLATFORM', 'aim', 'AIM', 'u_aim_team',
    '{"post":true,"broadcast":true,"direct_message":true,"auto_reply":false,"menu":false,"service_team":false,"open_api":false,"analytics":true}'::jsonb,
    now(), true, 1000, 'system'
)
on conflict (official_account_id) do update
    set im_user_id  = excluded.im_user_id,
        category    = excluded.category,
        owner_type  = excluded.owner_type,
        updated_at  = now();

insert into im_official_account_member (official_account_id, user_id, role, status, invited_by)
values ('oa_aim_team', 'u_aim_team', 'OWNER', 'ACTIVE', 'system')
on conflict (official_account_id, user_id) do nothing;