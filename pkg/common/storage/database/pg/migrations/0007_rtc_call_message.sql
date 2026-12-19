-- RTC 通话记录接入 IM 消息体系：在 rtc_calls 上记录"消息生成"状态，
-- 形成一张随通话行天然唯一的 outbox，不需要新建通话消息表。
--   msg_status: 0=未生成（未终结或历史上线前已终结）1=待生成 2=已生成
--   msg_attempts: 生成尝试次数，仅用于观测与告警
--   message_id: 落库后的 serverMsgID，可用于回溯核对
--   message_time: 消息发送时间
ALTER TABLE rtc_calls
    ADD COLUMN IF NOT EXISTS msg_status   SMALLINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS msg_attempts SMALLINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS message_id   TEXT     NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS message_time BIGINT   NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_rtc_calls_msg_pending ON rtc_calls (msg_status, end_time);
CREATE UNIQUE INDEX IF NOT EXISTS uniq_rtc_calls_message_id ON rtc_calls (message_id) WHERE message_id <> '';