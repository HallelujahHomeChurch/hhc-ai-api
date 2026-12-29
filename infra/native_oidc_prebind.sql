-- Review and set the expected human count and initial unlinked count from
-- the approved preflight. Defaults deny writes. Caller must check DB target.
BEGIN;
SET LOCAL search_path=chat;
SET LOCAL statement_timeout='10s';
SET LOCAL lock_timeout='2s';
LOCK TABLE chat."user", chat.auth IN SHARE ROW EXCLUSIVE MODE;
DO $prebind$
DECLARE
    expected_humans CONSTANT integer := -1;
    expected_missing CONSTANT integer := -1;
    id_pattern CONSTANT text := '^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}@staff[.]invalid$';
    total integer;
    humans integer;
    missing integer;
    changed integer;
    verified integer;
BEGIN
    IF current_database()<>'hhc_webui' OR current_schema()<>'chat' OR expected_humans<1 OR expected_missing NOT BETWEEN 0 AND expected_humans THEN
        RAISE EXCEPTION 'prebind target or counts not approved';
    END IF;
    SELECT count(*),count(*) FILTER (WHERE email~id_pattern),
           count(*) FILTER (WHERE email~id_pattern AND NOT coalesce(oauth::jsonb ? 'oidc',false))
      INTO total,humans,missing FROM chat."user";
    IF total<2 OR humans<>expected_humans OR missing NOT IN (0,expected_missing) OR EXISTS (
      SELECT FROM chat."user" u LEFT JOIN chat.auth a ON a.id=u.id
      WHERE u.email IS NULL OR
        (u.email !~ id_pattern AND u.email NOT IN ('install@staff.invalid','hhc-skill-library@staff.invalid',
         'hhc-policy-owner@staff.invalid','model-owner@staff.invalid')) OR
        jsonb_typeof(u.oauth::jsonb) NOT IN ('null','object') OR
        (u.email~id_pattern AND (u.archived_at IS NOT NULL OR u.role IS DISTINCT FROM 'user'
         OR a.email IS DISTINCT FROM u.email OR u.email='00000000-0000-0000-0000-000000000000@staff.invalid')) OR
        (u.oauth::jsonb ? 'oidc' AND (u.email !~ id_pattern OR
          u.oauth::jsonb->'oidc'->'sub' IS DISTINCT FROM to_jsonb(split_part(u.email,'@',1))))
    ) OR EXISTS (SELECT FROM chat."user" WHERE email~id_pattern GROUP BY lower(email) HAVING count(*)>1)
      OR EXISTS (SELECT FROM chat."user" WHERE oauth::jsonb ? 'oidc' GROUP BY oauth::jsonb->'oidc'->>'sub' HAVING count(*)>1)
    THEN RAISE EXCEPTION 'prebind metadata differs from reviewed owner scope'; END IF;
    UPDATE chat."user" AS u
       SET oauth=(coalesce(nullif(u.oauth::jsonb,'null'::jsonb),'{}'::jsonb)
         || jsonb_build_object('oidc',jsonb_build_object('sub',split_part(u.email,'@',1))))::json
     WHERE u.email~id_pattern AND NOT coalesce(u.oauth::jsonb ? 'oidc',false);
    GET DIAGNOSTICS changed = ROW_COUNT;
    SELECT count(*) INTO verified FROM chat."user" u
     WHERE u.email~id_pattern AND u.oauth::jsonb->'oidc'->'sub'=to_jsonb(split_part(u.email,'@',1))
       AND u.role='user' AND u.archived_at IS NULL;
    IF changed<>missing OR verified<>expected_humans THEN RAISE EXCEPTION 'prebind verification failed'; END IF;
    RAISE NOTICE 'before %, updated %, after %',humans-missing,changed,verified;
END;
$prebind$;
COMMIT;
