-- 用户账号禁用与全平台会话管控（0016）。
-- 账号状态以 im_user 上的正式、可索引字段为唯一权威，不复用 ex；
-- 所有禁用/恢复/强制下线操作写入 im_user_ban_record，作为可追溯的审计与封禁历史。

alter table im_user
    add column if not exists account_status smallint not null default 0,
    add column if not exists account_disabled_at timestamptz,
    add column if not exists account_disabled_until timestamptz,
    add column if not exists account_disabled_reason text not null default '',
    add column if not exists account_disabled_by text not null default '';

do $$
begin
    if not exists (
        select 1 from pg_constraint where conname = 'im_user_account_status_ck'
    ) then
        alter table im_user add constraint im_user_account_status_ck
            check (account_status in (0, 1, 2));
    end if;
end $$;

comment on column im_user.account_status is '账号状态：0=normal，1=disabled，2=deleted';
comment on column im_user.account_disabled_at is '当前封禁开始时间（解除后清空）';
comment on column im_user.account_disabled_until is '临时封禁截止时间；NULL 表示未封禁或永久封禁';
comment on column im_user.account_disabled_reason is '当前封禁原因（解除后清空）';
comment on column im_user.account_disabled_by is '当前封禁操作管理员 ID（解除后清空）';

create index if not exists idx_im_user_account_status
    on im_user (account_status, account_disabled_until)
    where account_status <> 0;

create table if not exists im_user_ban_record (
    id                text        primary key,
    operation_id      text        not null,
    request_id        text        not null default '',
    user_id           text        not null,
    target_user_id    text        not null,
    operator_admin_id text        not null default '',
    operation_type    text        not null,
    reason            text        not null default '',
    ban_type          text        not null default '',
    start_at          timestamptz,
    expire_at         timestamptz,
    status            text        not null default 'active',
    before_status     smallint    not null default 0,
    after_status      smallint    not null default 0,
    operation_time    timestamptz not null default now(),
    operation_result  text        not null default 'pending',
    failure_reason    text        not null default '',
    source            text        not null default 'admin_api',
    released_at       timestamptz,
    released_by       text        not null default '',
    release_reason    text        not null default '',
    created_at        timestamptz not null default now(),
    updated_at        timestamptz not null default now(),
    constraint im_user_ban_record_operation_type_ck
        check (operation_type in ('disable', 'enable', 'force_logout', 'auto_expire')),
    constraint im_user_ban_record_ban_type_ck
        check (ban_type in ('', 'temporary', 'permanent')),
    constraint im_user_ban_record_status_ck
        check (status in ('active', 'expired', 'revoked', 'completed')),
    constraint im_user_ban_record_result_ck
        check (operation_result in ('pending', 'success', 'partial', 'failed')),
    constraint im_user_ban_record_expire_ck
        check (operation_type <> 'disable' or (ban_type = 'permanent' and expire_at is null)
               or (ban_type = 'temporary' and expire_at is not null) or ban_type = '')
);

comment on table im_user_ban_record is '用户账号禁用/恢复/强制下线操作审计与封禁记录；只记录管理员标识与原因，不保存任何 Token 或会话凭证';
comment on column im_user_ban_record.status is 'disable 记录：active=生效中，expired=临期自动到期，revoked=管理员恢复；enable/force_logout/auto_expire 记录为 completed';
comment on column im_user_ban_record.operation_result is '编排结果：pending/success/partial/failed，partial 表示数据库已生效但部分在线资源清理失败可重试';

create unique index if not exists uniq_im_user_ban_record_operation_id
    on im_user_ban_record (operation_id);
create unique index if not exists uniq_im_user_ban_record_request
    on im_user_ban_record (request_id)
    where request_id <> '';
create index if not exists idx_im_user_ban_record_user_time
    on im_user_ban_record (user_id, operation_time desc);
create index if not exists idx_im_user_ban_record_active_expire
    on im_user_ban_record (expire_at)
    where operation_type = 'disable' and status = 'active' and expire_at is not null;