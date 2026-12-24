-- 0025: 废弃 aim_id 数字身份，改为用户自定义 user_name（产品决策调整）。
--
-- 背景：上一轮按 D2 决策把 aim_id 做成"服务端分配的数字身份"（bigint + 序列）。
-- 产品侧现在正式改为"用户自定义用户名"体系，因此：
--   - 删除 im_user.aim_id 及为其建立的序列/唯一索引/退役台账；
--   - 新增 im_user.user_name（可空、全局唯一、大小写不敏感）。
--
-- 字段定义（AIM_USERNAME_STANDARD.md）：
--   user_id   TEXT，UUIDv7 内部主键，永久稳定，不对外暴露；
--   account_id TEXT，账户中心身份，唯一，与 user_id 一一对应；
--   user_name VARCHAR(32)，用户自定义公开用户名，可为 NULL（未设置）；
--   nickname  TEXT，显示昵称，可重复。
--
-- 命名规则（数据库层强制 + 服务层同一规则校验）：
--   3~32 个字符；只允许 ASCII 字母/数字/下划线；首字符必须是字母；
--   大小写不敏感 → 唯一性用 lower(user_name) 表达式索引；
--   NULL 表示未设置，空串统一转 NULL（空串不占唯一名额）。
--
-- 为什么用表达式唯一索引而不是再加一个 user_name_normalized 列：
--   LOWER() 是稳定的规范化函数，PG 表达式索引能保证"ZhangSan / zhangsan / ZHANGSAN"
--   只能存在一个；服务端所有查询也用 lower(user_name) = lower($1)，规则唯一来源，
--   不存在"两个字段不同步"的风险。
--
-- 历史数据：测试阶段允许清空，旧 aim_id 值直接丢弃（它从未对外暴露）。
--
-- 回滚：
--   drop index if exists uk_im_user_user_name;
--   alter table im_user drop constraint if exists ck_im_user_user_name_format;
--   alter table im_user drop column if exists user_name;
--   （aim_id 不回滚：该设计已废弃）

-- 1) 清理 aim_id 遗留（0023 加的列 + 上一版方案可能建过的序列/台账）
drop index if exists im_user_aim_id_uidx;
alter table if exists im_user drop column if exists aim_id;
drop table if exists aim_id_retired;
drop sequence if exists seq_aim_id;

-- 2) 新增 user_name
alter table im_user add column if not exists user_name varchar(32);

comment on column im_user.user_name is '用户自定义公开用户名：可空、全局唯一（大小写不敏感）、3~32 位 ASCII 字母数字下划线、首字符为字母';

-- 空串统一视为"未设置"，避免空串占用唯一名额或与 NULL 语义冲突
update im_user set user_name = null where user_name = '';

-- 3) 格式约束（数据库兜底，服务层仍有同样的校验，防止绕过 API 的写入）
alter table im_user drop constraint if exists ck_im_user_user_name_format;
alter table im_user add constraint ck_im_user_user_name_format
    check (user_name is null or user_name ~ '^[A-Za-z][A-Za-z0-9_]{2,31}$');

-- 4) 大小写不敏感的唯一约束（并发设置同名时由数据库保证只有一个成功）
create unique index if not exists uk_im_user_user_name
    on im_user (lower(user_name))
 where user_name is not null and user_name <> '';