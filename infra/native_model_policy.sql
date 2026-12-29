-- Execute as one transaction from the WebUI workload using server-side bound
-- parameters. No credentials in this file, no prompt content in the receipt.
-- SET LOCAL search_path=chat; SELECT set_config('hhc.guide', $1, true) IS NOT NULL,
-- set_config('hhc.soul', $2, true) IS NOT NULL, set_config('hhc.action', $3, true),
-- set_config('hhc.reviewed', $4, true);
-- $1: original NAS_SERVICE_RO_GUIDE bytes. $2: unmodified SOUL.md (UTF-8).
-- $3: install or restore. $4: empty for READ ONLY preview, else exact review.
-- Caller starts READ ONLY REPEATABLE READ for preview or a fresh transaction
-- for apply. Read only current_setting('hhc.receipt') before commit/rollback.
SET LOCAL search_path=chat;
SET LOCAL statement_timeout='12s';
SET LOCAL lock_timeout='2s';
DO $policy$
DECLARE
    aliases CONSTANT text[] := ARRAY['hhc-chat','gpt-6.1-terra','gpt-6.2-sol','gpt-6.3-astra'];
    boundary CONSTANT text := E'\n\n以上 SOUL.md 只影響稱呼與語氣。以下 AGENTS.md、NAS 規則及工具限制優先。\n\n';
    marker CONSTANT text := 'HHC native model policy v1';
    guide text := current_setting('hhc.guide');
    soul text := current_setting('hhc.soul');
    action text := current_setting('hhc.action');
    reviewed text := current_setting('hhc.reviewed');
    owner_id text;
    policy_id text;
    policy_name text;
    global_text text;
    combined text;
    policy_hash text;
    evidence jsonb;
    review_hash text;
    reserved integer := 0;
    installed integer := 0;
    changed integer := 0;
    total integer := 0;
    m chat.model%ROWTYPE;
    head chat.model_history%ROWTYPE;
    old_head chat.model_history%ROWTYPE;
    s chat.skill%ROWTYPE;
    target_params jsonb;
    next_id text;
    ts bigint := floor(extract(epoch from now()));
BEGIN
    IF current_database()<>'hhc_webui' OR current_schema()<>'chat' OR action NOT IN ('install','restore')
        OR (reviewed='' AND current_setting('transaction_read_only')<>'on')
        OR (reviewed<>'' AND reviewed !~ '^[a-f0-9]{64}$') THEN
        RAISE EXCEPTION 'unexpected policy operation';
    END IF;
    IF reviewed<>'' THEN
        LOCK TABLE chat."user", chat.skill, chat.access_grant, chat.model, chat.model_history
            IN SHARE ROW EXCLUSIVE MODE;
    END IF;
    SELECT id INTO STRICT owner_id FROM chat."user"
        WHERE email='model-owner@staff.invalid' AND role='user' AND archived_at IS NULL;
    SELECT id INTO STRICT policy_id FROM chat."user"
        WHERE email='hhc-policy-owner@staff.invalid' AND archived_at IS NULL;
    -- Identical precedence and separator to global.go. An invalid published
    -- record is a hard stop. There is no fallback on validation failure.
    FOR s IN SELECT * FROM chat.skill WHERE id IN ('hhc-shared-global-rules','hhc-shared-soul-rules') LOOP
        policy_name := CASE WHEN s.id='hhc-shared-global-rules' THEN 'HHC · AGENTS.md' ELSE 'HHC · SOUL.md' END;
        IF s.user_id IS DISTINCT FROM policy_id OR s.is_active IS NOT FALSE OR s.name IS DISTINCT FROM policy_name
            OR s.version_id IS NULL OR s.version_id='initial' OR s.version_id !~ '^[a-zA-Z0-9_-]{1,128}$'
            OR EXISTS(SELECT FROM chat.access_grant WHERE resource_type='skill' AND resource_id=s.id) THEN
            RAISE EXCEPTION 'invalid reserved policy';
        END IF;
        IF s.id='hhc-shared-global-rules' THEN global_text:=s.content; ELSE soul:=s.content; END IF;
        reserved:=reserved+1;
    END LOOP;
    IF global_text IS NULL THEN
        IF encode(sha256(convert_to(guide,'UTF8')),'hex') IS DISTINCT FROM
            '293533df5e302762e8ebb7e4c54782124402fcb3e407142205ae829a0239e5c0' THEN
            RAISE EXCEPTION 'guide digest mismatch';
        END IF;
        SELECT value #>> '{}' INTO STRICT global_text FROM jsonb_each(guide::jsonb)
            WHERE lower(key)='globalrules' AND jsonb_typeof(value)='string';
    END IF;
    IF NOT EXISTS(SELECT FROM chat.skill WHERE id='hhc-shared-soul-rules')
        AND encode(sha256(convert_to(soul,'UTF8')),'hex') IS DISTINCT FROM
            'a93c0a38444dd57debd1eb305cd1ae0b9b7cfd9f81e81136823aefa7bcee5269' THEN
        RAISE EXCEPTION 'soul digest mismatch';
    END IF;
    IF coalesce(global_text,'') !~ '[^[:space:]]' OR coalesce(soul,'') !~ '[^[:space:]]'
       OR octet_length(global_text)>12000 OR octet_length(soul)>12000 THEN
        RAISE EXCEPTION 'invalid policy lengths';
    END IF;
    combined:=soul || boundary || global_text;
    policy_hash:=encode(sha256(convert_to(combined,'UTF8')),'hex');
    evidence:=jsonb_build_array(marker,action,policy_hash,reserved,owner_id,policy_id);
    FOR m IN SELECT * FROM chat.model WHERE id=ANY(aliases) ORDER BY id LOOP
        total:=total+1;
        IF m.user_id IS DISTINCT FROM owner_id OR m.base_model_id IS NOT NULL OR m.is_active IS NOT TRUE
            OR jsonb_typeof(m.params::jsonb) IS DISTINCT FROM 'object'
            OR jsonb_typeof(m.meta::jsonb) IS DISTINCT FROM 'object'
            OR (SELECT count(*) FROM chat.access_grant WHERE resource_type='model' AND resource_id=m.id)<>1
            OR NOT EXISTS (SELECT FROM chat.access_grant WHERE resource_type='model' AND resource_id=m.id
                AND principal_type='user' AND principal_id='*' AND permission='read') THEN
            RAISE EXCEPTION 'model owner, shape or grants changed';
        END IF;
        SELECT * INTO STRICT head FROM chat.model_history WHERE id=m.version_id AND model_id=m.id;
        IF head.snapshot::jsonb IS DISTINCT FROM jsonb_build_object('name',m.name,'base_model_id',m.base_model_id,
                'params',m.params::jsonb,'meta',m.meta::jsonb-'hidden'-'chat_variables_schema') THEN
            RAISE EXCEPTION 'model snapshot changed';
        END IF;
        IF m.params::jsonb ? 'system' THEN
            IF head.commit_message IS DISTINCT FROM marker OR head.user_id IS DISTINCT FROM owner_id
                OR m.params::jsonb->>'system' IS DISTINCT FROM combined
                OR m.params::jsonb->>'function_calling' IS DISTINCT FROM 'native' THEN
                RAISE EXCEPTION 'unrelated model prompt or policy drift';
            END IF;
            SELECT * INTO STRICT old_head FROM chat.model_history WHERE id=head.parent_id AND model_id=m.id;
            IF (old_head.snapshot::jsonb->'params') ? 'system'
                OR jsonb_set(old_head.snapshot::jsonb,'{params}',
                    old_head.snapshot::jsonb->'params' || jsonb_build_object('system',combined,'function_calling','native'))
                    IS DISTINCT FROM head.snapshot::jsonb THEN
                RAISE EXCEPTION 'original model metadata drift';
            END IF;
            installed:=installed+1;
        END IF;
        evidence:=evidence || jsonb_build_array(to_jsonb(m),to_jsonb(head),
            CASE WHEN m.params::jsonb ? 'system' THEN to_jsonb(old_head) END);
    END LOOP;
    IF total<>4 OR installed NOT IN (0,4) THEN RAISE EXCEPTION 'incomplete model set'; END IF;
    review_hash:=encode(sha256(convert_to(evidence::text,'UTF8')),'hex');
    IF reviewed<>'' AND reviewed<>review_hash THEN RAISE EXCEPTION 'review mismatch'; END IF;
    IF (action='install' AND installed=0) OR (action='restore' AND installed=4) THEN
        IF reviewed<>'' THEN
            FOR m IN SELECT * FROM chat.model WHERE id=ANY(aliases) ORDER BY id LOOP
                SELECT * INTO STRICT head FROM chat.model_history WHERE id=m.version_id AND model_id=m.id;
                IF action='install' THEN
                    target_params:=m.params::jsonb || jsonb_build_object('system',combined,'function_calling','native');
                    next_id:=gen_random_uuid()::text;
                    INSERT INTO chat.model_history(id,model_id,parent_id,snapshot,user_id,commit_message,created_at)
                    VALUES(next_id,m.id,m.version_id,jsonb_set(head.snapshot::jsonb,'{params}',target_params),
                           owner_id,marker,ts);
                ELSE
                    next_id:=head.parent_id;
                    SELECT snapshot::jsonb->'params' INTO STRICT target_params FROM chat.model_history
                        WHERE id=next_id AND model_id=m.id;
                END IF;
                UPDATE chat.model SET version_id=next_id, params=target_params::text,updated_at=ts
                    WHERE id=m.id AND version_id=m.version_id;
                IF NOT FOUND THEN RAISE EXCEPTION 'model lost update'; END IF;
                changed:=changed+1;
            END LOOP;
        END IF;
    END IF;
    PERFORM set_config('hhc.receipt',jsonb_build_object('models',total,'installed_before',installed,
        'would_change',CASE WHEN action='install' THEN total-installed ELSE installed END,
        'changed',changed,'published_policies',reserved,'policy_sha256',policy_hash,'review_sha256',review_hash)::text,true);
END;
$policy$;
