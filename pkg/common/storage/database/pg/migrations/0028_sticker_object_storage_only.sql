-- 0028: 表情包彻底改为「对象存储唯一来源」。
--
-- 背景：官方表情包二进制已全部迁移到对象存储（im_sticker_sticker.object_key /
-- thumbnail_object_key，112 条全部 object_verified_at 非空、object_error 为空），
-- 迁移账本 im_sticker_object_migration 的 224 行也全部 verified。
--
-- 本轮收口：
--   1) 移除 im_sticker_sticker.file_path / thumbnail_path
--      —— 这是「服务器本地相对路径」，运行期不再需要：目录元数据来自内嵌 manifest，
--         二进制来自对象存储，API 只返回签名直链；
--   2) 删除一次性迁移账本 im_sticker_object_migration
--      —— 迁移已完成，运行期无任何代码读取它（仅 tools/sticker-ops 会按需重建）。
--
-- 保留字段说明：
--   object_key / thumbnail_object_key  表情二进制在对象存储里的 key（唯一来源）
--   object_verified_at / object_error  上传校验结果
--   im_sticker_pack.cover              目录元数据（包封面相对名，客户端用 coverAssetID 解析）
--
-- 回滚：
--   alter table im_sticker_sticker add column if not exists file_path varchar(512) not null default '';
--   alter table im_sticker_sticker add column if not exists thumbnail_path varchar(512) not null default '';
--   （路径值可由内嵌 manifest 重新生成；迁移账本无需恢复）

alter table if exists im_sticker_sticker drop column if exists file_path;
alter table if exists im_sticker_sticker drop column if exists thumbnail_path;

drop table if exists im_sticker_object_migration;

-- 目录同步只按 asset_id 写入，这里补一个按 pack 的索引方便后台列表按包过滤
create index if not exists idx_im_sticker_sticker_pack on im_sticker_sticker (pack_id, sort_order);