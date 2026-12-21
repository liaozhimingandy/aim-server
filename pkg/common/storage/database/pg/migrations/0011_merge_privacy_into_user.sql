-- AIM PostgreSQL 用户隐私设置合并（0011）
-- 背景：user_privacy_settings 只有 stranger_msg_policy 一个有效字段（create_time/update_time 属于冗余审计列），
--       单独一张表为一列付出一次额外查询与一次额外事务，收益很低。
-- 本迁移：
--   1) users 表新增 stranger_msg_policy 列（0=仅好友 1=陌生人请求(默认) 2=所有人），约束与旧表保持一致；
--   2) 把 user_privacy_settings 里已有的策略回填到 users（非法值忽略，统一落到默认 1）；
--   3) 删除 user_privacy_settings 表。
-- 注：0005 迁移仍保留本文件的历史 DDL（已执行过的迁移不可改写，校验和会变），
--     全新库会先建旧表再由本迁移合并，升级库直接走合并路径，两条路径最终结构一致。
-- stranger_msg_requests（陌生人消息请求计数）不受影响，继续保留。

alter table users add column if not exists stranger_msg_policy integer;

update users u
   set stranger_msg_policy = p.stranger_msg_policy
  from user_privacy_settings p
 where p.user_id = u.user_id
   and p.stranger_msg_policy in (0, 1, 2)
   and u.stranger_msg_policy is distinct from p.stranger_msg_policy;

update users set stranger_msg_policy = 1 where stranger_msg_policy is null;

alter table users alter column stranger_msg_policy set default 1;
alter table users alter column stranger_msg_policy set not null;

alter table users drop constraint if exists users_stranger_msg_policy_ck;
alter table users
    add constraint users_stranger_msg_policy_ck check (stranger_msg_policy in (0, 1, 2));

drop table if exists user_privacy_settings;
