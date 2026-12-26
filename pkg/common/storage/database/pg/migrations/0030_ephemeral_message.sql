-- 0030 阅后即焚（Ephemeral Messages）与消息自动销毁
--
-- 设计要点：
--   1. 会话策略独立成表（im_conversation_lifecycle_policy），不复用 im_conversation.burn_duration：
--      im_conversation 是「每个用户一行」的会话状态表，而自动销毁策略在单聊里对双方必须一致。
--   2. 消息生命周期独立成表（im_message_lifecycle），主键就是 message_id：
--      与 im_message 一对一，但职责分离；消息正文的清除仍然走 im_message，不在本表存正文。
--   3. 群聊「阅读后逐成员计时」用 im_message_lifecycle_receipt 表达，不复用单条 expire_at。
--   4. 一次性媒体用 im_media_view_once，主键 (message_id, user_id)：每个接收者各一次。

create table if not exists im_conversation_lifecycle_policy (
    conversation_id   text        primary key,
    mode              text        not null default 'none',
    duration_seconds  integer     not null default 0,
    policy_version    integer     not null default 0,
    updated_by        text        not null default '',
    updated_at        timestamptz not null default now(),
    constraint im_conversation_lifecycle_policy_mode_chk
        check (mode in ('none', 'after_send', 'after_read', 'view_once')),
    constraint im_conversation_lifecycle_policy_duration_chk
        check (duration_seconds >= 0 and duration_seconds <= 2592000)
);

create table if not exists im_message_lifecycle (
    message_id        text        primary key,
    conversation_id   text        not null,
    seq               bigint      not null default 0,
    mode              text        not null,
    duration_seconds  integer     not null default 0,
    policy_version    integer     not null default 0,
    -- view_once 与「倒计时」是两种生命周期模式，这里显式分开表达，客户端不能只看 expire_at。
    view_once         boolean     not null default false,
    status            text        not null default 'active',
    read_at           timestamptz,
    expire_at         timestamptz,
    expired_at        timestamptz,
    content_purged    boolean     not null default false,
    created_at        timestamptz not null default now(),
    updated_at        timestamptz not null default now(),
    constraint im_message_lifecycle_mode_chk
        check (mode in ('none', 'after_send', 'after_read', 'view_once')),
    constraint im_message_lifecycle_status_chk
        check (status in ('active', 'expired', 'purged'))
);

-- 过期扫描的唯一入口：只关心 status='active' 且已经算出 expire_at 的行。
create index if not exists im_message_lifecycle_due_idx
    on im_message_lifecycle (expire_at)
    where status = 'active' and expire_at is not null;

create index if not exists im_message_lifecycle_conv_seq_idx
    on im_message_lifecycle (conversation_id, seq);

-- 群聊「阅读后逐成员计时」：一条消息 N 个接收者就是 N 行，读后各自倒计时。
create table if not exists im_message_lifecycle_receipt (
    message_id        text        not null,
    conversation_id   text        not null,
    user_id           text        not null,
    read_at           timestamptz not null,
    expire_at         timestamptz not null,
    expired_at        timestamptz,
    primary key (message_id, user_id)
);

create index if not exists im_message_lifecycle_receipt_due_idx
    on im_message_lifecycle_receipt (expire_at)
    where expired_at is null;

-- 一次性查看媒体：同一接收者对同一条消息只能成功打开一次。
create table if not exists im_media_view_once (
    message_id        text        not null,
    conversation_id   text        not null,
    user_id           text        not null,
    opened_at         timestamptz not null default now(),
    expires_at        timestamptz not null,
    access_status     text        not null default 'opened',
    revoked_at        timestamptz,
    primary key (message_id, user_id),
    constraint im_media_view_once_status_chk
        check (access_status in ('opened', 'revoked'))
);

create index if not exists im_media_view_once_expire_idx
    on im_media_view_once (expires_at);

-- 一次性查看的正文保险箱：
-- 消息行（im_message.content）里只留占位符，真实正文（含媒体地址）只存在这里，
-- 只有「首次打开」被服务端批准时才回一次。否则接收方直接读历史同步就能拿到地址，
-- 一次性查看会被彻底绕过。
create table if not exists im_view_once_payload (
    message_id  text        primary key,
    content     text        not null default '',
    created_at  timestamptz not null default now()
);