-- Reviewed pilot migration: run in hhc_ai after nas_rw.sql, in the same
-- explicit transaction using the authorized migration/admin identity.
-- The role intentionally cannot log in until its separately reviewed
-- credential delivery and readiness verification complete.
DO $$
BEGIN
    IF current_database() <> 'hhc_ai' THEN
        RAISE EXCEPTION 'NAS RW migration requires hhc_ai';
    END IF;
END $$;
CREATE ROLE hhc_nas_rw NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 2;
GRANT CONNECT ON DATABASE hhc_ai TO hhc_nas_rw;
GRANT USAGE ON SCHEMA public TO hhc_nas_rw;
GRANT SELECT ON TABLE public.ai_nas_write TO hhc_nas_rw;
GRANT INSERT (id, actor, state, sealed) ON TABLE public.ai_nas_write TO hhc_nas_rw;
GRANT UPDATE (state, outcome, updated_at) ON TABLE public.ai_nas_write TO hhc_nas_rw;
