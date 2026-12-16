-- AIM PostgreSQL 陌生人消息策略（0005）
-- 新增两张表，不改动已有表结构：
--   1) user_privacy_settings：接收者侧隐私设置，stranger_msg_policy 取值见 constant.StrangerMsgPolicy*；
--   2) stranger_msg_requests：陌生人（非好友）私聊请求状态与已发送条数，用于“限制连续发送”。
-- PostgreSQL 为唯一权威数据源，Redis 不保存这两张表的状态。

create table if not exists user_privacy_settings (
    user_id              text primary key,
    stranger_msg_policy  integer     not null default 1,
    create_time          timestamptz not null default now(),
    update_time          timestamptz not null default now(),
    constraint user_privacy_settings_policy_ck check (stranger_msg_policy in (0, 1, 2))
);

create table if not exists stranger_msg_requests (
    from_user_id text        not null,
    to_user_id   text        not null,
    status       integer     not null default 0,
    msg_count    integer     not null default 0,
    create_time  timestamptz not null default now(),
    update_time  timestamptz not null default now(),
    primary key (from_user_id, to_user_id),
    constraint stranger_msg_requests_status_ck check (status in (0, 1, 2, 3, 4))
);

create index if not exists stranger_msg_requests_to_idx
    on stranger_msg_requests (to_user_id, status, update_time desc);