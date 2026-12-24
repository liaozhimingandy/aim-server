-- 0021: 外键列类型与主表完全对齐（全部 text）。
--
-- 背景：im_message_reaction 与 im_sticker_* 系列用的是 varchar(n)，
-- 而 im_user.user_id / im_message.server_msg_id / 会话 ID 都是 text。
-- 类型不一致带来三个真实问题：
--   1) 无法建立外键（varchar vs text 需要隐式转换，PostgreSQL 拒绝建 FK）；
--   2) 等值 JOIN 时可能走不到索引（类型转换发生在列上，优化器放弃索引）；
--   3) varchar(n) 会在超长 ID 上静默截断报错，而 UUIDv7 主键长度是确定的 32 位。
--
-- 改造：统一为 text（不定长）。PostgreSQL 中 text 与 varchar 的存储完全一致，
-- 只是去掉长度上限约束；下面的 ALTER 只改元数据，不重写数据（无 DEFAULT 时）。
--
-- 回滚：alter table ... alter column ... type varchar(n)；长度上限由业务层保证。

alter table if exists im_message_reaction
    alter column message_id      type text,
    alter column conversation_id type text,
    alter column user_id         type text,
    alter column emoji           type text;

alter table if exists im_sticker_user_pack
    alter column user_id type text,
    alter column pack_id type text;

alter table if exists im_sticker_favorite
    alter column user_id    type text,
    alter column asset_id   type text,
    alter column pack_id    type text,
    alter column sticker_id type text;

alter table if exists im_sticker_recent
    alter column user_id    type text,
    alter column asset_id   type text,
    alter column pack_id    type text,
    alter column sticker_id type text;

alter table if exists im_sticker_custom_asset
    alter column asset_id      type text,
    alter column owner_user_id type text;

alter table if exists im_sticker_pack
    alter column pack_id type text;

alter table if exists im_sticker_sticker
    alter column asset_id    type text,
    alter column pack_id     type text,
    alter column sticker_id  type text;