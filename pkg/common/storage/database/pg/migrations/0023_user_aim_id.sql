-- 0023: 新增 aim_id —— 用户对外的稳定公开标识，与内部 user_id 分离。
--
-- 现状问题（AIM_ID_STANDARD_1.0 §R8）：user_id 既做主键又对外展示，
-- 一旦对外暴露就等于公开了内部主键，未来做分库、迁移、ID 体系调整都会被动。
--
-- 设计：
--   user_id  内部主键，UUIDv7（u_ + 32 hex），只在库内与服务间流转；
--   aim_id   对外展示标识，aim_ + 12 位小写 base32 随机（60 bit 熵），
--            唯一、稳定、不可预测、不含任何个人信息（不是手机号/邮箱/昵称派生）。
--
-- 生成责任方：服务端（pkg/auth/service）在首次建用户时分配；客户端不得自行生成。
-- 唯一性：部分唯一索引（aim_id <> ''），历史行允许为空而不冲突。
--
-- 回滚：drop index if exists im_user_aim_id_uidx; alter table im_user drop column aim_id;

alter table if exists im_user add column if not exists aim_id text not null default '';

comment on column im_user.aim_id is 'AIM 对外公开标识（aim_ 前缀），唯一、稳定、不可预测；与内部 user_id 分离';

create unique index if not exists im_user_aim_id_uidx on im_user (aim_id) where aim_id <> '';