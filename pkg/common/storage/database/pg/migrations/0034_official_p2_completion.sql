-- 0034_official_p2_completion.sql
-- AIM 官方账号 P2 验收收尾：内容人工审核 + 审核策略开关。
--
-- 设计要点：
--   1) 只新增列与索引，不改任何历史迁移、不动既有数据语义。
--   2) 审核与发布状态解耦：post.status 仍表示「内容生命周期」
--      （DRAFT/PUBLISHED/SCHEDULED/WITHDRAWN/DELETED）；
--      moderation_status 表示「平台人工审核结论」
--      （NONE 无需审核 / PENDING 待审 / APPROVED 通过 / REJECTED 驳回）。
--   3) require_content_review 由平台管理员按账号设置（不是按 category 硬编码），
--      开启后运营点击发布只会把内容置为待审，不会自动对外可见。
--   4) 定时发布与认证过期由 cron 任务收敛，这里只提供必要的查询索引。

alter table im_official_account
    add column if not exists require_content_review boolean not null default false;

alter table im_official_account_post
    add column if not exists moderation_status text not null default 'NONE',
    add column if not exists moderation_note   text not null default '',
    add column if not exists moderated_by      text not null default '',
    add column if not exists moderated_at      timestamptz;

do $$
begin
    if not exists (
        select 1 from pg_constraint where conname = 'ck_im_official_account_post_moderation'
    ) then
        alter table im_official_account_post
            add constraint ck_im_official_account_post_moderation
            check (moderation_status in ('NONE', 'PENDING', 'APPROVED', 'REJECTED'));
    end if;
end $$;

-- 待审队列（平台后台按待审时间取）。
create index if not exists idx_im_official_account_post_moderation
    on im_official_account_post (moderation_status, created_at asc)
    where moderation_status in ('PENDING', 'REJECTED');

-- 定时发布扫描：只扫 SCHEDULED 且有 publish_at 的行。
create index if not exists idx_im_official_account_post_scheduled
    on im_official_account_post (publish_at asc)
    where status = 'SCHEDULED';

-- 认证过期扫描：只扫已认证且有有效期的行。
create index if not exists idx_im_official_account_verify_expire
    on im_official_account (verification_expires_at asc)
    where verification_status = 'VERIFIED' and verification_expires_at is not null;

-- 广播投递重试扫描：PENDING 的行按创建时间领取。
create index if not exists idx_im_official_account_broadcast_delivery_pending
    on im_official_account_broadcast_delivery (broadcast_id, created_at asc)
    where status = 'PENDING';