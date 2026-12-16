-- 0003: 申请记录唯一约束、版本日志表结构调整、清理冗余表。

create unique index if not exists friend_requests_from_to_uq on friend_requests (from_user_id, to_user_id);
create unique index if not exists group_requests_group_user_uq on group_requests (group_id, user_id);

-- 版本日志按“域(d_id)”聚合保存一份日志数组，原表 (d_id, e_id) 复合主键与实现不符。
drop table if exists version_logs;
create table version_logs (
    d_id        text        primary key,
    version     bigint      not null default 1,
    deleted     bigint      not null default 0,
    log_len     integer     not null default 0,
    logs        jsonb       not null default '[]'::jsonb,
    last_update timestamptz not null default now()
);
create index if not exists version_logs_update_idx on version_logs (last_update);

-- 未使用的表，随代码一并移除。
drop table if exists version_states;
drop table if exists subscribe_users;
