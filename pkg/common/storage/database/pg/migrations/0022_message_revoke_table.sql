-- 0022: 撤回消息独立成表，im_message 只保存真实消息。
--
-- 旧实现（0002 起）在 im_message 上留了一个 revoke jsonb 列，并且把"只有撤回没有消息"
-- 的槽位写成 server_msg_id = "revoke:<conversation_id>:<seq>" 的占位行。两个问题：
--   1) server_msg_id 的语义是"消息主键"，占位行让它同时承担"槽位标记"，任何按主键
--      统计/去重/关联的逻辑都要额外排除 revoke: 前缀（代码里确实有多处 like 反选）；
--   2) 撤回与消息共用一行，撤回记录无法独立保留操作人、角色、时间的完整语义。
--
-- 新结构：
--   im_message        只保存真实消息行（server_msg_id 一律 UUIDv7）。
--   im_message_revoke 撤回事件，主键 (conversation_id, seq)：
--                       - 与被撤回消息共享同一个 seq，因此历史分页/已读/未读按 seq 对齐不变；
--                       - 重复撤回 = 更新同一行，天然幂等；
--                       - message_id 冗余保存被撤回消息的 server_msg_id，便于审计与跨表排查。
--
-- 数据迁移：旧占位行直接删除（AIM 处于测试阶段，撤回记录不保留历史占位）；
-- 旧 revoke 列上的撤回信息在清库前由 AIM_DATABASE_MIGRATION_REPORT.md 记录的导出脚本留存，
-- 清理后统一由新表承载。
--
-- 回滚：drop table im_message_revoke; alter table im_message add column revoke jsonb;

-- 1) 清掉历史占位行（它们没有 message 语义，只有 revoke:<conv>:<seq> 形态的主键）。
delete from im_message where server_msg_id like 'revoke:%';

-- 2) 新撤回表。
create table if not exists im_message_revoke (
    conversation_id   text   not null,
    seq               bigint not null,
    message_id        text   not null default '',
    operator_user_id  text   not null,
    operator_nickname text   not null default '',
    operator_role     integer not null default 0,
    revoke_time       bigint not null,
    created_at        timestamptz not null default now(),
    primary key (conversation_id, seq)
);

comment on table im_message_revoke is '消息撤回事件；与被撤回消息共享 seq，(conversation_id, seq) 主键保证撤回幂等';
comment on column im_message_revoke.message_id is '被撤回消息的 server_msg_id，冗余保存便于按消息反查撤回';
comment on column im_message_revoke.operator_role is '操作人在群内的角色（0=普通成员，与 constant.GroupOwner/GroupAdmin 对齐）';

create index if not exists idx_im_message_revoke_message on im_message_revoke (message_id);
create index if not exists idx_im_message_revoke_operator on im_message_revoke (operator_user_id, revoke_time desc);

-- 3) 移除消息行上的 revoke 列：撤回语义已经由独立表承载。
alter table if exists im_message drop column if exists revoke;