-- Run first in hhc_ai in an explicit transaction using the authorized
-- database and ledger-schema administrator. The migration owner applies
-- nas_rw.sql and nas_rw_table_grants.sql in a separate transaction.
-- The role intentionally cannot log in until its separately reviewed
-- credential delivery and readiness verification complete.
DO $$
BEGIN
    IF current_database() <> 'hhc_ai' OR to_regnamespace('ledger') IS NULL THEN
        RAISE EXCEPTION 'NAS RW migration requires hhc_ai and ledger schema';
    END IF;
END $$;
CREATE ROLE hhc_nas_rw NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 2;
GRANT CONNECT ON DATABASE hhc_ai TO hhc_nas_rw;
GRANT USAGE ON SCHEMA ledger TO hhc_nas_rw;
ALTER ROLE hhc_nas_rw IN DATABASE hhc_ai SET search_path TO ledger;
