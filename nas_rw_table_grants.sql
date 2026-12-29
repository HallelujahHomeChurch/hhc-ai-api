-- Apply with nas_rw.sql in one transaction by the ledger table owner.
GRANT SELECT ON TABLE ledger.ai_nas_write TO hhc_nas_rw;
GRANT INSERT (id, actor, state, sealed) ON TABLE ledger.ai_nas_write TO hhc_nas_rw;
GRANT UPDATE (state, outcome, updated_at) ON TABLE ledger.ai_nas_write TO hhc_nas_rw;
