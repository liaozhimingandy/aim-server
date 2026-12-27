-- 0031_aim_team_notifications.sql
-- AIM 团队系统账号 + 账号事件通知台账。
--
-- 设计要点：
--   1) 系统账号采用「正式 IM 用户实体」方案（方案 A）：复用 im_user、消息、会话、
--      未读、同步、Push 全套既有链路，不再另造一套通知体系。
--   2) 官方身份用已有字段表达：app_manager_level = 3（constant.AppNotificationAdmin，
--      与 OpenIM 通知账号语义一致）标记为官方通知账号；user_name = aim_team 作为保留标识；
--      ex 里写 is_system / description 供各端展示认证标识。
--   3) 账号事件台账 im_account_event 只承担两件事：事件幂等（event_id 主键）与投递结果记录，
--      不复制消息内容，不替代消息表。
--   4) 保留策略：默认保留 180 天（见文件末尾注释），由现有清理任务按 created_at 删除；
--      删除台账不影响已投递的 IM 通知消息。
--
-- 回滚：
--   drop table if exists im_account_event;
--   delete from im_user where user_id = 'u_aim_team';

-- ---------- 1. AIM 团队系统账号 ----------
-- 固定 user_id，便于服务端配置 share.aimTeamUserID 与各端官方身份识别；
-- 不设置 account_id（系统账号不属于任何账户中心身份），因此不会被普通登录流程占用。
insert into im_user (user_id, nickname, face_url, ex, app_manager_level, user_name)
values (
    'u_aim_team',
    'AIM 团队',
    '',
    '{"is_system":true,"system_account":"aim_team","display_name":"AIM 团队","display_name_en":"AIM Team","description":"AIM 官方系统通知账号","verified":true}',
    3,
    'aim_team'
)
on conflict (user_id) do update
    set nickname          = excluded.nickname,
        user_name         = excluded.user_name,
        app_manager_level = excluded.app_manager_level,
        ex                = excluded.ex,
        update_time       = now();

comment on column im_user.app_manager_level is
    '账号管理级别：0 普通用户；2 应用管理员；3 官方通知账号（AIM 团队）';

-- ---------- 2. 账号事件台账（幂等 + 投递结果） ----------
create table if not exists im_account_event (
    event_id      text        primary key,
    event_type    text        not null,
    user_id       text        not null,
    account_id    text        not null default '',
    device_id     text        not null default '',
    source        text        not null default '',
    risk_level    text        not null default 'info',
    status        text        not null default 'pending',
    server_msg_id text        not null default '',
    client_msg_id text        not null default '',
    last_error    text        not null default '',
    payload       text        not null default '',
    occurred_at   timestamptz not null,
    created_at    timestamptz not null default now(),
    updated_at    timestamptz not null default now(),
    constraint ck_im_account_event_status check (status in ('pending', 'sent', 'failed', 'skipped')),
    constraint ck_im_account_event_risk check (risk_level in ('info', 'warning', 'critical'))
);

comment on table im_account_event is
    'AIM 团队账号事件台账：event_id 主键保证同一事件只投递一次；默认保留 180 天';
comment on column im_account_event.event_id is
    '确定性事件 ID：同类型同一对象重复触发时 ID 相同，从而在数据库层天然幂等';
comment on column im_account_event.status is
    'pending 已认领待投递；sent 已投递；failed 投递失败（可重试）；skipped 策略判定不通知';

-- 用户维度的通知历史（客户端「查看历史通知」与客服排障用）
create index if not exists idx_im_account_event_user_time
    on im_account_event (user_id, occurred_at desc);
-- 类型维度的运维统计（例如 new_device_login 突增）
create index if not exists idx_im_account_event_type_time
    on im_account_event (event_type, created_at desc);
-- 失败重试扫描
create index if not exists idx_im_account_event_status
    on im_account_event (status, updated_at)
    where status in ('pending', 'failed');