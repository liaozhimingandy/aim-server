-- 0032 AIM ID Standard 1.1：把 1.0 格式的单聊会话 ID 重写为 si_<a>$<b>
--
-- 规则见 docs/AIM_ID_STANDARD.md。这里只做数据重写，不改表结构。
--
-- 为什么不用字符串切分：1.0 的单聊会话 ID 混着多种写法
--   si_u_<uuid>_u_<uuid>、si_<user_name>_<user_name>、si_<name>_u_<uuid>
-- 同一段里既有下划线又有人工可读名，无法无歧义还原参与人。
-- 所以一律用 im_conversation 自己的 owner_user_id + user_id 重算：
--   new_id = 'si_' || least(owner,user) || '$' || greatest(owner,user)
-- 双方各一行，重算结果天然一致。
--
-- 安全约束（不猜、不吞）：
--   1) 若某个旧会话解不出唯一参与人对 → 抛异常，整批回滚；
--   2) 若目标 ID 已被占用（同一 owner 下会撞主键）→ 抛异常，整批回滚；
--   3) 新库/空库自动 no-op。
-- 应用前已在 deploy 侧做过全表备份，见 AIM_ID_1.1_MIGRATION_REPORT.md。

do $$
declare
    ambiguous int;
    collisions int;
    tbl text;
    has_col boolean;
    affected bigint;
    total bigint := 0;
begin
    create temp table if not exists _aim_conv_map (
        old_id text primary key,
        new_id text not null
    ) on commit drop;

    select count(*) into ambiguous
    from (
        select conversation_id
        from im_conversation
        where conversation_id like 'si\_%' and position('$' in conversation_id) = 0
        group by conversation_id
        having count(distinct least(owner_user_id, user_id) || '|' || greatest(owner_user_id, user_id)) <> 1
    ) t;
    if ambiguous > 0 then
        raise exception '0032: % single-chat conversation(s) have ambiguous participants, aborting', ambiguous;
    end if;

    insert into _aim_conv_map (old_id, new_id)
    select conversation_id,
           'si_' || min(least(owner_user_id, user_id)) || '$' || min(greatest(owner_user_id, user_id))
    from im_conversation
    where conversation_id like 'si\_%' and position('$' in conversation_id) = 0
    group by conversation_id;

    select count(*) into collisions
    from im_conversation c
    join _aim_conv_map m on m.new_id = c.conversation_id;
    if collisions > 0 then
        raise exception '0032: % row(s) already use the 1.1 conversation id, aborting', collisions;
    end if;

    foreach tbl in array array[
        'im_conversation',
        'im_message',
        'im_message_reaction',
        'im_message_revoke',
        'msg_idempotency',
        'seq_conversation',
        'seq_user',
        'im_conversation_lifecycle_policy',
        'im_message_lifecycle',
        'im_message_lifecycle_receipt',
        'im_media_view_once'
    ]
    loop
        if to_regclass('public.' || tbl) is null then
            continue;
        end if;

        select exists (
            select 1 from information_schema.columns
            where table_schema = 'public' and table_name = tbl and column_name = 'conversation_id'
        ) into has_col;
        if not has_col then
            continue;
        end if;

        execute format(
            'update public.%I t set conversation_id = m.new_id from _aim_conv_map m where t.conversation_id = m.old_id',
            tbl
        );
        get diagnostics affected = row_count;
        total := total + affected;
        raise notice '0032: % rows rewritten in %', affected, tbl;
    end loop;

    raise notice '0032: % single-chat conversation id(s) rewritten, % row(s) touched', (select count(*) from _aim_conv_map), total;
end $$;