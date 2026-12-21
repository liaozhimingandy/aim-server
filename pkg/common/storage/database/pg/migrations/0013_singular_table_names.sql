-- 表名统一改为单数，与模型命名保持一致。
--
-- 说明：
--   1. 历史迁移 0001~0012 保持原样（已应用的迁移不允许修改内容，否则校验和不一致会阻断启动），
--      这里用一次 RENAME 把既有的复数表名改成单数。全新库按 0001~0012 建表后再执行本迁移，结果一致。
--   2. 重命名保留索引、主键、外键与数据，不需要迁移数据。
--   3. 两处例外（PostgreSQL 保留字不能用做表名，create table user / group 会直接语法错误）：
--        users  -> app_user
--        groups -> app_group
--   4. schema_migrations 是迁移框架自身的版本表，由 pg.go 固定读写，保持原样。

alter table if exists users                   rename to app_user;
alter table if exists groups                  rename to app_group;
alter table if exists friends                 rename to friend;
alter table if exists friend_requests         rename to friend_request;
alter table if exists group_members           rename to group_member;
alter table if exists group_requests          rename to group_request;
alter table if exists conversations           rename to conversation;
alter table if exists messages                rename to message;
alter table if exists seq_conversations       rename to seq_conversation;
alter table if exists seq_users               rename to seq_user;
alter table if exists objects                 rename to object;
alter table if exists logs                    rename to log;
alter table if exists version_logs            rename to version_log;
alter table if exists user_commands           rename to user_command;
alter table if exists stranger_msg_requests   rename to stranger_msg_request;
alter table if exists rtc_calls               rename to rtc_call;
alter table if exists rtc_group_calls         rename to rtc_group_call;
alter table if exists rtc_group_call_members  rename to rtc_group_call_member;
alter table if exists rtc_webhook_events      rename to rtc_webhook_event;
alter table if exists rtc_reconcile_anomalies rename to rtc_reconcile_anomaly;
alter table if exists devices                 rename to device;
alter table if exists auth_sessions           rename to auth_session;
alter table if exists auth_refresh_tokens     rename to auth_refresh_token;
alter table if exists auth_qr_logins          rename to auth_qr_login;
