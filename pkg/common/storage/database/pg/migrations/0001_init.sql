-- AIM PostgreSQL 19 初始 Schema（0001）
-- 目标：把原 MongoDB 文档模型转换为关系型模型。
-- 说明：
--   1) 高频查询/过滤/排序字段一律使用普通列；
--   2) JSONB 仅用于 options / offline_push / 版本增量日志等灵活结构；
--   3) 消息采用行式表（messages），不再使用“单文档 + 消息数组”。

-- ---------- 用户 ----------
create table if not exists users (
    user_id               text primary key,
    nickname              text        not null default '',
    face_url              text        not null default '',
    ex                    text        not null default '',
    app_manager_level     integer     not null default 0,
    global_recv_msg_opt   integer     not null default 0,
    create_time           timestamptz not null default now(),
    update_time           timestamptz not null default now()
);
create index if not exists users_nickname_idx on users (nickname);

-- ---------- 好友 ----------
create table if not exists friends (
    id               bigserial primary key,
    owner_user_id    text        not null,
    friend_user_id   text        not null,
    remark           text        not null default '',
    add_source       integer     not null default 0,
    operator_user_id text        not null default '',
    ex               text        not null default '',
    is_pinned        boolean     not null default false,
    create_time      timestamptz not null default now(),
    constraint friends_owner_friend_uq unique (owner_user_id, friend_user_id)
);
create index if not exists friends_friend_idx on friends (friend_user_id);

-- ---------- 好友申请 ----------
create table if not exists friend_requests (
    id               bigserial primary key,
    from_user_id     text        not null,
    to_user_id       text        not null,
    handle_result    integer     not null default 0,
    req_msg          text        not null default '',
    handler_user_id  text        not null default '',
    handle_msg       text        not null default '',
    ex               text        not null default '',
    create_time      timestamptz not null default now(),
    handle_time      timestamptz
);
create index if not exists friend_requests_to_idx on friend_requests (to_user_id, handle_result, create_time desc);
create index if not exists friend_requests_from_idx on friend_requests (from_user_id, create_time desc);

-- ---------- 黑名单 ----------
create table if not exists blacklist (
    owner_user_id    text        not null,
    block_user_id    text        not null,
    add_source       integer     not null default 0,
    operator_user_id text        not null default '',
    ex               text        not null default '',
    create_time      timestamptz not null default now(),
    primary key (owner_user_id, block_user_id)
);

-- ---------- 群组 ----------
create table if not exists groups (
    group_id                 text primary key,
    group_name               text        not null default '',
    notification             text        not null default '',
    introduction             text        not null default '',
    face_url                 text        not null default '',
    ex                       text        not null default '',
    status                   integer     not null default 0,
    creator_user_id          text        not null default '',
    group_type               integer     not null default 0,
    need_verification        integer     not null default 0,
    look_member_info         integer     not null default 0,
    apply_member_friend      integer     not null default 0,
    notification_user_id     text        not null default '',
    notification_update_time timestamptz,
    create_time              timestamptz not null default now()
);
create index if not exists groups_name_idx on groups (group_name);
create index if not exists groups_creator_idx on groups (creator_user_id);

create table if not exists group_members (
    group_id         text        not null,
    user_id          text        not null,
    nickname         text        not null default '',
    face_url         text        not null default '',
    role_level       integer     not null default 0,
    join_source      integer     not null default 0,
    inviter_user_id  text        not null default '',
    operator_user_id text        not null default '',
    ex               text        not null default '',
    join_time        timestamptz not null default now(),
    mute_end_time    timestamptz,
    primary key (group_id, user_id)
);
create index if not exists group_members_user_idx on group_members (user_id);

create table if not exists group_requests (
    id               bigserial primary key,
    user_id          text        not null,
    group_id         text        not null,
    handle_result    integer     not null default 0,
    req_msg          text        not null default '',
    handled_msg      text        not null default '',
    handle_user_id   text        not null default '',
    join_source      integer     not null default 0,
    inviter_user_id  text        not null default '',
    ex               text        not null default '',
    req_time         timestamptz not null default now(),
    handled_time     timestamptz
);
create index if not exists group_requests_group_idx on group_requests (group_id, handle_result, req_time desc);
create index if not exists group_requests_user_idx on group_requests (user_id, req_time desc);

-- ---------- 会话 ----------
create table if not exists conversations (
    owner_user_id            text        not null,
    conversation_id          text        not null,
    conversation_type        integer     not null default 0,
    user_id                  text        not null default '',
    group_id                 text        not null default '',
    recv_msg_opt             integer     not null default 0,
    is_pinned                boolean     not null default false,
    is_private_chat          boolean     not null default false,
    burn_duration            integer     not null default 0,
    group_at_type            integer     not null default 0,
    attached_info            text        not null default '',
    ex                       text        not null default '',
    max_seq                  bigint      not null default 0,
    min_seq                  bigint      not null default 0,
    is_msg_destruct          boolean     not null default false,
    msg_destruct_time        bigint      not null default 0,
    latest_msg_destruct_time timestamptz,
    create_time              timestamptz not null default now(),
    update_time              timestamptz not null default now(),
    primary key (owner_user_id, conversation_id)
);
create index if not exists conversations_conv_idx on conversations (conversation_id);

-- ---------- 消息（行式存储） ----------
create table if not exists messages (
    server_msg_id       text primary key,
    conversation_id     text        not null,
    seq                 bigint      not null,
    client_msg_id       text        not null default '',
    sender_id           text        not null,
    recv_id             text        not null default '',
    group_id            text        not null default '',
    session_type        integer     not null default 0,
    msg_from            integer     not null default 0,
    content_type        integer     not null default 0,
    content             text        not null default '',
    sender_platform_id  integer     not null default 0,
    sender_nickname     text        not null default '',
    sender_face_url     text        not null default '',
    status              integer     not null default 0,
    is_read             boolean     not null default false,
    options             jsonb,
    offline_push        jsonb,
    at_user_id_list     text[],
    attached_info       text        not null default '',
    ex                  text        not null default '',
    send_time           bigint      not null default 0,
    create_time         bigint      not null default 0,
    update_time         bigint      not null default 0,
    constraint messages_conv_seq_uq unique (conversation_id, seq)
);
create index if not exists messages_conv_seq_idx  on messages (conversation_id, seq);
create index if not exists messages_client_idx    on messages (conversation_id, sender_id, client_msg_id);
create index if not exists messages_sender_idx    on messages (sender_id, send_time desc);

-- 用户级“删除消息”关系（原文档 del_list 数组）
create table if not exists message_deletions (
    server_msg_id text not null,
    user_id       text not null,
    deleted_at    timestamptz not null default now(),
    primary key (server_msg_id, user_id)
);
create index if not exists message_deletions_user_idx on message_deletions (user_id);

-- ---------- 幂等 ----------
create table if not exists msg_idempotency (
    idempotency_key text primary key,
    conversation_id text        not null,
    sender_id       text        not null,
    client_msg_id   text        not null,
    server_msg_id   text        not null default '',
    send_time       bigint      not null default 0,
    seq             bigint      not null default 0,
    status          text        not null,
    create_time     bigint      not null,
    update_time     bigint      not null,
    constraint msg_idempotency_uq unique (conversation_id, sender_id, client_msg_id)
);
create index if not exists msg_idempotency_status_idx on msg_idempotency (status, create_time);

-- ---------- Seq 高水位 ----------
create table if not exists seq_conversations (
    conversation_id text primary key,
    max_seq         bigint      not null default 0,
    min_seq         bigint      not null default 0,
    updated_at      timestamptz not null default now()
);

create table if not exists seq_users (
    user_id         text   not null,
    conversation_id text   not null,
    min_seq         bigint not null default 0,
    max_seq         bigint not null default 0,
    read_seq        bigint not null default 0,
    primary key (user_id, conversation_id)
);
create index if not exists seq_users_conv_idx on seq_users (conversation_id);

-- ---------- 媒体对象 ----------
create table if not exists objects (
    name         text        not null,
    user_id      text        not null default '',
    hash         text        not null default '',
    engine       text        not null default '',
    key          text        not null default '',
    size         bigint      not null default 0,
    content_type text        not null default '',
    group_name   text        not null default '',
    create_time  timestamptz not null default now(),
    primary key (name, user_id)
);

-- ---------- 日志 ----------
create table if not exists logs (
    log_id       text primary key,
    platform     text        not null default '',
    user_id      text        not null default '',
    url          text        not null default '',
    file_name    text        not null default '',
    system_type  text        not null default '',
    app_framework text       not null default '',
    version      text        not null default '',
    ex           text        not null default '',
    create_time  timestamptz not null default now()
);
create index if not exists logs_user_idx on logs (user_id, create_time desc);

-- ---------- 增量版本（原 *_version 集合，日志为灵活结构 -> JSONB） ----------
create table if not exists version_logs (
    d_id        text        not null,
    e_id        text        not null,
    version     bigint      not null default 0,
    deleted     bigint      not null default 0,
    log_len     integer     not null default 0,
    logs        jsonb       not null default '[]'::jsonb,
    last_update timestamptz not null default now(),
    primary key (d_id, e_id)
);
create index if not exists version_logs_update_idx on version_logs (last_update);

create table if not exists version_states (
    d_id        text        not null,
    e_id        text        not null,
    state       integer     not null default 0,
    version     bigint      not null default 0,
    last_update timestamptz not null default now(),
    primary key (d_id, e_id)
);

-- ---------- 订阅关系 ----------
create table if not exists subscribe_users (
    user_id      text primary key,
    user_id_list text[] not null default '{}'::text[]
);
