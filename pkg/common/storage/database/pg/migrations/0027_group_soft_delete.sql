-- 0027: 群组只允许软删除 + ID 永久退役（D4）。
--
-- 现状：DismissGroup 已经是"更新 status = 已解散"，不物理删除 im_group 行，
-- 但缺少可审计的删除时间与操作人，退役台账 im_group_id_retired 也从未写入。
--
-- 本轮补齐：
--   deleted_at   解散时间（null = 未删除），供排序/审计/前端过滤使用；
--   deleted_by   操作人 user_id（群主解散解自己，管理员解散记管理员）；
--   delete_reason dismissed=解散, kicked=全部成员被清空, migrated=迁移归档。
--
-- 语义约定（写入 AIM_DATABASE_FINAL_STANDARD.md §群组生命周期）：
--   - 群主解散：status=已解散 + deleted_at/deleted_by + 写退役台账；
--   - 管理员后台解散：同上，deleted_by=管理员；
--   - 成员退出 / 成员被踢：只改 group_member，不动 im_group；
--   - 解散幂等：重复解散返回成功，不报错、不重复写台账（主键冲突忽略）；
--   - group_id 永不复用：GenGroupID 只查 im_group，退役台账用于审计与排查。
--
-- 回滚：
--   drop index if exists idx_im_group_deleted_at;
--   alter table im_group drop column if exists deleted_at;
--   alter table im_group drop column if exists deleted_by;
--   alter table im_group drop column if exists delete_reason;

alter table if exists im_group add column if not exists deleted_at timestamptz;
alter table if exists im_group add column if not exists deleted_by text not null default '';
alter table if exists im_group add column if not exists delete_reason text not null default '';

comment on column im_group.deleted_at is '群解散时间，null 表示未删除；群组不做物理删除';
comment on column im_group.deleted_by is '解散操作人 user_id（群主或后台管理员）';
comment on column im_group.delete_reason is 'dismissed=解散，kicked=成员清空，migrated=迁移归档';

-- 历史已解散但没记时间的行：用最后一次已知更新时间兜底，避免出现"已解散但无删除时间"的中间态
update im_group
   set deleted_at = coalesce(deleted_at, now())
 where status = 2 and deleted_at is null;

create index if not exists idx_im_group_deleted_at on im_group (deleted_at) where deleted_at is not null;