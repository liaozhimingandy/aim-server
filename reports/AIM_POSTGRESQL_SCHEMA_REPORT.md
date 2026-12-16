# AIM PostgreSQL 19 Schema 报告

Schema 文件：`pkg/common/storage/database/pg/migrations/0001_init.sql`（版本 `0001_init.sql`，执行 68ms，checksum 记录在 `schema_migrations`）。

在真实 PG19（`PostgreSQL 19.0 (Debian 19.0-2.pgdg13+1)`）执行，`public` schema 共 19 张表（含 `schema_migrations`）。

## 1. Collection → 表映射

| 原 MongoDB Collection | PostgreSQL 表 | 迁移状态 |
|---|---|---|
| `user` | `users` | 表已建，DAO 未迁移 |
| `friend` | `friends` | 表已建，DAO 未迁移 |
| `friend_version` | `version_logs`（`d_id/e_id` 区分） | 表已建，DAO 未迁移 |
| `friend_request` | `friend_requests` | 表已建，DAO 未迁移 |
| `black` | `blacklist` | 表已建，DAO 未迁移 |
| `group` | `groups` | 表已建，DAO 未迁移 |
| `group_member` | `group_members` | 表已建，DAO 未迁移 |
| `group_member_version` / `group_join_version` | `version_logs` | 表已建，DAO 未迁移 |
| `group_request` | `group_requests` | 表已建，DAO 未迁移 |
| `conversation` | `conversations` | 表已建，DAO 未迁移 |
| `conversation_version` | `version_logs` | 表已建，DAO 未迁移 |
| `msg`（`doc_id` + `msgs[]` 数组） | `messages` + `message_deletions` | 表已建，行式写入已实现并测试；运行时读写未接入 |
| `msg_idempotency` | `msg_idempotency` | **已迁移并接入运行时** |
| `seq` | `seq_conversations` | **已迁移并接入运行时** |
| `seq_user` | `seq_users` | 表已建，DAO 未迁移 |
| `s3`（对象元数据） | `objects` | 表已建，DAO 未迁移 |
| `log` | `logs` | 表已建，DAO 未迁移 |
| `subscribe_user` | `subscribe_users` | 表已建，DAO 未迁移 |

## 2. 关键约束与索引

- `messages`：`primary key (server_msg_id)`、`unique (conversation_id, seq)`；索引 `(conversation_id, seq)`、`(conversation_id, sender_id, client_msg_id)`、`(sender_id, send_time desc)`。
- `msg_idempotency`：`primary key (idempotency_key)`，`unique (conversation_id, sender_id, client_msg_id)`，`(status, create_time)` 索引。
- `seq_conversations`：`conversation_id` 主键，保证多实例并发不会创建重复高水位行。
- `friends`：`unique (owner_user_id, friend_user_id)`；`group_members`：`primary key (group_id, user_id)`；`blacklist`：`primary key (owner_user_id, block_user_id)`；`conversations`：`primary key (owner_user_id, conversation_id)`。
- `objects`：`primary key (name, user_id)`（对应原 `_id = name+userID`）。
- 外键：首版不建物理外键，依靠唯一约束 + 应用层事务保证完整性；理由是先完成结构与行为对齐，避免迁移期写入顺序导致的 FK 阻塞。此项列为后续待评审项。

## 3. JSONB 使用边界

仅三处使用 JSONB，且均不承担核心关系查询：

- `messages.options`（原 `map[string]bool`）
- `messages.offline_push`（推送参数快照）
- `version_logs.logs`（增量日志数组，结构随实体不同）

其余字段全部落到普通列；未把 Mongo 文档整体塞入 JSONB。

## 4. 消息模型变更要点

原模型：单文档 `doc_id=<conversationID>:<index>`，`msgs` 数组内嵌 `msg`，通过数组下标更新。
新模型：一条消息一行，`seq` 为普通列；`del_list` 数组拆为 `message_deletions(server_msg_id, user_id)` 关联表。

`messages` 字段：`server_msg_id, conversation_id, seq, client_msg_id, sender_id, recv_id, group_id, session_type, msg_from, content_type, content, sender_platform_id, sender_nickname, sender_face_url, status, is_read, options, offline_push, at_user_id_list, attached_info, ex, send_time, create_time, update_time`。

## 5. Migration 管理

- 版本表 `schema_migrations(version, checksum, applied_at, duration_ms)`。
- 重复执行：同版本 checksum 一致则跳过；内容变化则拒绝执行（防止已上线库被隐式改表）。
- 每个 Migration 在单事务内执行，失败整版回滚。
- 本次实测：连续执行两次均成功，`schema_migrations` 行数保持 1。

## 6. 未覆盖的 Schema 决策

- 用户/好友/群等表的 DAO 尚未迁移，字段与索引可能在实现阶段调整（例如群成员角色索引、会话未读计数）。
- 未读计数当前由 Redis 维护，是否落 PG 列为后续决策，不在本版 Schema 中预置列。
