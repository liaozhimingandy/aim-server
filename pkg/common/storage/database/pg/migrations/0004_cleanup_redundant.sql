-- 0004：清理冗余索引与未被引用的表（代码审计结论，均可安全删除）
-- 1) messages_conv_seq_idx 与 messages_conv_seq_uq 唯一约束生成的索引列完全相同，属重复索引，写入时额外放大开销。
drop index if exists messages_conv_seq_idx;

-- 2) 以下三张表在 Mongo 迁移设计中预留，但全仓库 Go 代码无任何读写引用，保留只会增加备份与维护成本。
drop table if exists message_deletions;
drop table if exists version_states;
drop table if exists subscribe_users;
