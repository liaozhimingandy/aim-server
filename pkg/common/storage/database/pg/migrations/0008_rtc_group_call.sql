-- AIM RTC 第四阶段：群组语音/视频通话数据模型。
--
-- 设计要点：
--   1. 不修改 rtc_calls（单人通话二列模型 caller_id/callee_id 无法承载多人），
--      新增 rtc_group_calls（每场群通话一行）+ rtc_group_call_members（每场通话每用户一行）。
--      成员表以 (call_id, user_id) 为主键：一个用户在同一场群通话里只占一个名额，
--      多设备通过同一行上的 device_id / participant_identity 原子替换，不额外占用人数。
--   2. rtc_group_calls 部分唯一索引 uniq_rtc_group_calls_active_group 在数据库层保证
--      「同一个群同一时刻最多一场活跃群通话」，跨实例有效。
--   3. 人数名额口径 = join_state IN (4 joined, 9 disconnected)：
--      disconnected 在宽限期内继续保留名额，宽限到期由扫描任务转为 left(5) 释放。
--      invited(1)/ringing(2)/accepted(3)/left(5)/rejected(6)/timeout(7)/removed(8) 不占名额。
--   4. 通话记录消息沿用第三阶段 outbox 思路：终态行上记录 msg_status / message_id，
--      由扫描任务幂等补发，数据库级幂等仍由 messages 的 (conversation_id, sender_id,
--      client_msg_id) 唯一约束与 ClientMsgID='rtc_call_record_<call_id>' 保证。

CREATE TABLE IF NOT EXISTS rtc_group_calls (
    call_id          TEXT     PRIMARY KEY,
    group_id         TEXT     NOT NULL,
    room_name        TEXT     NOT NULL,
    call_type        SMALLINT NOT NULL,                 -- 1=audio 2=video
    initiator_id     TEXT     NOT NULL,
    initiator_device TEXT     NOT NULL DEFAULT '',
    state            SMALLINT NOT NULL DEFAULT 1,       -- 1=active 4=ended
    max_participants INTEGER  NOT NULL DEFAULT 9,       -- 发起时由服务端按 callType 固化
    created_time     BIGINT   NOT NULL,
    started_time     BIGINT   NOT NULL DEFAULT 0,       -- 首个其他成员 joined 的时间（真正开始）
    end_time         BIGINT   NOT NULL DEFAULT 0,
    end_reason       TEXT     NOT NULL DEFAULT '',
    room_cleaned     BOOLEAN  NOT NULL DEFAULT FALSE,   -- LiveKit room 是否已确认删除
    msg_status       SMALLINT NOT NULL DEFAULT 0,       -- 0=未生成 1=待生成 2=已生成 3=永久失败(如群已解散)
    msg_attempts     SMALLINT NOT NULL DEFAULT 0,
    message_id       TEXT     NOT NULL DEFAULT '',
    message_time     BIGINT   NOT NULL DEFAULT 0,
    update_time      BIGINT   NOT NULL DEFAULT 0
);

-- 同一个群同时只允许一场活跃（state=1）群通话；跨实例由 PostgreSQL 唯一索引兜底。
CREATE UNIQUE INDEX IF NOT EXISTS uniq_rtc_group_calls_active_group
    ON rtc_group_calls (group_id) WHERE state = 1;
CREATE INDEX IF NOT EXISTS idx_rtc_group_calls_msg_pending
    ON rtc_group_calls (msg_status, end_time) WHERE msg_status = 1;
CREATE UNIQUE INDEX IF NOT EXISTS uniq_rtc_group_calls_message_id
    ON rtc_group_calls (message_id) WHERE message_id <> '';

CREATE TABLE IF NOT EXISTS rtc_group_call_members (
    call_id              TEXT     NOT NULL,
    group_id             TEXT     NOT NULL,
    user_id              TEXT     NOT NULL,
    device_id            TEXT     NOT NULL DEFAULT '',   -- 当前唯一活动媒体设备
    participant_identity TEXT     NOT NULL DEFAULT '',  -- 服务端生成的 LiveKit identity
    join_state           SMALLINT NOT NULL DEFAULT 1,   -- 1 invited 2 ringing 3 accepted 4 joined 5 left 6 rejected 7 timeout 8 removed 9 disconnected
    invited_by           TEXT     NOT NULL DEFAULT '',
    joined_at            BIGINT   NOT NULL DEFAULT 0,   -- 首次进入 joined 的时间
    left_at              BIGINT   NOT NULL DEFAULT 0,
    disconnect_deadline  BIGINT   NOT NULL DEFAULT 0,   -- disconnected 宽限截止时间（毫秒）
    end_reason           TEXT     NOT NULL DEFAULT '',
    update_time          BIGINT   NOT NULL DEFAULT 0,
    PRIMARY KEY (call_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_rtc_group_call_members_call_state
    ON rtc_group_call_members (call_id, join_state);
CREATE INDEX IF NOT EXISTS idx_rtc_group_call_members_user
    ON rtc_group_call_members (user_id, join_state);