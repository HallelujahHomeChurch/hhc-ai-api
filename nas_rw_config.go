package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net"
	"net/url"
	"os"
	"time"
)

const nasRWSecretDir = "/run/secrets/nas-rw"
const nasRWPassword = nasRWSecretDir + "/password"

func readNASRWPassword() (string, error) { return readNASPassword(nasRWPassword) }

// The independent writer runtime connects only to the existing AI database.
// No schema creation, credentials or role grants are performed at startup.
func nasRWDatabaseReady(ctx context.Context, db *sql.DB, role, database, schemaName string) bool {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_database()=$2 AND current_schema()=$3 AND current_schemas(false)=ARRAY[$3]::name[]
 AND (SELECT NOT rolsuper AND NOT rolinherit AND NOT rolcreaterole AND NOT rolcreatedb AND NOT rolreplication AND NOT rolbypassrls AND rolconnlimit=2 FROM pg_roles WHERE rolname=current_user)
 AND NOT EXISTS(SELECT FROM pg_auth_members WHERE member=(SELECT oid FROM pg_roles WHERE rolname=current_user))
 AND has_schema_privilege($3,'USAGE') AND NOT has_schema_privilege($3,'CREATE,USAGE WITH GRANT OPTION')
 AND NOT has_schema_privilege('public','CREATE')
 AND has_table_privilege('ai_nas_write','SELECT')
 AND has_column_privilege('ai_nas_write','id','INSERT') AND has_column_privilege('ai_nas_write','actor','INSERT')
 AND has_column_privilege('ai_nas_write','state','INSERT') AND has_column_privilege('ai_nas_write','sealed','INSERT')
 AND has_column_privilege('ai_nas_write','state','UPDATE') AND has_column_privilege('ai_nas_write','outcome','UPDATE')
 AND has_column_privilege('ai_nas_write','updated_at','UPDATE')
 AND NOT has_table_privilege('ai_nas_write','INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES')
 AND NOT has_column_privilege('ai_nas_write','id','UPDATE') AND NOT has_column_privilege('ai_nas_write','actor','UPDATE')
 AND NOT has_column_privilege('ai_nas_write','sealed','UPDATE') AND NOT has_column_privilege('ai_nas_write','created_at','UPDATE')
 AND NOT has_column_privilege('ai_nas_write','outcome','INSERT') AND NOT has_column_privilege('ai_nas_write','created_at','INSERT')
 AND NOT has_column_privilege('ai_nas_write','updated_at','INSERT')
 AND NOT has_table_privilege('ai_budget','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')
 AND NOT has_table_privilege('ai_attempt','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')
 AND NOT has_table_privilege('ai_worker_job','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')
 AND NOT has_table_privilege('ai_mcp_connection','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')
 AND NOT has_table_privilege('ai_mcp_registry','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')`, role, database, schemaName).Scan(&ok)
	return err == nil && ok
}

func (g *accessGate) initNASRW() error {
	flag := os.Getenv("NAS_SERVICE_RW_ENABLED")
	scope, ip := os.Getenv("NAS_SERVICE_RW_SCOPE"), os.Getenv("NAS_SERVICE_RW_RELAY_IP")
	dsn, encodedKey := os.Getenv("HHC_NAS_RW_DATABASE_URL"), os.Getenv("HHC_NAS_RW_DATA_KEY")
	if flag == "" || flag == "false" {
		if scope != "" || ip != "" || dsn != "" || encodedKey != "" {
			return ErrUnavailable
		}
		return nil
	}
	if flag != "true" || g.nativeOIDC == nil || g.nas == nil || g.nas.ro == nil || g.desk == nil {
		return ErrUnavailable
	}
	if _, err := readNASRWPassword(); err != nil {
		return ErrUnavailable
	}
	tr, err := nasRelayTransport(nasRWRelayName, ip, nasRWSecretDir, (&net.Dialer{Timeout: 3 * time.Second}).DialContext)
	if err != nil {
		return ErrUnavailable
	}
	key, err := base64.StdEncoding.Strict().DecodeString(encodedKey)
	defer clear(key)
	u, e := url.Parse(dsn)
	if err != nil || len(key) != 32 || e != nil || u.Scheme != "postgresql" || u.Hostname() == "" || u.User == nil || u.User.Username() != "hhc_nas_rw" || u.Path != "/hhc_ai" || u.RawQuery != "sslmode=verify-full" || u.Fragment != "" {
		return ErrUnavailable
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return ErrUnavailable
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !nasRWDatabaseReady(ctx, db, "hhc_nas_rw", "hhc_ai", "ledger") {
		db.Close()
		return ErrUnavailable
	}
	relay := &nasRWHTTPRelay{tr: tr, scope: scope, password: readNASRWPassword}
	core, err := newNASRWCore(db, key, relay, g.nas.ro.roots, scope)
	if err != nil {
		db.Close()
		return ErrUnavailable
	}
	g.nasRW = core
	return nil
}
