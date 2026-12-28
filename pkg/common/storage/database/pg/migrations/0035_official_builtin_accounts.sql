-- 0035_official_builtin_accounts.sql
-- AIM 内置官方账号：安全中心 / 产品公告 / 帮助中心。
--
-- 设计要点：
--   1) 与 0033 的 AIM Team 保持一致：官方账号是独立业务主体，
--      私聊靠「消息传输身份」(im_user_id) 走既有 IM 链路。
--      因此每个内置账号都配一个固定 user_id 的系统 im_user，不新建第二套消息体系。
--   2) 系统用户不设 account_id、不参与登录（与 0031 的 u_aim_team 同一约束），
--      避免被普通注册/登录流程占用。
--   3) 账号建为 VERIFIED + ACTIVE，能力按职责最小化：
--        - 安全中心：可发布、可广播（安全通知必须能触达，见广播 notify_key=announcement）
--        - 产品公告：可发布、可广播
--        - 帮助中心：可发布、可私聊回复、可自动回复；不给广播，避免变成营销号
--   4) 全部幂等：on conflict do update，重复迁移不会重复建号、不会覆盖运营改过的资料。
--   5) 不推荐排序压过 AIM Team（AIM Team sort_weight=1000 最高）。
--
-- 回滚：
--   delete from im_official_account where official_account_id in
--       ('oa_aim_security','oa_aim_product','oa_aim_help');
--   delete from im_user where user_id in ('u_aim_security','u_aim_product','u_aim_help');

-- ---------- 1. 传输身份（系统用户） ----------
insert into im_user (user_id, nickname, face_url, ex, app_manager_level, user_name)
values
    ('u_aim_security', 'AIM 安全中心', '',
     '{"is_system":true,"system_account":"aim_security","display_name":"AIM 安全中心","description":"AIM 官方安全通知账号","verified":true}',
     3, 'aim_security'),
    ('u_aim_product', 'AIM 产品公告', '',
     '{"is_system":true,"system_account":"aim_product","display_name":"AIM 产品公告","description":"AIM 官方产品与版本公告账号","verified":true}',
     3, 'aim_product'),
    ('u_aim_help', 'AIM 帮助中心', '',
     '{"is_system":true,"system_account":"aim_help","display_name":"AIM 帮助中心","description":"AIM 官方使用帮助与问题解答账号","verified":true}',
     3, 'aim_help')
on conflict (user_id) do update
    set nickname          = excluded.nickname,
        user_name         = excluded.user_name,
        app_manager_level = excluded.app_manager_level,
        ex                = excluded.ex,
        update_time       = now();

-- ---------- 2. 官方账号主体 ----------
insert into im_official_account (
    official_account_id, username, name, avatar_url, description, category,
    verification_status, account_status, owner_type, owner_id, owner_name, im_user_id,
    capabilities, verified_at, recommended, sort_weight, created_by
) values
    ('oa_aim_security', 'aim_security', 'AIM 安全中心', '',
     '账号安全、风险提示与安全事件通知。', 'PLATFORM',
     'VERIFIED', 'ACTIVE', 'PLATFORM', 'aim', 'AIM', 'u_aim_security',
     '{"post":true,"broadcast":true,"direct_message":true,"auto_reply":false,"menu":false,"service_team":false,"open_api":false,"analytics":true}'::jsonb,
     now(), true, 900, 'system'),
    ('oa_aim_product', 'aim_product', 'AIM 产品公告', '',
     '版本发布、功能更新与已知问题说明。', 'PLATFORM',
     'VERIFIED', 'ACTIVE', 'PLATFORM', 'aim', 'AIM', 'u_aim_product',
     '{"post":true,"broadcast":true,"direct_message":true,"auto_reply":false,"menu":false,"service_team":false,"open_api":false,"analytics":true}'::jsonb,
     now(), true, 800, 'system'),
    ('oa_aim_help', 'aim_help', 'AIM 帮助中心', '',
     '使用帮助、常见问题与问题反馈入口。', 'PLATFORM',
     'VERIFIED', 'ACTIVE', 'PLATFORM', 'aim', 'AIM', 'u_aim_help',
     '{"post":true,"broadcast":false,"direct_message":true,"auto_reply":true,"menu":true,"service_team":false,"open_api":false,"analytics":true}'::jsonb,
     now(), true, 700, 'system')
on conflict (official_account_id) do update
    set im_user_id  = excluded.im_user_id,
        category    = excluded.category,
        owner_type  = excluded.owner_type,
        updated_at  = now();

-- ---------- 3. OWNER 成员（平台自身持有，便于平台后台操作） ----------
insert into im_official_account_member (official_account_id, user_id, role, status, invited_by)
values
    ('oa_aim_security', 'u_aim_security', 'OWNER', 'ACTIVE', 'system'),
    ('oa_aim_product', 'u_aim_product', 'OWNER', 'ACTIVE', 'system'),
    ('oa_aim_help', 'u_aim_help', 'OWNER', 'ACTIVE', 'system')
on conflict (official_account_id, user_id) do nothing;