-- =============================================================================
-- AIM 历史媒体 URL 兼容修复（幂等 / 可回滚 / 不删数据）
--
-- 背景
--   AIM Server 早期在 internal/api/third.go 里用 c.Request.Host 拼接媒体对象地址，
--   凡是客户端经内网 IP、容器地址、明文 http 入口访问过，写入消息体的 URL 就被
--   "入口污染"，例如：
--       http://192.168.0.105:10002/object/aim/aim/data/<hash>
--       http://localhost:10002/object/...
--       http://host.docker.internal:10005/...
--   换网络（4G / 公网 / 其他 Wi-Fi）后这些地址必然打不开。
--
-- 修复后的写入路径
--   AIM_OBJECT_URL_PREFIX=https://api.aim.alsoapp.com/object/
--   已改为固定配置，不再取请求 Host（见 internal/api/third.go SetObjectURLPrefix）。
--
-- 本脚本只做一件事
--   把历史数据里的"内网/回环/明文入口 + /object/"前缀，改写成固定公网前缀。
--   对象 Key、路径、查询参数一律保持不变，因此不会导致对象失效。
--
-- 使用方式（务必按顺序，且先在预发/备份库演练）
--   0) pg_dump -Fc -f aim_before_media_url_fix.dump <db>          -- 必做
--   1) psql -f 20261224_media_url_host_fix.sql -v ON_ERROR_STOP=1 -- 只跑第 1 段统计
--   2) 人工确认统计结果符合预期
--   3) 打开事务执行第 2 段（备份表 + 改写），确认行数后 COMMIT
--   4) 回归：老会话里的图片/视频/语音/文件、头像、离线推送体
--   5) 需要回退时执行第 3 段（从备份表还原）
--
-- 严禁：不做全库字符串盲目替换；不改对象 Key；不删除任何行。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- 第 1 段：只读统计（先看清楚影响面，不改数据）
-- -----------------------------------------------------------------------------
-- 1.1 各脏前缀在消息正文中的命中量
select 'im_message.content:192.168' as scope, count(*) from im_message
 where content like '%192.168.%/object/%'
union all
select 'im_message.content:localhost', count(*) from im_message
 where content like '%localhost%/object/%'
union all
select 'im_message.content:127.0.0.1', count(*) from im_message
 where content like '%127.0.0.1%/object/%'
union all
select 'im_message.content:host.docker.internal', count(*) from im_message
 where content like '%host.docker.internal%/object/%'
union all
select 'im_message.content:http_object', count(*) from im_message
 where content like 'http://%/object/%'
union all
select 'im_message.sender_face_url:dirty', count(*) from im_message
 where sender_face_url like '%192.168.%' or sender_face_url like '%localhost%'
    or sender_face_url like '%127.0.0.1%' or sender_face_url like 'http://%/object/%'
union all
select 'users.face_url:dirty', count(*) from users
 where face_url like '%192.168.%' or face_url like '%localhost%'
    or face_url like '%127.0.0.1%' or face_url like 'http://%/object/%'
union all
select 'im_message.options:dirty', count(*) from im_message
 where options is not null and (options::text like '%192.168.%/object/%' or options::text like '%localhost%/object/%')
union all
select 'im_message.offline_push:dirty', count(*) from im_message
 where offline_push is not null and (offline_push::text like '%192.168.%/object/%' or offline_push::text like '%localhost%/object/%');

-- 1.2 抽样 20 条，人工肉眼确认确实是"入口污染"而不是别的合法内容
select server_msg_id, left(content, 220) as content_head
  from im_message
 where content like '%/object/%'
   and (content like '%192.168.%' or content like '%localhost%' or content like '%127.0.0.1%')
 order by create_time desc
 limit 20;

-- 1.3 发现脚本没覆盖到的列（例如后续新增的表）
select table_name, column_name, data_type
  from information_schema.columns
 where table_schema = 'public'
   and data_type in ('text', 'character varying', 'jsonb', 'json')
 order by table_name, column_name;

-- -----------------------------------------------------------------------------
-- 第 2 段：备份 + 改写（事务内执行；确认行数后再 COMMIT）
-- -----------------------------------------------------------------------------
begin;

-- 2.1 备份将被修改的整行（回滚就靠它；确认无误后可择期 drop）
create table if not exists im_message_media_url_backup_20261224 as
select server_msg_id, content, sender_face_url, options, offline_push, now() as backup_time
  from im_message
 where content like '%192.168.%/object/%'
    or content like '%localhost%/object/%'
    or content like '%127.0.0.1%/object/%'
    or content like '%host.docker.internal%/object/%'
    or content like 'http://%/object/%'
    or sender_face_url like '%192.168.%'
    or sender_face_url like '%localhost%'
    or sender_face_url like '%127.0.0.1%'
    or (options is not null and options::text like '%/object/%' and (options::text like '%192.168.%' or options::text like '%localhost%'));

create table if not exists users_face_url_backup_20261224 as
select user_id, face_url, now() as backup_time
  from users
 where face_url like '%192.168.%' or face_url like '%localhost%' or face_url like '%127.0.0.1%';

-- 2.2 消息正文：仅替换"入口 origin + /object/"，保留 /object/ 之后的路径与原 Key
--     顺序：先精确的内网/回环 origin，再统一把残留的 http://<任意host>/object/ 升级为固定前缀。
update im_message
   set content = regexp_replace(
                   content,
                   '(https?://)(192\.168\.[0-9]{1,3}\.[0-9]{1,3}|10\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3}|127\.0\.0\.1|localhost|host\.docker\.internal|0\.0\.0\.0)(:[0-9]{1,5})?/object/',
                   'https://api.aim.alsoapp.com/object/',
                   'g')
 where content ~ '(https?://)(192\.168\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.|127\.0\.0\.1|localhost|host\.docker\.internal|0\.0\.0\.0).*/object/';

-- 2.3 消息正文里残留的明文 http 公网入口（例如 http://api.aim.alsoapp.com/object/）
update im_message
   set content = replace(content, 'http://api.aim.alsoapp.com/object/', 'https://api.aim.alsoapp.com/object/')
 where content like 'http://api.aim.alsoapp.com/object/%';

-- 2.4 发送者头像
update im_message
   set sender_face_url = regexp_replace(
           sender_face_url,
           '(https?://)(192\.168\.[0-9]{1,3}\.[0-9]{1,3}|10\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3}|127\.0\.0\.1|localhost|host\.docker\.internal)(:[0-9]{1,5})',
           'https://api.aim.alsoapp.com',
           'g')
 where sender_face_url ~ '(https?://)(192\.168\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.|127\.0\.0\.1|localhost|host\.docker\.internal)(:[0-9]{1,5})';

-- 2.5 用户头像
update users
   set face_url = regexp_replace(
           face_url,
           '(https?://)(192\.168\.[0-9]{1,3}\.[0-9]{1,3}|10\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3}|127\.0\.0\.1|localhost|host\.docker\.internal)(:[0-9]{1,5})',
           'https://api.aim.alsoapp.com',
           'g')
 where face_url ~ '(https?://)(192\.168\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.|127\.0\.0\.1|localhost|host\.docker\.internal)(:[0-9]{1,5})';

-- 2.6 options / offline_push（jsonb）
--     这两列是"发送时刻的快照"，服务端只在投递时读取，不会作为历史消息展示来源；
--     对它们做字符串级替换会破坏 JSON 结构，因此本脚本**刻意不处理**。
--     如需处理，必须先按具体 key（例如 options->'url'）用 jsonb_set 逐条修正，
--     先 select 出受影响行人工确认，再单独提交一个脚本。

-- 2.7 复核：改完后不应再有内网 origin
select 'remaining_dirty_content' as check, count(*) from im_message
 where content ~ '(https?://)(192\.168\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.|127\.0\.0\.1|localhost|host\.docker\.internal).*/object/';

-- 确认以上为 0 后再执行：
-- commit;
rollback; -- 默认回滚，避免误提交；演练确认后改成 commit

-- -----------------------------------------------------------------------------
-- 第 3 段：回滚（把备份表内容写回）
-- -----------------------------------------------------------------------------
-- begin;
-- update im_message m
--    set content = b.content, sender_face_url = b.sender_face_url
--   from im_message_media_url_backup_20261224 b
--  where m.server_msg_id = b.server_msg_id;
-- update users u
--    set face_url = b.face_url
--   from users_face_url_backup_20261224 b
--  where u.user_id = b.user_id;
-- commit;