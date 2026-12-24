-- Message reactions (独立于 Sticker 与普通消息的消息回应能力)。
--
-- 设计要点：
--   1. 唯一索引保证「同一用户对同一消息的同一 Reaction」幂等，重复添加不会产生第二行、也不会重复计数。
--   2. message_id 由服务端从请求参数校验后写入，拒绝客户端伪造的用户身份（user_id 一律来自认证 Token）。
--   3. conversation_id 冗余存储，便于按会话一次性拉取可见消息的回应（离线/多设备补同步）。
--   4. 原消息被撤回或删除时，回应行不物理删除（保留审计），读取时按消息状态过滤。

create table if not exists im_message_reaction (
  id              bigserial primary key,
  message_id      varchar(128) not null,
  conversation_id varchar(128) not null,
  user_id         varchar(64)  not null,
  emoji           varchar(32)  not null,
  created_at      timestamptz  not null default now()
);

create unique index if not exists uq_im_message_reaction
  on im_message_reaction (message_id, user_id, emoji);

create index if not exists idx_im_message_reaction_message
  on im_message_reaction (message_id);

create index if not exists idx_im_message_reaction_conversation
  on im_message_reaction (conversation_id, created_at desc);