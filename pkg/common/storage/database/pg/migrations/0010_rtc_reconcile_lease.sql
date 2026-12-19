-- AIM RTC 第五阶段：对账任务多实例选主租约。
-- 用一行带过期时间的租约替代会话级 PostgreSQL advisory lock：
--   - 并发实例通过 INSERT ... ON CONFLICT DO UPDATE ... WHERE lease_until <= now 原子抢占；
--   - 进程崩溃/旧连接僵死时租约自动过期，不会永久阻塞其它实例的对账与清理。
-- 回滚 SQL：
--   DROP TABLE IF EXISTS rtc_reconcile_lease;
CREATE TABLE IF NOT EXISTS rtc_reconcile_lease (
    name        TEXT PRIMARY KEY,
    owner       TEXT NOT NULL DEFAULT '',
    lease_until BIGINT NOT NULL DEFAULT 0,
    updated_at  BIGINT NOT NULL DEFAULT 0
);

COMMENT ON TABLE rtc_reconcile_lease IS 'RTC 主动对账任务 leader 租约（多实例互斥，过期自动释放）';
COMMENT ON COLUMN rtc_reconcile_lease.name IS '任务名，当前固定为 media_reconcile';
COMMENT ON COLUMN rtc_reconcile_lease.owner IS '持有者实例标识（hostname-pid-启动纳秒）';
COMMENT ON COLUMN rtc_reconcile_lease.lease_until IS '租约到期时间（Unix 毫秒），<= 当前时间可被其它实例抢占';