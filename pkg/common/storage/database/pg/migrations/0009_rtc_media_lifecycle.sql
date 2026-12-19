-- AIM RTC 第五阶段：LiveKit 媒体生命周期管理（Webhook 事件、Room 清理队列、对账异常）。
-- 本迁移只新增表与可空/默认列，不修改既有列语义，不删除任何历史数据；可按文件末尾注释回滚。

-- 1) LiveKit Webhook 事件持久化与去重。
--    event_id 使用 LiveKit WebhookEvent.id（uuid）；若上游未带 id，则使用请求体 sha256 指纹（前缀 fp_）。
--    同一 event_id 只能入库一次（数据库唯一索引，而非内存 Map），重复投递直接判重。
CREATE TABLE IF NOT EXISTS rtc_webhook_events (
    id                BIGSERIAL   PRIMARY KEY,
    event_id          TEXT        NOT NULL,
    fingerprint       TEXT        NOT NULL DEFAULT '',
    event_type        TEXT        NOT NULL DEFAULT '',
    event_time        BIGINT      NOT NULL DEFAULT 0,   -- LiveKit createdAt(秒) * 1000；无则为接收时间
    room_name         TEXT        NOT NULL DEFAULT '',
    call_id           TEXT        NOT NULL DEFAULT '',
    call_kind         SMALLINT    NOT NULL DEFAULT 0,   -- 0 未知 1 单人 2 群
    participant_id    TEXT        NOT NULL DEFAULT '',  -- LiveKit participant identity
    payload           TEXT        NOT NULL,             -- 原始请求体（脱敏：不含任何密钥/token；JWT 在 Authorization 头，不入库）
    status            SMALLINT    NOT NULL DEFAULT 0,   -- 0 待处理 1 已处理 2 处理失败待重试 4 重试耗尽（死信）
    outcome           TEXT        NOT NULL DEFAULT '',  -- 处理结果：applied / stale_ignored / rejected_unexpected_participant / cleanup_confirmed ...
    attempts          INT         NOT NULL DEFAULT 0,
    next_retry_at     BIGINT      NOT NULL DEFAULT 0,
    last_error        TEXT        NOT NULL DEFAULT '',
    received_at       BIGINT      NOT NULL,
    processed_at      BIGINT      NOT NULL DEFAULT 0,
    update_time       BIGINT      NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS uniq_rtc_webhook_events_event_id ON rtc_webhook_events (event_id);
CREATE INDEX IF NOT EXISTS idx_rtc_webhook_events_pending ON rtc_webhook_events (status, next_retry_at);
CREATE INDEX IF NOT EXISTS idx_rtc_webhook_events_call ON rtc_webhook_events (call_id, event_type, event_time);

-- 2) 媒体 Room 清理队列：单人/群通话终态统一登记待清理 Room，失败指数退避重试，
--    达到重试上限后置 flagged_manual 并写入异常队列（对账异常）。
CREATE TABLE IF NOT EXISTS rtc_room_cleanup (
    call_id           TEXT        PRIMARY KEY,
    call_kind         SMALLINT    NOT NULL,             -- 1 单人 2 群
    room_name         TEXT        NOT NULL,
    status            SMALLINT    NOT NULL DEFAULT 0,   -- 0 待清理/重试中 1 已清理
    attempts          INT         NOT NULL DEFAULT 0,
    last_error        TEXT        NOT NULL DEFAULT '',
    next_retry_at     BIGINT      NOT NULL DEFAULT 0,
    flagged_manual    BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at        BIGINT      NOT NULL,
    updated_at        BIGINT      NOT NULL,
    cleaned_at        BIGINT      NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_rtc_room_cleanup_pending ON rtc_room_cleanup (status, next_retry_at);

-- 3) 对账异常队列：自动修复的记为 resolved(1) 供审计；无法自动修复的保持 open(0) 并告警。
CREATE TABLE IF NOT EXISTS rtc_reconcile_anomalies (
    id                BIGSERIAL   PRIMARY KEY,
    anomaly_key       TEXT        NOT NULL,
    kind              TEXT        NOT NULL,             -- room_missing / room_leaked_after_end / unknown_room / cleanup_exhausted / unexpected_participant / participant_missing / livekit_query_failed / webhook_dead_letter ...
    call_id           TEXT        NOT NULL DEFAULT '',
    call_kind         SMALLINT    NOT NULL DEFAULT 0,
    group_id          TEXT        NOT NULL DEFAULT '',
    room_name         TEXT        NOT NULL DEFAULT '',
    detail            TEXT        NOT NULL DEFAULT '',
    status            SMALLINT    NOT NULL DEFAULT 0,   -- 0 open 1 resolved
    occurrences       INT         NOT NULL DEFAULT 1,
    created_at        BIGINT      NOT NULL,
    last_seen_at      BIGINT      NOT NULL,
    resolved_at       BIGINT      NOT NULL DEFAULT 0,
    update_time       BIGINT      NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS uniq_rtc_reconcile_anomalies_key ON rtc_reconcile_anomalies (anomaly_key);
CREATE INDEX IF NOT EXISTS idx_rtc_reconcile_anomalies_status ON rtc_reconcile_anomalies (status, last_seen_at);

-- 4) 群成员媒体事件水位：用于 Webhook 乱序/延迟保护（旧事件不得覆盖更新的媒体状态）。
--    只新增带默认值的列，旧代码/旧数据完全兼容。
ALTER TABLE rtc_group_call_members
    ADD COLUMN IF NOT EXISTS last_media_event_time BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_media_event_id   TEXT   NOT NULL DEFAULT '';

-- 回滚方案（仅在需要彻底撤回第五阶段结构时手工执行；三张新表数据不影响既有表）：
--   DROP TABLE IF EXISTS rtc_reconcile_anomalies;
--   DROP TABLE IF EXISTS rtc_room_cleanup;
--   DROP TABLE IF EXISTS rtc_webhook_events;
--   ALTER TABLE rtc_group_call_members DROP COLUMN IF EXISTS last_media_event_id;
--   ALTER TABLE rtc_group_call_members DROP COLUMN IF EXISTS last_media_event_time;
--   DELETE FROM schema_migrations WHERE version = '0009_rtc_media_lifecycle.sql';