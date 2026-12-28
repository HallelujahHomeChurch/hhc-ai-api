package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func fixtureStore(t *testing.T) *linkStore {
	t.Helper()
	db := testDB(t).DB
	sql, err := os.ReadFile("mcp_links.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(sql)); err != nil {
		t.Fatal(err)
	}
	store, err := newLinks(db, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return store
}
func TestDurableMCPGrant(t *testing.T) {
	s := fixtureStore(t)
	ctx := t.Context()
	b := mcpBinding{ID: "drive", OAuth: &personalOAuth{Provider: "drive", ClientID: "synthetic"}}
	k := s.owner("alice", b, driveSearch)
	other := s.owner("bob", b, driveSearch)
	alias := b
	alias.ID = "another-tool"
	different := driveSearch
	different.scope = "different"
	if !bytes.Equal(k, s.owner("alice", alias, driveSearch)) || bytes.Equal(k, s.owner("alice", b, different)) {
		t.Fatal("link must be shared only within one provider, client and scope")
	}
	cfg := driveSearch.config(b.OAuth.ClientID, "fixture")
	first, e := s.reset(ctx, k, true)
	if e != nil {
		t.Fatal(e)
	}
	token := &oauth2.Token{AccessToken: "short-lived-fixture", RefreshToken: "refresh-fixture", TokenType: "Bearer", Expiry: time.Now().Add(-time.Minute)}
	if s.link(ctx, k, first, token, 1) {
		t.Fatal("stale registry callback committed")
	}
	if !s.link(ctx, k, first, token, 0) || s.link(ctx, k, first, token, 0) {
		t.Fatal("one callback")
	}
	if s.link(ctx, other, first, token, 0) {
		t.Fatal("unrelated owner")
	}
	var blob []byte
	if s.db.QueryRow("SELECT sealed FROM ai_mcp_connection WHERE owner_key=$1", k).Scan(&blob) != nil || bytes.Contains(blob, []byte("fixture")) {
		t.Fatal("unsealed")
	}
	wrong, _ := newLinks(s.db, bytes.Repeat([]byte{2}, 32))
	if _, ok := wrong.use(ctx, k, first, driveSearch, cfg, nil, func() bool { return true }); ok {
		t.Fatal("wrong key")
	}
	for _, response := range []string{`{"error":"temporarily_unavailable"}`, `{"access_token":"fixture","expires_in":3600,"scope":"different"}`} {
		failure := localIAM(func(*http.Request) (*http.Response, error) {
			status := 200
			if strings.Contains(response, "temporarily_unavailable") {
				status = 503
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
		})
		if _, ok := s.use(ctx, k, first, driveSearch, cfg, failure, func() bool { return true }); ok {
			t.Fatal("unsafe refresh")
		}
		if gen, linked, err := s.status(ctx, k); err != nil || !linked || gen != first {
			t.Fatal("lost original grant")
		}
	}
	// New process, same DB and key. Only one goroutine can exchange the
	// expired grant, and subsequent requests must use the replacement.
	next, _ := newLinks(s.db, bytes.Repeat([]byte{1}, 32))
	var calls atomic.Int32
	transport := localIAM(func(r *http.Request) (*http.Response, error) {
		count := calls.Add(1)
		if r.URL.String() != driveSearch.oauth.TokenURL || r.FormValue("grant_type") != "refresh_token" {
			t.Error("bad destination")
		}
		status := 200
		reply := `{"token_type":"Bearer","access_token":"access-replacement","refresh_token":"rotated-fixture","expires_in":3600}`
		if count == 1 && r.FormValue("refresh_token") != "refresh-fixture" {
			t.Error("refresh input")
		}
		if count > 1 {
			if r.FormValue("refresh_token") != "rotated-fixture" {
				t.Error("did not save rotation")
			}
			reply = `{"error":"invalid_grant"}`
			status = 400
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	use := func(store *linkStore, key []byte, live bool) bool {
		got, ok := store.use(ctx, key, first, driveSearch, cfg, transport, func() bool { return live })
		return ok && got.AccessToken == "access-replacement" && got.RefreshToken == "" && got.Extra("scope") == driveSearch.scope
	}
	if use(next, other, true) || use(next, k, false) || calls.Load() != 0 {
		t.Fatal("cross account or revoked")
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			if !use([]*linkStore{next, s}[i%2], k, true) {
				t.Error("renewal")
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("duplicate renewal")
	}
	if err := s.db.QueryRow("SELECT sealed FROM ai_mcp_connection WHERE owner_key=$1", k).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if _, err := s.box.Open(nil, nil, blob, append([]byte(first), other...)); err == nil {
		t.Fatal("substituted row")
	}
	raw, err := s.box.Open(nil, nil, blob, append([]byte(first), k...))
	if err != nil || !bytes.Contains(raw, []byte("rotated-fixture")) {
		t.Fatal("rotation")
	}
	token.RefreshToken = "rotated-fixture"
	blob, err = s.seal(k, first, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE ai_mcp_connection SET sealed=$1", blob); err != nil {
		t.Fatal(err)
	}
	if use(s, k, true) || use(next, k, true) || calls.Load() != 2 {
		t.Fatal("invalid_grant must stop")
	}
	if _, linked, err := s.status(ctx, k); err != nil || linked {
		t.Fatal("revoked")
	}
	pending, err := s.reset(ctx, k, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.reset(ctx, k, false); err != nil || s.link(ctx, k, pending, token, 0) {
		t.Fatal("late callback after disconnect")
	}
}

func TestMCPDisableWhileCallbackBlocked(t *testing.T) {
	s := fixtureStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	key := bytes.Repeat([]byte{4}, 32)
	gen, err := s.reset(ctx, key, true)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, "SELECT FROM ai_mcp_connection WHERE owner_key=$1 FOR UPDATE", key); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		done <- s.link(ctx, key, gen, &oauth2.Token{AccessToken: "fixture", RefreshToken: "fixture", Expiry: time.Now().Add(time.Hour)}, 0)
	}()
	for s.db.Stats().InUse < 2 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE ai_mcp_registry SET revision=revision+1"); err != nil {
		t.Fatal(err)
	}
	if lock.Commit() != nil || <-done {
		t.Fatal("stale consent")
	}
	if _, linked, err := s.status(ctx, key); err != nil || linked {
		t.Fatal("grant stored after disable")
	}
}
