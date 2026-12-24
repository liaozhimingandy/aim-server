-- 0026: Reaction / Sticker 真实外键（D3）。
--
-- 目标：让数据库拦住非法引用，而不是只靠应用层自觉。
--
-- 删除策略（逐条说明，拒绝"一律 CASCADE"）：
--   im_message_reaction.message_id      -> im_message(server_msg_id)  ON DELETE CASCADE
--       理由：Reaction 是消息的从属数据，消息被物理清理后保留 Reaction 没有意义。
--   im_message_reaction.user_id         -> im_user(user_id)           ON DELETE RESTRICT
--       理由：用户一律软删除（account_status 标记），硬删必须人工先清理 Reaction，
--             防止"删用户顺手带走别人消息上的互动数据"。
--   im_message_reaction.conversation_id —— **不建外键**
--       理由：im_conversation 是"用户维度"的记录，主键是 (owner_user_id, conversation_id)，
--             conversation_id 天生一对多（单聊双方各一条、群聊每个成员一条），
--             无法作为被引用键。强行加唯一约束会破坏"每个用户独立保存会话状态"的模型。
--             该列由写路径保证（Reaction 只允许写自己所在会话），并保留索引供查询。
--   im_sticker_favorite.user_id         -> im_user(user_id)           ON DELETE RESTRICT
--   im_sticker_favorite.pack_id         -> im_sticker_pack(pack_id)   ON DELETE SET NULL
--       理由：收藏是用户私有书签，pack 下架时把引用置空，保留"收藏过"的事实即可。
--   im_sticker_user_pack.user_id        -> im_user(user_id)           ON DELETE RESTRICT
--   im_sticker_recent.user_id           -> im_user(user_id)           ON DELETE CASCADE
--       理由："最近使用"是纯缓存性质的数据，用户硬删时没有保留价值。
--   im_sticker_recent.pack_id           -> im_sticker_pack(pack_id)   ON DELETE SET NULL
--   im_sticker_custom_asset.owner_user_id -> im_user(user_id)         ON DELETE RESTRICT
--       理由：自定义表情资源可能已被历史消息引用，不能因用户删除就消失。
--
-- 不做外键的两处（polymorphic，必须由应用层保证）：
--   im_sticker_favorite.asset_id / im_sticker_recent.asset_id
--       这两个 asset_id 可能指向 im_sticker_sticker(asset_id)（内置表情）
--       或 im_sticker_custom_asset(asset_id)（用户自定义），单列无法指向两张表，
--       用 FK 会误伤其中一种；改由写路径校验 + 定期一致性巡检
--       （见 AIM_DATABASE_FINAL_STANDARD.md §外键策略）。
--
-- 前置清理：先把历史孤儿行删掉，保证迁移在任何测试库上都能一次通过。
--
-- 回滚：
--   alter table im_message_reaction drop constraint if exists fk_reaction_message;
--   alter table im_message_reaction drop constraint if exists fk_reaction_user;
--   alter table im_message_reaction drop constraint if exists fk_reaction_conversation;
--   alter table im_sticker_favorite   drop constraint if exists fk_sticker_favorite_user;
--   alter table im_sticker_favorite   drop constraint if exists fk_sticker_favorite_pack;
--   alter table im_sticker_user_pack  drop constraint if exists fk_sticker_user_pack_user;
--   alter table im_sticker_recent     drop constraint if exists fk_sticker_recent_user;
--   alter table im_sticker_recent     drop constraint if exists fk_sticker_recent_pack;
--   alter table im_sticker_custom_asset drop constraint if exists fk_sticker_custom_asset_owner;

-- ---------- 1. 清理历史孤儿 ----------
delete from im_message_reaction r
 where not exists (select 1 from im_message m where m.server_msg_id = r.message_id);

delete from im_message_reaction r
 where not exists (select 1 from im_user u where u.user_id = r.user_id);

delete from im_message_reaction r
 where not exists (select 1 from im_conversation c where c.conversation_id = r.conversation_id);

delete from im_sticker_favorite f
 where not exists (select 1 from im_user u where u.user_id = f.user_id);

delete from im_sticker_user_pack p
 where not exists (select 1 from im_user u where u.user_id = p.user_id);

delete from im_sticker_recent r
 where not exists (select 1 from im_user u where u.user_id = r.user_id);

delete from im_sticker_custom_asset a
 where not exists (select 1 from im_user u where u.user_id = a.owner_user_id);

-- pack 引用先置空再建约束（避免 SET NULL 语义以外的历史脏数据阻断迁移）
update im_sticker_favorite set pack_id = null
 where pack_id is not null and not exists (select 1 from im_sticker_pack p where p.pack_id = im_sticker_favorite.pack_id);

update im_sticker_recent set pack_id = null
 where pack_id is not null and not exists (select 1 from im_sticker_pack p where p.pack_id = im_sticker_recent.pack_id);

-- ---------- 2. Reaction 外键 ----------
alter table im_message_reaction drop constraint if exists fk_reaction_message;
alter table im_message_reaction add constraint fk_reaction_message
    foreign key (message_id) references im_message (server_msg_id) on delete cascade;

alter table im_message_reaction drop constraint if exists fk_reaction_user;
alter table im_message_reaction add constraint fk_reaction_user
    foreign key (user_id) references im_user (user_id) on delete restrict;

-- conversation_id 不建外键（im_conversation 为 (owner_user_id, conversation_id) 复合主键，
-- conversation_id 一对多），理由见文件头说明。

-- ---------- 3. Sticker 外键 ----------
alter table im_sticker_favorite drop constraint if exists fk_sticker_favorite_user;
alter table im_sticker_favorite add constraint fk_sticker_favorite_user
    foreign key (user_id) references im_user (user_id) on delete restrict;

alter table im_sticker_favorite drop constraint if exists fk_sticker_favorite_pack;
alter table im_sticker_favorite add constraint fk_sticker_favorite_pack
    foreign key (pack_id) references im_sticker_pack (pack_id) on delete set null;

alter table im_sticker_user_pack drop constraint if exists fk_sticker_user_pack_user;
alter table im_sticker_user_pack add constraint fk_sticker_user_pack_user
    foreign key (user_id) references im_user (user_id) on delete restrict;

alter table im_sticker_recent drop constraint if exists fk_sticker_recent_user;
alter table im_sticker_recent add constraint fk_sticker_recent_user
    foreign key (user_id) references im_user (user_id) on delete cascade;

alter table im_sticker_recent drop constraint if exists fk_sticker_recent_pack;
alter table im_sticker_recent add constraint fk_sticker_recent_pack
    foreign key (pack_id) references im_sticker_pack (pack_id) on delete set null;

alter table im_sticker_custom_asset drop constraint if exists fk_sticker_custom_asset_owner;
alter table im_sticker_custom_asset add constraint fk_sticker_custom_asset_owner
    foreign key (owner_user_id) references im_user (user_id) on delete restrict;

-- ---------- 4. 外键列索引（PostgreSQL 不会自动为外键列建索引）----------
create index if not exists idx_reaction_message on im_message_reaction (message_id);
create index if not exists idx_reaction_conversation on im_message_reaction (conversation_id);
create index if not exists idx_reaction_user on im_message_reaction (user_id);
create index if not exists idx_sticker_favorite_pack on im_sticker_favorite (pack_id);
create index if not exists idx_sticker_recent_pack on im_sticker_recent (pack_id);
create index if not exists idx_sticker_user_pack_pack on im_sticker_user_pack (pack_id);
create index if not exists idx_sticker_custom_asset_owner on im_sticker_custom_asset (owner_user_id);