package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNativeNASRWConfirmationAndRecovery(t *testing.T) {
	db := rwDB(t)
	fixture := newRWFixture()
	fixture.set([]byte("synthetic original"))
	relay, _ := rwTestHTTPRelay(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := rwTestDecodeRequest(t, r)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/inspect" {
			snapshot, _ := fixture.inspect(r.Context(), request.Path)
			_ = json.NewEncoder(w).Encode(rwSnapshotWire(snapshot))
			return
		}
		if r.URL.Path != "/v1/apply" || request.Expected == nil || request.Content == nil {
			t.Error("unexpected relay call")
			w.WriteHeader(400)
			return
		}
		raw, _ := json.Marshal(request.Expected)
		expected, ok := nasRWDecodeVersion(raw)
		content, err := base64.StdEncoding.Strict().DecodeString(*request.Content)
		if !ok || err != nil {
			t.Error("invalid expected version")
			w.WriteHeader(400)
			return
		}
		result, err := fixture.apply(r.Context(), nasRWRequest{request.ID, request.Path, expected, content})
		if err != nil {
			w.WriteHeader(503) // ambiguous interruption, not a safe conflict
			return
		}
		_ = json.NewEncoder(w).Encode(rwResultWire(result))
	}))
	core, err := newNASRWCore(db, bytes.Repeat([]byte{1}, 32), relay, []string{"/approved"}, "/approved/pilot")
	if err != nil {
		t.Fatal(err)
	}
	// An independent committed PostgreSQL row must exist even when the relay
	// receives the mutation through real mTLS from the native MCP tool.
	fixture.beforeApply = func(request nasRWRequest) error {
		var sealed []byte
		var state string
		if err := db.QueryRow("SELECT state,sealed FROM ai_nas_write WHERE id=$1", request.ID).Scan(&state, &sealed); err != nil || state != "unknown" || (len(fixture.file.Content) >= 8 && bytes.Contains(sealed, fixture.file.Content)) {
			t.Error("MCP dispatched before durable encrypted backup")
			return ErrUnavailable
		}
		stored, state, _, err := core.load(t.Context(), request.ID)
		if err != nil || state != "unknown" || !bytes.Equal(stored.Before.Content, fixture.file.Content) {
			t.Error("incorrect before-image for MCP write")
			return ErrUnavailable
		}
		return nil
	}
	gate := &accessGate{desk: &desk{slots: make(chan struct{}, 2)}, nasRW: core}
	f := setupNativeOIDCMCP(t, gate)
	options := &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}}
	a := f.session(t, f.alice, nativeFixtureAlice, options)
	b := f.session(t, f.bob, nativeFixtureBob, options)
	for _, test := range []struct {
		session *mcp.ClientSession
		want    int
	}{{a, 4}, {b, 0}} {
		list, err := test.session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, tool := range list.Tools {
			if strings.HasPrefix(tool.Name, "nas_rw_") {
				count++
			}
		}
		if count != test.want {
			t.Fatal("RW role discovery", count, test.want)
		}
	}
	if got := nativeTestCall(t, a, "nas_rw_read_text", map[string]string{"path": rwFixturePath}, true); !strings.Contains(got, "synthetic original") {
		t.Fatal("read incorrect")
	}
	if res, err := b.CallTool(t.Context(), &mcp.CallToolParams{Name: "nas_rw_read_text", Arguments: map[string]string{"path": rwFixturePath}}); err == nil && res != nil && !res.IsError {
		t.Fatal("user read RW")
	}
	args := map[string]string{"path": rwFixturePath, "content": "synthetic replacement 中文"}
	restoreArgs := func(id string) map[string]string { return map[string]string{"receipt": id} }
	approve := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}}
	decline := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "decline"}}
	preview := func(tool string, input any) *mcp.CallToolResult {
		t.Helper()
		result, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: input})
		if err != nil || result == nil || !result.NeedsInput() || result.RequestState == "" || len(result.Content) != 0 {
			t.Fatal("expected browser confirmation", err)
		}
		form, ok := result.InputRequests["confirm"].(*mcp.ElicitParams)
		if !ok || form.Mode != "form" || !strings.Contains(form.Message, rwFixturePath) {
			t.Fatal("missing exact confirmation target")
		}
		return result
	}
	confirm := func(tool string, input any, pending *mcp.CallToolResult, answer mcp.InputResponseMap) (*mcp.CallToolResult, error) {
		return a.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: input, RequestState: pending.RequestState, InputResponses: answer})
	}
	failed := func(result *mcp.CallToolResult, err error) bool { return err != nil || result == nil || result.IsError }
	readFixture := func() (string, int) {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return string(fixture.file.Content), fixture.calls
	}
	pending := preview("nas_rw_write_text", args)
	form := pending.InputRequests["confirm"].(*mcp.ElicitParams)
	if !strings.Contains(form.Message, "synthetic original") || !strings.Contains(form.Message, "synthetic replacement 中文") {
		t.Fatal("form omitted before or after bytes")
	}
	if _, calls := readFixture(); calls != 0 {
		t.Fatal("preview mutated NAS")
	}
	if res, err := b.CallTool(t.Context(), &mcp.CallToolParams{Name: "nas_rw_write_text", Arguments: args, RequestState: pending.RequestState, InputResponses: approve}); !failed(res, err) {
		t.Fatal("cross-account confirmation")
	}
	if res, err := confirm("nas_rw_write_text", map[string]string{"path": rwFixturePath, "content": "tampered"}, pending, approve); !failed(res, err) {
		t.Fatal("changed continuation arguments")
	}
	pending = preview("nas_rw_write_text", args)
	if res, err := confirm("nas_rw_write_text", args, pending, decline); failed(res, err) {
		t.Fatal("decline failed", err)
	}
	if _, calls := readFixture(); calls != 0 {
		t.Fatal("declined or tampered form mutated NAS")
	}
	pending = preview("nas_rw_write_text", args)
	f.changedRole.Store(true)
	if res, err := confirm("nas_rw_write_text", args, pending, approve); !failed(res, err) {
		t.Fatal("stale role confirmation")
	}
	f.changedRole.Store(false)
	pending = preview("nas_rw_write_text", args)
	result, err := confirm("nas_rw_write_text", args, pending, approve)
	if failed(result, err) {
		t.Fatal("write confirmation", err)
	}
	receipt := func(result *mcp.CallToolResult, want string) string {
		t.Helper()
		var response map[string]string
		if len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response) != nil || response["state"] != want || !nativeCanonicalSubject(response["receipt"]) {
			t.Fatal("unexpected receipt", response)
		}
		return response["receipt"]
	}
	id := receipt(result, "verified")
	if text, calls := readFixture(); text != args["content"] || calls != 1 {
		t.Fatal("write verification")
	}
	if res, err := confirm("nas_rw_write_text", args, pending, approve); !failed(res, err) {
		t.Fatal("replayed form")
	}
	if got := nativeTestCall(t, a, "nas_rw_status", restoreArgs(id), true); !strings.Contains(got, `"state":"verified"`) || strings.Contains(got, "synthetic original") {
		t.Fatal("status metadata")
	}
	pending = preview("nas_rw_restore", restoreArgs(id))
	result, err = confirm("nas_rw_restore", restoreArgs(id), pending, approve)
	if failed(result, err) {
		t.Fatal("restore", err)
	}
	receipt(result, "verified")
	if text, calls := readFixture(); text != "synthetic original" || calls != 2 {
		t.Fatal("restore data")
	}
	fixture.mu.Lock()
	fixture.partial = true
	fixture.mu.Unlock()
	pending = preview("nas_rw_write_text", args)
	result, err = confirm("nas_rw_write_text", args, pending, approve)
	if err != nil || result == nil || !result.IsError {
		t.Fatal("ambiguous write reported success", err)
	}
	unknown := receipt(result, "unknown")
	if got := nativeTestCall(t, a, "nas_rw_status", restoreArgs(unknown), true); !strings.Contains(got, `"state":"unknown"`) {
		t.Fatal("unknown receipt missing")
	}
	if res, err := confirm("nas_rw_write_text", args, pending, approve); !failed(res, err) {
		t.Fatal("ambiguous replay")
	}
	fixture.mu.Lock()
	fixture.partial = false
	fixture.mu.Unlock()
	pending = preview("nas_rw_restore", restoreArgs(unknown))
	if form := pending.InputRequests["confirm"].(*mcp.ElicitParams); !strings.Contains(form.Message, `\xe6`) {
		t.Fatal("ambiguous partial bytes hidden")
	}
	result, err = confirm("nas_rw_restore", restoreArgs(unknown), pending, approve)
	if failed(result, err) {
		t.Fatal("unknown restore", err)
	}
	if text, calls := readFixture(); text != "synthetic original" || calls != 4 {
		t.Fatal("unknown restore bytes")
	}
}

func TestNASRWConfigAndRoleReadiness(t *testing.T) {
	for _, name := range []string{"NAS_SERVICE_RW_ENABLED", "NAS_SERVICE_RW_SCOPE", "NAS_SERVICE_RW_RELAY_IP", "HHC_NAS_RW_DATABASE_URL", "HHC_NAS_RW_DATA_KEY"} {
		t.Setenv(name, "")
	}
	gate := &accessGate{}
	if err := gate.initNASRW(); err != nil || gate.nasRW != nil {
		t.Fatal("default disabled")
	}
	t.Setenv("NAS_SERVICE_RW_SCOPE", "/approved/pilot")
	if err := gate.initNASRW(); err == nil {
		t.Fatal("partial disabled configuration accepted")
	}
	t.Setenv("NAS_SERVICE_RW_SCOPE", "")
	t.Setenv("NAS_SERVICE_RW_ENABLED", "true")
	if err := gate.initNASRW(); err == nil {
		t.Fatal("enabled without native OIDC and RO accepted")
	}
	db := rwDB(t)
	mcpSQL, err := os.ReadFile("mcp_links.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(mcpSQL)); err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	var name, database string
	if err = db.QueryRow("SELECT current_schema(),current_database()").Scan(&name, &database); err != nil {
		t.Fatal(err)
	}
	role := "nasverify_" + name
	if _, err = db.Exec("CREATE ROLE " + role + " NOLOGIN NOINHERIT CONNECTION LIMIT 2; GRANT USAGE ON SCHEMA " + name + " TO " + role + "; SET ROLE " + role); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec("RESET ROLE; DROP OWNED BY " + role + "; DROP ROLE " + role); err != nil {
			t.Error(err)
		}
	}()
	if nasRWDatabaseReady(t.Context(), db, role, database, name) {
		t.Fatal("missing table privilege accepted")
	}
	if _, err = db.Exec("RESET ROLE; GRANT SELECT, INSERT(id,actor,state,sealed), UPDATE(state,outcome,updated_at) ON ai_nas_write TO " + role + "; SET ROLE " + role); err != nil {
		t.Fatal(err)
	}
	if !nasRWDatabaseReady(t.Context(), db, role, database, name) {
		t.Fatal("least-privilege role denied")
	}
	if nasRWDatabaseReady(t.Context(), db, role, database, "public") {
		t.Fatal("misdirected search path accepted")
	}
	if _, err = db.Exec("RESET ROLE; GRANT UPDATE(sealed) ON ai_nas_write TO " + role + "; SET ROLE " + role); err != nil {
		t.Fatal(err)
	}
	if nasRWDatabaseReady(t.Context(), db, role, database, name) {
		t.Fatal("immutable backup update accepted")
	}
	if _, err = db.Exec("RESET ROLE; REVOKE UPDATE(sealed) ON ai_nas_write FROM " + role + "; GRANT SELECT ON ai_attempt TO " + role + "; SET ROLE " + role); err != nil {
		t.Fatal(err)
	}
	if nasRWDatabaseReady(t.Context(), db, role, database, name) {
		t.Fatal("unrelated ledger read accepted")
	}
}

func TestNativeNASRWProposalBound(t *testing.T) {
	var proposals agentProposals
	for i := 0; i < 16; i++ {
		owner := agentHash("owner", i)
		p := agentProposal{ticket: agentHash("ticket", i), expires: time.Now().Add(time.Minute), nasWrite: &nasRWPlan{}}
		if _, ok := proposals.exchange(owner, "", p); !ok {
			t.Fatal("bounded plan rejected", i)
		}
	}
	if _, ok := proposals.exchange(agentHash("overflow"), "", agentProposal{ticket: agentHash("overflow"), expires: time.Now().Add(time.Minute), nasWrite: &nasRWPlan{}}); ok {
		t.Fatal("unbounded plan retention")
	}
	if _, ok := proposals.exchange(agentHash("unrelated"), "", agentProposal{ticket: agentHash("unrelated"), expires: time.Now().Add(time.Minute)}); !ok {
		t.Fatal("ordinary proposals affected")
	}
	// Other user-owned normal MCP tools retain their independent capacity.
}
