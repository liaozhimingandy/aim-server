-- 核心业务表名统一加 im_ 前缀（单数），形成 im_ 表的统一命名规范。
--
-- 说明：
--   1. 历史迁移 0001~0013 保持原样（已应用的迁移不允许修改内容，否则校验和不一致会阻断启动），
--      这里用一次 RENAME 把既有表名改成 im_ 前缀。全新库按 0001~0013 建表后再执行本迁移，结果一致。
--   2. 重命名保留数据、索引、主键、外键与序列，不需要迁移数据。
--   3. app_user / app_group 去掉 app_ 前缀统一为 im_user / im_group。
--   4. schema_migrations 是迁移框架自身的版本表，保持原样；其余表（friend_request、auth_*、rtc_* 等）本次不动。

alter table if exists app_group    rename to im_group;
alter table if exists app_user     rename to im_user;
alter table if exists blacklist    rename to im_blacklist;
alter table if exists conversation rename to im_conversation;
alter table if exists device       rename to im_device;
alter table if exists friend       rename to im_friend;
alter table if exists log          rename to im_log;
alter table if exists message      rename to im_message;
alter table if exists object       rename to im_object;