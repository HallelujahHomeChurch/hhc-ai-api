package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const nasRWMaxBytes = 64 << 10

// The relay returns the identity of the checked parent even for an absent
// file. FileID and Change must be collected under the same handle as the
// content hash (not synthesized from a path or reported by the model).
type nasRWVersion struct {
	ParentID, FileID, Change string
	Exists                   bool
	Size                     int
	Digest                   [32]byte
}

func (v nasRWVersion) valid() bool {
	if !nasToken.MatchString(v.ParentID) || len(v.ParentID) > 128 {
		return false
	}
	if !v.Exists {
		return v == (nasRWVersion{ParentID: v.ParentID})
	}
	return v.Size >= 0 && v.Size <= nasRWMaxBytes && nasToken.MatchString(v.FileID) && len(v.FileID) <= 128 &&
		nasToken.MatchString(v.Change) && len(v.Change) <= 128 && v.Digest != [32]byte{}
}

type nasRWSnapshot struct {
	Version nasRWVersion
	Content []byte
}

func (s nasRWSnapshot) valid() bool {
	return s.Version.valid() && len(s.Content) == s.Version.Size && (!s.Version.Exists || sha256.Sum256(s.Content) == s.Version.Digest)
}

// Only the reviewed, isolated relay implements this interface. Both operations
// require exact canonical paths, direct filesystem objects and bounded reads.
// apply must exclusively open the existing file, compare the full expectation
// (including parent and file identity), write in place, flush and read back on
// that handle. For an absent file use CREATE_NEW after verifying the parent.
// No delete, rename, replace or automatic retry operation exists. "conflict"
// means the relay has definitely not modified the file; every ambiguous result
// is unknown. A verified result must describe the locked, flushed readback.
type nasRWRelay interface {
	inspect(context.Context, string) (nasRWSnapshot, error)
	apply(context.Context, nasRWRequest) (nasRWResult, error)
}

type nasRWRequest struct {
	ID, Path string
	Expected nasRWVersion
	Content  []byte
}

type nasRWResult struct {
	State   string
	Version nasRWVersion
}

type nasRWActor struct {
	subject, session string
	authVersion      int64
	active           func(context.Context) bool
}

func (p nativeMCPPrincipal) nasRWActor() (nasRWActor, bool) {
	if p.direct == nil || p.session.role != "admin" || p.childReadOnly() {
		return nasRWActor{}, false
	}
	return nasRWActor{p.direct.subject, p.direct.sid, p.direct.authVersion, p.active}, true
}

func (a nasRWActor) allowed(ctx context.Context) bool {
	return nativeCanonicalSubject(a.subject) && nativeCanonicalSubject(a.session) && a.authVersion >= 0 &&
		ctx.Err() == nil && a.active != nil && a.active(ctx) && ctx.Err() == nil
}

func (a nasRWActor) binding() [32]byte {
	return agentHash("nas-rw-v1", a.subject, a.session, a.authVersion)
}

// Database and relay are explicit dependencies. The native MCP collector
// registers this core only in the separately configured RW mode.
type nasRWCore struct {
	db    *sql.DB
	box   cipher.AEAD
	relay nasRWRelay
	scope string
}

func newNASRWCore(db *sql.DB, key []byte, relay nasRWRelay, roots []string, scope string) (*nasRWCore, error) {
	if db == nil || relay == nil || len(key) != 32 || !nasRWPath(scope) {
		return nil, ErrUnavailable
	}
	root, child, ok := strings.Cut(scope[1:], "/")
	if !ok || child == "" || !slices.Contains(roots, "/"+root) {
		return nil, ErrUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrUnavailable
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &nasRWCore{db: db, box: box, relay: relay, scope: scope}, nil
}

func nasRWPath(p string) bool {
	return nasROPath(p) && !strings.ContainsAny(p, `:"<>|`)
}

func (c *nasRWCore) target(p string) bool {
	return nasRWTarget(c.scope, p)
}

func nasRWTarget(scope, p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return nasRWPath(p) && strings.HasPrefix(p, scope+"/") && (ext == ".txt" || ext == ".md")
}

func nasRWText(b []byte) bool {
	return len(b) <= nasRWMaxBytes && utf8.Valid(b) && !bytes.Contains(b, []byte{0})
}

// The native MCP confirmation layer must keep this plan server-side and show
// the exact before/after difference. It then calls confirm only after the
// authenticated human accepts the one-use form. The model cannot supply a plan.
type nasRWPlan struct {
	id, actor string
	binding   [32]byte
	expires   time.Time
	record    nasRWRecord
	content   []byte
}

type nasRWRecord struct {
	Path, RestoreOf string
	Before          nasRWSnapshot
	AfterDigest     [32]byte
	AfterSize       int
}

func (r nasRWRecord) valid() bool {
	return r.Before.valid() && r.AfterSize >= 0 && r.AfterSize <= nasRWMaxBytes && r.AfterDigest != [32]byte{} &&
		(r.RestoreOf == "" || nativeCanonicalSubject(r.RestoreOf))
}

func (c *nasRWCore) preview(ctx context.Context, actor nasRWActor, target string, content []byte) (nasRWPlan, error) {
	if !c.target(target) || !nasRWText(content) || !actor.allowed(ctx) {
		return nasRWPlan{}, ErrUnavailable
	}
	before, err := c.relay.inspect(ctx, target)
	if err != nil || !before.valid() || !nasRWText(before.Content) || !actor.allowed(ctx) {
		return nasRWPlan{}, ErrUnavailable
	}
	return c.plan(actor, target, before, content, "")
}

func (c *nasRWCore) plan(actor nasRWActor, target string, before nasRWSnapshot, content []byte, restoreOf string) (nasRWPlan, error) {
	if before.Version.Exists && bytes.Equal(before.Content, content) {
		return nasRWPlan{}, ErrUnavailable
	}
	before.Content = bytes.Clone(before.Content)
	record := nasRWRecord{target, restoreOf, before, sha256.Sum256(content), len(content)}
	return nasRWPlan{uuid.NewString(), actor.subject, actor.binding(), time.Now().Add(2 * time.Minute), record, bytes.Clone(content)}, nil
}

type nasRWReceipt struct {
	ID, State string
}

func (c *nasRWCore) confirm(ctx context.Context, actor nasRWActor, plan nasRWPlan) (nasRWReceipt, error) {
	if !nativeCanonicalSubject(plan.id) || plan.actor != actor.subject || plan.binding != actor.binding() ||
		!c.target(plan.record.Path) || !plan.record.valid() ||
		plan.record.AfterDigest != sha256.Sum256(plan.content) || plan.record.AfterSize != len(plan.content) ||
		(plan.record.RestoreOf == "" && !nasRWText(plan.record.Before.Content)) || !nasRWText(plan.content) || !actor.allowed(ctx) || !time.Now().Before(plan.expires) {
		return nasRWReceipt{}, ErrUnavailable
	}
	// Unknown is durable before any side effect. Even if the process dies
	// between this transaction and the relay call, this ID can never resend.
	inserted, err := c.record(ctx, plan)
	if err != nil {
		return nasRWReceipt{plan.id, "unknown"}, nil
	}
	if !inserted {
		return nasRWReceipt{}, ErrUnavailable
	}
	if !actor.allowed(ctx) || !time.Now().Before(plan.expires) {
		return c.finish(ctx, plan, nasRWResult{State: "stopped"}), nil
	}
	result, err := c.relay.apply(ctx, nasRWRequest{plan.id, plan.record.Path, plan.record.Before.Version, plan.content})
	if err != nil || !plan.record.accepts(result) {
		return nasRWReceipt{plan.id, "unknown"}, nil
	}
	return c.finish(ctx, plan, result), nil
}

func (r nasRWRecord) accepts(result nasRWResult) bool {
	v := result.Version
	if result.State == "conflict" {
		return v == (nasRWVersion{})
	}
	before := r.Before.Version
	return result.State == "verified" && v.valid() && v.Exists && v.ParentID == before.ParentID &&
		(!before.Exists || v.FileID == before.FileID) && v.Size == r.AfterSize && v.Digest == r.AfterDigest
}

func (c *nasRWCore) aad(id, actor, purpose string) []byte {
	key := agentHash("nas-rw-record-v1", id, actor, purpose)
	return key[:]
}

func (c *nasRWCore) record(ctx context.Context, plan nasRWPlan) (bool, error) {
	raw, err := json.Marshal(plan.record)
	defer clear(raw)
	if err != nil || len(raw) > 131072-c.box.Overhead() {
		return false, ErrUnavailable
	}
	sealed := c.box.Seal(nil, nil, raw, c.aad(plan.id, plan.actor, "before"))
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SET LOCAL synchronous_commit=on"); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO ai_nas_write (id,actor,state,sealed) VALUES ($1,$2,'unknown',$3) ON CONFLICT DO NOTHING", plan.id, plan.actor, sealed)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	return true, tx.Commit()
}

func (c *nasRWCore) finish(ctx context.Context, plan nasRWPlan, result nasRWResult) nasRWReceipt {
	var outcome []byte
	if result.State == "verified" {
		raw, err := json.Marshal(result.Version)
		if err != nil {
			return nasRWReceipt{plan.id, "unknown"}
		}
		outcome = c.box.Seal(nil, nil, raw, c.aad(plan.id, plan.actor, "outcome"))
	}
	// Record observed effects even if the browser disconnects. A failed
	// settlement must leave the original unknown row and its backup intact.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	res, err := c.db.ExecContext(ctx, "UPDATE ai_nas_write SET state=$3,outcome=$4,updated_at=clock_timestamp() WHERE id=$1 AND actor=$2 AND state='unknown'", plan.id, plan.actor, result.State, outcome)
	if err != nil {
		return nasRWReceipt{plan.id, "unknown"}
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return nasRWReceipt{plan.id, "unknown"}
	}
	return nasRWReceipt{plan.id, result.State}
}

func (c *nasRWCore) load(ctx context.Context, id string) (nasRWRecord, string, nasRWVersion, error) {
	var actor, state string
	var sealed, outcome []byte
	var record nasRWRecord
	var version nasRWVersion
	err := c.db.QueryRowContext(ctx, "SELECT actor,state,sealed,outcome FROM ai_nas_write WHERE id=$1", id).Scan(&actor, &state, &sealed, &outcome)
	if err != nil || len(sealed) < c.box.Overhead() || len(sealed) > 131072 {
		return record, "", version, ErrUnavailable
	}
	raw, err := c.box.Open(nil, nil, sealed, c.aad(id, actor, "before"))
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, &record) != nil || !record.valid() || !c.target(record.Path) {
		return nasRWRecord{}, "", version, ErrUnavailable
	}
	if state == "verified" {
		raw, err := c.box.Open(nil, nil, outcome, c.aad(id, actor, "outcome"))
		defer clear(raw)
		if err != nil || json.Unmarshal(raw, &version) != nil || !record.accepts(nasRWResult{state, version}) {
			return nasRWRecord{}, "", nasRWVersion{}, ErrUnavailable
		}
	}
	return record, state, version, nil
}

// There is no automatic restore. A verified write can be restored only while
// its exact readback version remains current. For an ambiguous interrupted
// write the human must review the actual current bytes (which may be partial)
// and approve a new version-bound change. Absent-file writes cannot be removed
// through this interface, even when incomplete.
func (c *nasRWCore) restorePreview(ctx context.Context, actor nasRWActor, id string) (nasRWPlan, error) {
	if !nativeCanonicalSubject(id) || !actor.allowed(ctx) {
		return nasRWPlan{}, ErrUnavailable
	}
	record, state, verified, err := c.load(ctx, id)
	if err != nil || (state != "verified" && state != "unknown") || !record.Before.Version.Exists || !nasRWText(record.Before.Content) {
		return nasRWPlan{}, ErrUnavailable
	}
	current, err := c.relay.inspect(ctx, record.Path)
	if err != nil || !current.valid() || !current.Version.Exists || !actor.allowed(ctx) ||
		current.Version.ParentID != record.Before.Version.ParentID || current.Version.FileID != record.Before.Version.FileID ||
		(state == "verified" && current.Version != verified) {
		return nasRWPlan{}, ErrUnavailable
	}
	return c.plan(actor, record.Path, current, record.Before.Content, id)
}
