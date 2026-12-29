package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

//go:embed nas_rw.sql
var nasRWSchema string

const rwFixturePath = "/approved/pilot/fixture.txt"

// A synthetic independently locked relay. This fixture checks the contract;
// it does not exercise SMB, NAS ACLs, or Linux socket routing.
type rwFixture struct {
	mu          sync.Mutex
	file        nasRWSnapshot
	changes     int
	calls       int
	partial     bool
	badReadback bool
	beforeApply func(nasRWRequest) error
}

func newRWFixture() *rwFixture {
	return &rwFixture{file: nasRWSnapshot{Version: nasRWVersion{ParentID: "parent-1"}}}
}

func (f *rwFixture) set(content []byte) {
	f.changes++
	f.file = nasRWSnapshot{nasRWVersion{ParentID: "parent-1", FileID: "file-1", Change: fmt.Sprint(f.changes), Exists: true, Size: len(content), Digest: sha256.Sum256(content)}, bytes.Clone(content)}
}

func (f *rwFixture) inspect(_ context.Context, target string) (nasRWSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if target != rwFixturePath {
		return nasRWSnapshot{}, ErrUnavailable
	}
	return nasRWSnapshot{f.file.Version, bytes.Clone(f.file.Content)}, nil
}

func (f *rwFixture) apply(_ context.Context, req nasRWRequest) (nasRWResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if req.Path != rwFixturePath || f.beforeApply != nil && f.beforeApply(req) != nil {
		return nasRWResult{}, ErrUnavailable
	}
	if f.file.Version != req.Expected {
		return nasRWResult{State: "conflict"}, nil
	}
	if f.partial {
		f.set([]byte{0xe6}) // truncated multibyte UTF-8
		return nasRWResult{}, ErrUnavailable
	}
	f.set(req.Content)
	version := f.file.Version
	if f.badReadback {
		version.Digest = sha256.Sum256([]byte("wrong readback"))
	}
	return nasRWResult{"verified", version}, nil
}

func rwActor() nasRWActor {
	return nasRWActor{nativeFixtureAlice, nativeFixtureSID, 2, func(ctx context.Context) bool { return ctx.Err() == nil }}
}

func rwDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testDB(t).DB
	if _, err := db.Exec(strings.ReplaceAll(nasRWSchema, "ledger.ai_nas_write", "ai_nas_write")); err != nil {
		t.Fatal("NAS RW table", err)
	}
	return db
}

func rwCore(t *testing.T, fixture *rwFixture, db *sql.DB) *nasRWCore {
	t.Helper()
	core, err := newNASRWCore(db, bytes.Repeat([]byte{1}, 32), fixture, []string{"/approved"}, "/approved/pilot")
	if err != nil {
		t.Fatal("core", err)
	}
	return core
}

func rwPreview(t *testing.T, core *nasRWCore, actor nasRWActor, content string) nasRWPlan {
	t.Helper()
	p, err := core.preview(t.Context(), actor, rwFixturePath, []byte(content))
	if err != nil {
		t.Fatal("preview", err)
	}
	return p
}

func rwConfirm(t *testing.T, core *nasRWCore, actor nasRWActor, plan nasRWPlan, want string) nasRWReceipt {
	t.Helper()
	r, err := core.confirm(t.Context(), actor, plan)
	if err != nil || r.State != want || r.ID != plan.id {
		t.Fatalf("confirm: got %+v %v, want %s", r, err, want)
	}
	return r
}

func TestNASRWActorAndPath(t *testing.T) {
	fixture := newRWFixture()
	db := &sql.DB{} // no database access on path validation
	core := rwCore(t, fixture, db)
	for _, target := range []string{"/approved/pilot/fixture.txt", "/approved/pilot/nested/fixture.MD"} {
		if !core.target(target) {
			t.Fatal("valid target rejected", target)
		}
	}
	for _, target := range []string{"/approved/fixture.txt", "/approved/pilot-2/fixture.txt", "/approved/pilot/../fixture.txt", "/approved/pilot/#hidden/fixture.txt", "/approved/pilot/備份/fixture.md", "/approved/pilot/fixture.exe", "/approved/pilot/name:stream.md", "/approved/pilot/dir./fixture.md", "/approved/pilot/dir\\fixture.md"} {
		if core.target(target) {
			t.Fatal("unsafe target accepted", target)
		}
	}
	for _, scope := range []string{"/approved", "/other/pilot", "/approved/backup"} {
		if _, err := newNASRWCore(db, bytes.Repeat([]byte{1}, 32), fixture, []string{"/approved"}, scope); err == nil {
			t.Fatal("unsafe scope accepted", scope)
		}
	}
	// Use the existing signed OWUI + synthetic live HHC Account fixture.
	f := setupNativeOIDCMCP(t, &accessGate{})
	p := f.principal(t, f.alice, nativeFixtureAlice, true)
	actor, ok := p.nasRWActor()
	if !ok || !actor.allowed(t.Context()) {
		t.Fatal("admin denied")
	}
	user := f.principal(t, f.bob, nativeFixtureBob, true)
	if _, ok := user.nasRWActor(); ok {
		t.Fatal("ordinary user admitted")
	}
	child := p
	child.child = "subagent"
	if _, ok := child.nasRWActor(); ok {
		t.Fatal("child admitted")
	}
	if _, ok := (nativeMCPPrincipal{session: p.session}).nasRWActor(); ok {
		t.Fatal("legacy principal admitted")
	}
	f.changedRole.Store(true)
	if actor.allowed(t.Context()) {
		t.Fatal("stale role")
	}
	f.changedRole.Store(false)
	f.revoked.Store(true)
	if actor.allowed(t.Context()) {
		t.Fatal("revoked Account session")
	}
}

func TestNASRWDurableBeforeImageAndRestore(t *testing.T) {
	db := rwDB(t)
	fixture := newRWFixture()
	before := []byte("synthetic original before-image 中文\n")
	fixture.set(before)
	core := rwCore(t, fixture, db)
	actor := rwActor()
	plan := rwPreview(t, core, actor, "synthetic replacement")
	// A distinct SQL connection observes committed backup before the relay
	// sees bytes. It also exercises authenticated decryption of the original.
	fixture.beforeApply = func(req nasRWRequest) error {
		var sealed []byte
		var state string
		if err := db.QueryRow("SELECT state,sealed FROM ai_nas_write WHERE id=$1", req.ID).Scan(&state, &sealed); err != nil || state != "unknown" || bytes.Contains(sealed, before) || bytes.Contains(sealed, []byte(rwFixturePath)) {
			t.Error("durable encrypted backup not visible before remote call")
			return ErrUnavailable
		}
		if rec, state, _, err := core.load(t.Context(), req.ID); err != nil || state != "unknown" || !bytes.Equal(rec.Before.Content, fixture.file.Content) {
			t.Error("before-image is not exact")
			return ErrUnavailable
		}
		return nil
	}
	rwConfirm(t, core, actor, plan, "verified")
	if fixture.calls != 1 || string(fixture.file.Content) != "synthetic replacement" {
		t.Fatal("write outcome")
	}
	if _, err := core.confirm(t.Context(), actor, plan); err == nil || fixture.calls != 1 {
		t.Fatal("replay called relay")
	}
	// A fresh process can recover the same original after a new preview.
	reopened := rwCore(t, fixture, db)
	wrong, _ := newNASRWCore(db, bytes.Repeat([]byte{2}, 32), fixture, []string{"/approved"}, "/approved/pilot")
	if _, err := wrong.restorePreview(t.Context(), actor, plan.id); err == nil {
		t.Fatal("wrong key loaded backup")
	}
	restore, err := reopened.restorePreview(t.Context(), actor, plan.id)
	if err != nil || restore.record.RestoreOf != plan.id || !bytes.Equal(restore.content, before) {
		t.Fatal("restore preview", err)
	}
	rwConfirm(t, reopened, actor, restore, "verified")
	if !bytes.Equal(fixture.file.Content, before) {
		t.Fatal("restore altered original bytes")
	}
	if _, err := reopened.restorePreview(t.Context(), actor, plan.id); err == nil {
		t.Fatal("old verified version accepted")
	}
}

func TestNASRWConflictReplayAndRevocation(t *testing.T) {
	db := rwDB(t)
	fixture := newRWFixture()
	fixture.set([]byte("original"))
	core := rwCore(t, fixture, db)
	actor := rwActor()
	plan := rwPreview(t, core, actor, "replacement")
	other := actor
	other.subject = nativeFixtureBob
	if _, err := core.confirm(t.Context(), other, plan); err == nil {
		t.Fatal("cross-actor confirmation")
	}
	other = actor
	other.authVersion++
	if _, err := core.confirm(t.Context(), other, plan); err == nil {
		t.Fatal("cross-epoch confirmation")
	}
	other = actor
	other.session = nativeFixtureBob
	if _, err := core.confirm(t.Context(), other, plan); err == nil {
		t.Fatal("cross-session confirmation")
	}
	expired := plan
	expired.expires = time.Now().Add(-time.Second)
	if _, err := core.confirm(t.Context(), actor, expired); err == nil {
		t.Fatal("expired preview")
	}
	altered := plan
	altered.content = []byte("tampered")
	if _, err := core.confirm(t.Context(), actor, altered); err == nil {
		t.Fatal("altered content accepted")
	}
	if fixture.calls != 0 {
		t.Fatal("invalid confirmation touched relay")
	}
	// Authorization disappears only after the durable operation is committed.
	revoked := actor
	checks := 0
	revoked.active = func(context.Context) bool { checks++; return checks == 1 }
	rwConfirm(t, core, revoked, plan, "stopped")
	if fixture.calls != 0 {
		t.Fatal("revoked confirmation touched relay")
	}
	plan = rwPreview(t, core, actor, "replacement")
	fixture.set([]byte("other writer"))
	rwConfirm(t, core, actor, plan, "conflict")
	if string(fixture.file.Content) != "other writer" || fixture.calls != 1 {
		t.Fatal("stale write overwrote another actor")
	}
	// Two replicas confirm different plans against the same version. The
	// relay must serialize compare+write; duplicate ID is blocked in PostgreSQL.
	first := rwPreview(t, core, actor, "first writer")
	second := rwPreview(t, core, actor, "second writer")
	otherCore := rwCore(t, fixture, db)
	var wg sync.WaitGroup
	results := make(chan string, 3)
	for _, job := range []struct {
		core *nasRWCore
		plan nasRWPlan
	}{{core, first}, {otherCore, second}, {otherCore, first}} {
		wg.Go(func() {
			r, err := job.core.confirm(t.Context(), actor, job.plan)
			if err != nil {
				results <- "replay"
				return
			}
			results <- r.State
		})
	}
	wg.Wait()
	close(results)
	counts := map[string]int{}
	for result := range results {
		counts[result]++
	}
	if counts["verified"] != 1 || counts["conflict"] != 1 || counts["replay"] != 1 || fixture.calls != 3 {
		t.Fatal("concurrent state", counts, fixture.calls)
	}
}

func TestNASRWInterruptedWriteAndRecovery(t *testing.T) {
	db := rwDB(t)
	fixture := newRWFixture()
	fixture.set([]byte("original UTF-8 中文"))
	core := rwCore(t, fixture, db)
	actor := rwActor()
	plan := rwPreview(t, core, actor, "new value")
	fixture.partial = true
	rwConfirm(t, core, actor, plan, "unknown")
	if _, err := core.confirm(t.Context(), actor, plan); err == nil || fixture.calls != 1 {
		t.Fatal("ambiguous write retried")
	}
	if record, state, _, err := core.load(t.Context(), plan.id); err != nil || state != "unknown" || string(record.Before.Content) != "original UTF-8 中文" {
		t.Fatal("ambiguous backup unavailable")
	}
	fixture.partial = false
	restore, err := core.restorePreview(t.Context(), actor, plan.id)
	if err != nil || nasRWText(restore.record.Before.Content) {
		t.Fatal("partial bytes were not presented for explicit review", err)
	}
	// A human changes the file after the recovery preview. Restoration must
	// refuse rather than silently overwrite that newer version.
	fixture.set([]byte("human change"))
	rwConfirm(t, core, actor, restore, "conflict")
	if string(fixture.file.Content) != "human change" {
		t.Fatal("restore overwrote newer version")
	}
	restore, err = core.restorePreview(t.Context(), actor, plan.id)
	if err != nil {
		t.Fatal("fresh recovery preview", err)
	}
	rwConfirm(t, core, actor, restore, "verified")
	if string(fixture.file.Content) != "original UTF-8 中文" {
		t.Fatal("wrong recovery")
	}
	// A contradictory relay readback is also unknown.
	fixture.badReadback = true
	plan = rwPreview(t, core, actor, "uncertain readback")
	rwConfirm(t, core, actor, plan, "unknown")
}

func TestNASRWCreateAndMinimumDatabasePermissions(t *testing.T) {
	db := rwDB(t)
	db.SetMaxOpenConns(1)
	var schemaName string
	if err := db.QueryRow("SELECT current_schema()").Scan(&schemaName); err != nil {
		t.Fatal(err)
	}
	role := "nasrw_" + schemaName
	grant := "CREATE ROLE " + role + " NOLOGIN; GRANT USAGE ON SCHEMA " + schemaName + " TO " + role + "; GRANT SELECT, INSERT(id,actor,state,sealed), UPDATE(state,outcome,updated_at) ON ai_nas_write TO " + role + "; SET ROLE " + role
	if _, err := db.Exec(grant); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec("RESET ROLE; DROP OWNED BY " + role + "; DROP ROLE " + role); err != nil {
			t.Error(err)
		}
	}()
	fixture := newRWFixture()
	core := rwCore(t, fixture, db)
	actor := rwActor()
	create := rwPreview(t, core, actor, "new content")
	stale := rwPreview(t, core, actor, "unexpected overwrite")
	rwConfirm(t, core, actor, create, "verified")
	rwConfirm(t, core, actor, stale, "conflict")
	if string(fixture.file.Content) != "new content" {
		t.Fatal("create overwrote existing file")
	}
	if _, err := core.restorePreview(t.Context(), actor, create.id); err == nil {
		t.Fatal("absent backup enabled removal")
	}
	for _, q := range []string{"DELETE FROM ai_nas_write", "UPDATE ai_nas_write SET sealed=sealed", "UPDATE ai_nas_write SET actor=actor", "TRUNCATE ai_nas_write", "SELECT * FROM ai_attempt", "SELECT * FROM ai_worker_job", "CREATE TABLE unexpected (a int)"} {
		if _, err := db.Exec(q); err == nil {
			t.Fatal("excess privileges", q)
		}
	}
}

func TestNASRWDatabaseFailureDoesNotResend(t *testing.T) {
	db := rwDB(t)
	fixture := newRWFixture()
	fixture.set([]byte("original"))
	core := rwCore(t, fixture, db)
	actor := rwActor()
	plan := rwPreview(t, core, actor, "replacement")
	if _, err := db.Exec("ALTER TABLE ai_nas_write ADD CONSTRAINT block_record CHECK (false)"); err != nil {
		t.Fatal(err)
	}
	rwConfirm(t, core, actor, plan, "unknown")
	if fixture.calls != 0 || string(fixture.file.Content) != "original" {
		t.Fatal("relay called without committed backup")
	}
	if _, err := db.Exec("ALTER TABLE ai_nas_write DROP CONSTRAINT block_record; ALTER TABLE ai_nas_write ADD CONSTRAINT block_settlement CHECK (state='unknown')"); err != nil {
		t.Fatal(err)
	}
	plan = rwPreview(t, core, actor, "replacement")
	rwConfirm(t, core, actor, plan, "unknown") // Effect observed, settlement rejected.
	if fixture.calls != 1 || string(fixture.file.Content) != "replacement" {
		t.Fatal("fixture write did not happen")
	}
	if r, state, _, err := core.load(t.Context(), plan.id); err != nil || state != "unknown" || string(r.Before.Content) != "original" {
		t.Fatal("settlement failure lost backup")
	}
	if _, err := core.confirm(t.Context(), actor, plan); err == nil || fixture.calls != 1 {
		t.Fatal("unsettled write resent")
	}
}
