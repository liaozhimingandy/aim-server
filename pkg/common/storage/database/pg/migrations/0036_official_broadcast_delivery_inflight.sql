-- 0036_official_broadcast_delivery_inflight.sql
-- 广播投递台账引入「在途（SENDING）」状态，修复并发重复推送。
--
-- 问题：原实现 claimDeliveryBatch 只做 attempts+1，状态仍停留 PENDING。
--   worker A 领取 200 条推送期间，worker B（API 内联投递与 cron 每分钟一次并发，
--   或多实例 cron）可以再次领到同一批行 → 同一用户收到两条相同通知。
--   这直接违反「不能因广播任务重试产生重复通知」的验收要求。
--
-- 方案：领取即置 SENDING（带 updated_at），推送完成/失败再落 DELIVERED/PENDING/FAILED；
--   进程崩溃遗留的 SENDING 由「超过 10 分钟」的租约超时回收，保证不永久卡死。
--
-- 回滚（必须先清掉在途行，否则旧约束无法重建）：
--   update im_official_account_broadcast_delivery set status='PENDING' where status='SENDING';
--   alter table im_official_account_broadcast_delivery drop constraint ck_im_official_account_broadcast_delivery_status;
--   alter table im_official_account_broadcast_delivery add constraint ck_im_official_account_broadcast_delivery_status
--       check (status in ('PENDING','DELIVERED','FAILED','SKIPPED'));
--   alter table im_official_account_broadcast_delivery drop column updated_at;

alter table im_official_account_broadcast_delivery
    add column if not exists updated_at timestamptz not null default now();

comment on column im_official_account_broadcast_delivery.updated_at is
    '行状态最后变更时间；SENDING 行超过租约（10 分钟）视为进程崩溃，可被重新领取';

alter table im_official_account_broadcast_delivery
    drop constraint if exists ck_im_official_account_broadcast_delivery_status;

alter table im_official_account_broadcast_delivery
    add constraint ck_im_official_account_broadcast_delivery_status check (
        status in ('PENDING', 'SENDING', 'DELIVERED', 'FAILED', 'SKIPPED'));

-- 只为在途行建部分索引：租约回收扫描量极小，不影响主表写入。
create index if not exists idx_im_official_account_broadcast_delivery_inflight
    on im_official_account_broadcast_delivery (updated_at)
    where status = 'SENDING';

-- 收敛扫描需要同时看 PENDING 与 SENDING，补一个复合索引的等价部分索引。
create index if not exists idx_im_official_account_broadcast_delivery_outstanding
    on im_official_account_broadcast_delivery (broadcast_id)
    where status in ('PENDING', 'SENDING');