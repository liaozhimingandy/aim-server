-- 0020: 删除冗余自增主键，主键回归业务语义（AIM ID Standard 1.0 §4.15 主键三模式）。
--
-- 依据 AIM_DATABASE_ID_AUDIT.md 的逐表核对结论：下面 6 张表的 `id bigserial` 在全仓库
-- 既没有被 SELECT 读取，也没有被写入（INSERT 不写该列，ON CONFLICT 用的正是新主键列），
-- 每一行本来就由已有的唯一约束唯一定位。保留它只会造成"两个主键"的歧义：
-- 日志、审计和排障时 id 与业务键混用，且多一条序列依赖。
--
-- 改造后：
--   im_friend            PK (owner_user_id, friend_user_id)        多对多关系表 → 复合主键
--   friend_request       PK (from_user_id, to_user_id)             同一对用户只有一条申请记录
--   group_request        PK (group_id, user_id)                    同一用户在同一群只有一条申请
--   user_command         PK (user_id, type, uuid)                  客户端命令幂等键
--   im_message_reaction  PK (message_id, user_id, emoji)           同一用户对同一消息的同一种表态唯一
--   rtc_reconcile_anomaly PK (anomaly_key)                          异常去重键本身就是业务键
--
-- 回滚（结构可逆，数据不可逆——被删列的数据无法恢复，AIM 测试环境允许）：
--   alter table im_friend drop constraint im_friend_pkey;
--   alter table im_friend add column id bigserial primary key;
--   ... 其余表同理，详见 AIM_DATABASE_MIGRATION_REPORT.md

-- ---------- im_friend ----------
alter table if exists im_friend drop constraint if exists friends_pkey;
alter table if exists im_friend add constraint im_friend_pkey primary key (owner_user_id, friend_user_id);
alter table if exists im_friend drop constraint if exists friends_owner_friend_uq;

-- ---------- friend_request ----------
alter table if exists friend_request drop constraint if exists friend_requests_pkey;
alter table if exists friend_request add constraint friend_request_pkey primary key (from_user_id, to_user_id);
drop index if exists friend_requests_from_to_uq;

-- ---------- group_request ----------
alter table if exists group_request drop constraint if exists group_requests_pkey;
alter table if exists group_request add constraint group_request_pkey primary key (group_id, user_id);
drop index if exists group_requests_group_user_uq;

-- ---------- user_command ----------
alter table if exists user_command drop constraint if exists user_commands_pkey;
alter table if exists user_command add constraint user_command_pkey primary key (user_id, type, uuid);
drop index if exists user_commands_uq;

-- ---------- im_message_reaction ----------
alter table if exists im_message_reaction drop constraint if exists im_message_reaction_pkey;
alter table if exists im_message_reaction add constraint im_message_reaction_pkey primary key (message_id, user_id, emoji);
-- 原来为 (message_id, user_id, emoji) 单独建的唯一索引与 (message_id) 单列索引，
-- 现在都被新主键的最左前缀覆盖，属于重复索引，直接删除。
drop index if exists uq_im_message_reaction;
drop index if exists idx_im_message_reaction_message;

-- ---------- rtc_reconcile_anomaly ----------
-- 注意：表在 0009 里叫 rtc_reconcile_anomalies，0013 才改名，主键约束名仍是复数形态。
alter table if exists rtc_reconcile_anomaly drop constraint if exists rtc_reconcile_anomalies_pkey;
alter table if exists rtc_reconcile_anomaly add constraint rtc_reconcile_anomaly_pkey primary key (anomaly_key);
drop index if exists uniq_rtc_reconcile_anomalies_key;

-- 最后删除自增列本身（bigserial 的序列随列一起删除）。
alter table if exists im_friend drop column if exists id;
alter table if exists friend_request drop column if exists id;
alter table if exists group_request drop column if exists id;
alter table if exists user_command drop column if exists id;
alter table if exists im_message_reaction drop column if exists id;
alter table if exists rtc_reconcile_anomaly drop column if exists id;