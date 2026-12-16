-- 0002: 消息行补充撤回/删除标记，新增用户命令表，移除不再需要的删除关系表。

-- 撤回信息：原 Mongo 的 msgs[i].revoke 子文档，改为单列 JSONB。
alter table messages add column if not exists revoke jsonb;

-- 用户级删除列表：原 Mongo 的 msgs[i].del_list 数组。
-- 这里保留为消息行上的 text[]：它是消息自身的可见性标记，
-- 用独立关系表反而需要在每次读取时做额外 join，收益不大。
alter table messages add column if not exists del_list text[] not null default '{}'::text[];

-- 旧的 message_deletions 表由 del_list 列取代。
drop table if exists message_deletions;

-- 用户自定义命令（原 userCommands 集合）。
create table if not exists user_commands (
    id           bigserial   primary key,
    user_id      text        not null,
    type         integer     not null,
    uuid         text        not null,
    value        text        not null default '',
    ex           text        not null default '',
    create_time  bigint      not null default 0
);
create unique index if not exists user_commands_uq on user_commands (user_id, type, uuid);
