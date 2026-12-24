-- 0024: 群 ID 退役记录。
--
-- 背景：群组解散后 im_group 行被删除，如果将来有人"复用"了同一个 group_id
-- （历史实现是 32 位十进制空间，撞号概率并不为零），新群会继承旧群的对话历史、
-- 群申请、消息路由与外部分享链接，属于不可逆的数据串号事故。
--
-- 设计：群 ID 一旦解散就写一条退役记录，永不删除。
--   - GenGroupID 生成新 ID 时只查 im_group（UUIDv7 撞号概率可忽略），退役表用于审计与
--     故障排查（"这个 group_id 为什么打不开"）；
--   - 需要绝对保证"永不复用"时，把 GenGroupID 的存在性检查改为 im_group ∪ im_group_id_retired
--     （一次 UNION 查询，成本可忽略），该口径已在 AIM_DATABASE_FINAL_STANDARD.md 中固化。
--
-- 回滚：drop table if exists im_group_id_retired;

create table if not exists im_group_id_retired (
    group_id   text primary key,
    group_name text not null default '',
    owner_user_id text not null default '',
    reason     text not null default 'dismissed',
    retired_at timestamptz not null default now()
);

comment on table im_group_id_retired is '群 ID 退役台账：群解散/迁移后保留 ID，避免未来重新分配导致历史数据串号';
comment on column im_group_id_retired.reason is 'dismissed=解散，migrated=迁移，其他自定义原因';

create index if not exists idx_im_group_id_retired_time on im_group_id_retired (retired_at desc);