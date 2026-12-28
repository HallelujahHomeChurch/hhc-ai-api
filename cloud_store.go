package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"time"

	"golang.org/x/oauth2"
)

// The sidecar has a dedicated MCP login and a separate envelope
// key. Keep the database independent from chat history and model requests.
type linkStore struct {
	db      *sql.DB
	box     cipher.AEAD
	index   []byte
	writers chan struct{}
}

func newLinks(db *sql.DB, key []byte) (*linkStore, error) {
	if len(key) != 32 {
		return nil, ErrUnavailable
	}
	derive := func(purpose string) []byte {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("hhc-mcp-v1:" + purpose))
		return mac.Sum(nil)
	}
	block, err := aes.NewCipher(derive("grants"))
	if err != nil {
		return nil, ErrUnavailable
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &linkStore{db, box, derive("index"), make(chan struct{}, 2)}, nil
}

func openLinks() (*linkStore, error) {
	dsn := os.Getenv("HHC_MCP_DATABASE_URL")
	key, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("HHC_MCP_DATA_KEY"))
	defer clear(key)
	u, e := url.Parse(dsn)
	if err != nil || len(key) != 32 || e != nil || u.Scheme != "postgresql" || u.Hostname() == "" || u.User.Username() != "hhc_mcp_links" || u.Path != "/hhc_ai" || u.RawQuery != "sslmode=verify-full" || u.Fragment != "" {
		return nil, ErrUnavailable
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, ErrUnavailable
	}
	db.SetMaxOpenConns(3)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var ok bool
	err = db.QueryRowContext(ctx, `SELECT current_user='hhc_mcp_links' AND current_database()='hhc_ai'
 AND has_table_privilege('ai_mcp_connection','SELECT') AND has_table_privilege('ai_mcp_connection','INSERT')
 AND has_table_privilege('ai_mcp_connection','UPDATE') AND NOT has_table_privilege('ai_mcp_connection','DELETE,TRUNCATE')
 AND has_table_privilege('ai_mcp_registry','SELECT') AND has_table_privilege('ai_mcp_registry','UPDATE')
 AND NOT has_table_privilege('ai_mcp_registry','INSERT,DELETE,TRUNCATE')
 AND EXISTS (SELECT FROM ai_mcp_registry WHERE singleton)`).Scan(&ok)
	if err != nil || !ok {
		db.Close()
		return nil, ErrUnavailable
	}
	return newLinks(db, key)
}

func (s *linkStore) owner(user string, b mcpBinding, p cloudProvider) []byte {
	// A secret rotation must not strand a grant for the same OAuth client.
	binding := agentHash(user, b.OAuth.Provider, b.OAuth.ClientID, b.OAuth.Tenant, p.scope)
	mac := hmac.New(sha256.New, s.index)
	mac.Write(binding[:])
	return mac.Sum(nil)
}

func (s *linkStore) status(ctx context.Context, key []byte) (string, bool, error) {
	var gen string
	var linked bool
	err := s.db.QueryRowContext(ctx, "SELECT generation, sealed IS NOT NULL FROM ai_mcp_connection WHERE owner_key=$1", key).Scan(&gen, &linked)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return gen, linked, err
}

// Keep one connection free for live authorization reads. All three
// operations that can wait on a grant row must share the same limit.
func (s *linkStore) acquire(ctx context.Context) bool {
	select {
	case s.writers <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}
func (s *linkStore) release() { <-s.writers }

// Starting authorization or disconnecting advances the generation. Even a
// pending callback from another device can no longer restore an old link.
func (s *linkStore) reset(ctx context.Context, key []byte, connect bool) (string, error) {
	if !s.acquire(ctx) {
		return "", ErrUnavailable
	}
	defer s.release()
	gen := opaque()
	q := `INSERT INTO ai_mcp_connection(owner_key,generation) VALUES ($1,$2)
 ON CONFLICT(owner_key) DO UPDATE SET generation=$2,sealed=NULL`
	if connect {
		q += " WHERE ai_mcp_connection.sealed IS NULL"
	}
	r, err := s.db.ExecContext(ctx, q, key, gen)
	if err != nil {
		return "", ErrUnavailable
	}
	if n, e := r.RowsAffected(); e != nil || n != 1 {
		return "", ErrUnavailable
	}
	return gen, nil
}

func (s *linkStore) seal(key []byte, gen string, t *oauth2.Token) ([]byte, error) {
	if t == nil || t.RefreshToken == "" || t.AccessToken == "" || t.Expiry.IsZero() {
		return nil, ErrUnavailable
	}
	raw, err := json.Marshal(t)
	defer clear(raw)
	if err != nil || len(raw) > 65536-s.box.Overhead() {
		return nil, ErrUnavailable
	}
	return s.box.Seal(nil, nil, raw, append([]byte(gen), key...)), nil
}

func (s *linkStore) link(ctx context.Context, key []byte, gen string, t *oauth2.Token, revision int64) bool {
	sealed, e := s.seal(key, gen, t)
	if e != nil {
		return false
	}
	if !s.acquire(ctx) {
		return false
	}
	defer s.release()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `UPDATE ai_mcp_connection SET sealed=$3 WHERE owner_key=$1 AND generation=$2 AND sealed IS NULL`, key, gen, sealed)
	if err != nil {
		return false
	}
	n, e := r.RowsAffected()
	if e != nil || n != 1 {
		return false
	}
	// Check after waiting for the owner lock. A concurrent policy change
	// must either precede this callback (rollback) or follow its commit.
	var live int64
	return tx.QueryRowContext(ctx, "SELECT revision FROM ai_mcp_registry WHERE singleton FOR SHARE").Scan(&live) == nil && live == revision && tx.Commit() == nil
}

// Take a row lock only for this owner. Persist a replacement refresh token
// before the access token is used. Never retry a failed exchange in this call.
func (s *linkStore) use(ctx context.Context, key []byte, gen string, p cloudProvider, cfg oauth2.Config, base http.RoundTripper, active func() bool) (*oauth2.Token, bool) {
	if cfg.Endpoint != p.oauth || !active() {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 24*time.Second)
	defer cancel()
	if !s.acquire(ctx) {
		return nil, false
	}
	defer s.release()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false
	}
	defer tx.Rollback()
	var sealed []byte
	if tx.QueryRowContext(ctx, `SELECT sealed FROM ai_mcp_connection WHERE owner_key=$1 AND generation=$2 AND sealed IS NOT NULL FOR UPDATE`, key, gen).Scan(&sealed) != nil {
		return nil, false
	}
	raw, err := s.box.Open(nil, nil, sealed, append([]byte(gen), key...))
	if err != nil {
		return nil, false
	}
	defer clear(raw)
	var t oauth2.Token
	if json.Unmarshal(raw, &t) != nil || t.RefreshToken == "" || !active() {
		return nil, false
	}
	if !t.Valid() || time.Until(t.Expiry) < time.Minute {
		tr := cloudHTTP{base, p.oauth.TokenURL, "", active}
		tokenCtx := context.WithValue(ctx, oauth2.HTTPClient, tr.client())
		next, e := cfg.TokenSource(tokenCtx, &oauth2.Token{RefreshToken: t.RefreshToken}).Token()
		var failure *oauth2.RetrieveError
		if e != nil {
			if errors.As(e, &failure) && failure.ErrorCode == "invalid_grant" {
				if _, err = tx.ExecContext(ctx, "UPDATE ai_mcp_connection SET sealed=NULL,generation=$2 WHERE owner_key=$1", key, opaque()); err == nil {
					_ = tx.Commit()
				}
			}
			return nil, false
		}
		// A refresh response can omit an unchanged scope.
		if !next.Valid() || next.Type() != "Bearer" || next.Expiry.IsZero() || (next.Extra("scope") != nil && !p.accepts(next.Extra("scope"))) {
			return nil, false
		}
		if next.RefreshToken == "" {
			next.RefreshToken = t.RefreshToken
		}
		sealed, err = s.seal(key, gen, next)
		if err != nil {
			return nil, false
		}
		if _, err = tx.ExecContext(ctx, "UPDATE ai_mcp_connection SET sealed=$2 WHERE owner_key=$1", key, sealed); err != nil {
			return nil, false
		}
		t = *next
	}
	if tx.Commit() != nil || !active() {
		return nil, false
	}
	// Only the short-lived credential crosses the MCP transport boundary.
	return (&oauth2.Token{AccessToken: t.AccessToken, TokenType: "Bearer", Expiry: t.Expiry}).WithExtra(map[string]any{"scope": p.scope}), true
}
