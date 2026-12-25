-- 0029: 表情市场所需的运营字段（推荐位 / 排序权重 / 下载量）。
--
-- 背景：表情包目录来自服务端内嵌 manifest（pkg/stickerlibrary/assets/manifest.json），
-- 启动时 syncCatalog 同步到 im_sticker_pack。市场首页需要「推荐 / 热门 / 最新」三种排序：
--   推荐 -> featured + sort_weight
--   热门 -> download_count（用户首次安装时累加）
--   最新 -> created_at（来自 manifest 的 created_at，缺失时回退为首次同步时间）
--
-- 这些是纯增量列，官方面板与历史消息链路不受影响：
--   - 老数据 default 值即为「非推荐 / 权重 0 / 下载量 0」；
--   - download_count 只做统计，不参与权限判断。

alter table if exists im_sticker_pack
  add column if not exists featured      boolean not null default false,
  add column if not exists sort_weight   integer not null default 0,
  add column if not exists download_count bigint not null default 0;

-- 热门：download_count 倒序
create index if not exists idx_im_sticker_pack_hot
  on im_sticker_pack (status, download_count desc, pack_id);

-- 最新：created_at 倒序
create index if not exists idx_im_sticker_pack_new
  on im_sticker_pack (status, created_at desc, pack_id);

-- 分类筛选
create index if not exists idx_im_sticker_pack_category
  on im_sticker_pack (status, category, pack_id);

-- 安装时间用于表情管理页展示「安装于」；已有 created_at，这里补一个按用户倒序的索引
create index if not exists idx_im_sticker_user_pack_installed
  on im_sticker_user_pack (user_id, created_at desc);