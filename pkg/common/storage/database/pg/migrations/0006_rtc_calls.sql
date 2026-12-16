-- AIM RTC 通话记录：服务端是通话状态的唯一权威来源。
-- call_id 由服务端生成，room_name 与每次通话一一对应，客户端不得自行选择。
CREATE TABLE IF NOT EXISTS rtc_calls (
    call_id        TEXT PRIMARY KEY,
    room_name      TEXT        NOT NULL,
    call_type      SMALLINT    NOT NULL,               -- 1=audio 2=video
    caller_id      TEXT        NOT NULL,
    callee_id      TEXT        NOT NULL,
    caller_device  TEXT        NOT NULL DEFAULT '',
    callee_device  TEXT        NOT NULL DEFAULT '',
    state          SMALLINT    NOT NULL,               -- 见 internal/rtc 的状态定义
    end_reason     TEXT        NOT NULL DEFAULT '',
    create_time    BIGINT      NOT NULL,
    update_time    BIGINT      NOT NULL,
    answered_time  BIGINT      NOT NULL DEFAULT 0,
    end_time       BIGINT      NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_rtc_calls_callee_state ON rtc_calls (callee_id, state, create_time);
CREATE INDEX IF NOT EXISTS idx_rtc_calls_caller_state ON rtc_calls (caller_id, state, create_time);
