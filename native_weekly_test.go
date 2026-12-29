package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNativeWeeklyPublishedQuery(t *testing.T) {
	g := &accessGate{desk: &desk{slots: make(chan struct{}, 2)}}
	f := setupNativeOIDCMCP(t, g)
	var requests atomic.Int32
	var malformed, revoke atomic.Bool
	row := fmt.Sprintf(`{"issue":1753,"revision":2,"source":"Weekly-1753.pdf","source_sha256":%q,"page_count":4,"payload":{"summary":"fixture summary","evidence":[{"page":1,"quote":"fixture evidence"}],"announcements":[],"sayings":[{"page":3,"quote":"fixture verified","status":"verified"},{"page":4,"quote":"fixture candidate","status":"candidate"}]},"published":1700000000}`, strings.Repeat("a", 64))
	g.desk.client = &http.Client{Transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.URL.String() != weeklyQueryURL || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || len(r.Header) != 1 {
			t.Error("unexpected weekly reader destination, identity or headers")
			return nativeFixtureReply(403, "{}")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nativeFixtureReply(400, "{}")
		}
		record := row
		switch string(body) {
		case `{"issue":"latest"}`, `{"issue":"1753"}`:
		case `{"issue":"1754"}`:
			record = "null"
		default:
			t.Error("unexpected weekly reader input")
			return nativeFixtureReply(403, "{}")
		}
		if malformed.Load() {
			record = strings.Replace(row, `"issue":1753`, `"issue":9999`, 1)
		}
		if revoke.Load() {
			f.revoked.Store(true)
		}
		return nativeFixtureReply(200, fmt.Sprintf(`{"version":1,"snapshot_at":%d,"record":%s}`, time.Now().Unix(), record))
	})}
	a := f.session(t, f.alice, nativeFixtureAlice, nil)
	b := f.session(t, f.bob, nativeFixtureBob, nil)
	assertList := func(c *mcp.ClientSession, enabled bool) {
		t.Helper()
		tools, err := c.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range tools.Tools {
			if strings.HasPrefix(tool.Name, "church_weekly_") {
				found = true
				if tool.Name != weeklyQueryTool || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
					t.Fatal("unexpected published weekly capability")
				}
			}
		}
		if found != enabled {
			t.Fatal("incorrect weekly tool availability")
		}
	}
	assertList(a, false)
	assertList(b, false)
	g.nativeOIDC.weeklyRead = true
	assertList(a, true)
	assertList(b, true)
	for _, c := range []*mcp.ClientSession{a, b} {
		for _, issue := range []string{"latest", "1753"} {
			text := nativeTestCall(t, c, weeklyQueryTool, map[string]string{"issue": issue}, true)
			var result weeklyQueryResponse
			if json.Unmarshal([]byte(text), &result) != nil || string(result.Record) != row || result.SnapshotAt <= 0 {
				t.Fatal("published evidence or source revision changed")
			}
		}
	}
	missing := nativeTestCall(t, b, weeklyQueryTool, map[string]string{"issue": "1754"}, true)
	if !strings.Contains(missing, `"record":null`) {
		t.Fatal("missing issue reported as a published record")
	}
	before := requests.Load()
	for _, args := range []any{
		map[string]string{"issue": "../private"}, map[string]string{"issue": "001753"},
		map[string]string{"issue": "latest", "actor": "admin"}, map[string]string{"issue": ""},
		map[string]string{"issue": "latest", "action": "publish"},
	} {
		nativeTestCall(t, b, weeklyQueryTool, args, false)
	}
	if requests.Load() != before {
		t.Fatal("invalid input reached document worker")
	}
	malformed.Store(true)
	nativeTestCall(t, a, weeklyQueryTool, map[string]string{"issue": "1753"}, false)
	malformed.Store(false)
	// A revoked owner cannot receive data even if the worker responds successfully.
	revoke.Store(true)
	nativeTestCall(t, a, weeklyQueryTool, map[string]string{"issue": "latest"}, false)
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Host = "127.0.0.1:8082"
	w := httptest.NewRecorder()
	g.nativeMCP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatal("unsigned caller accepted")
	}
}

func TestNativeWeeklyFlagAndResponseValidation(t *testing.T) {
	g := &accessGate{}
	for _, flag := range []string{"true", "unexpected"} {
		if g.initNativeMCP(func(k string) string {
			if k == "HHC_WEEKLY_READ_ENABLED" {
				return flag
			}
			return ""
		}) == nil {
			t.Fatal("weekly-only flag accepted without native OIDC")
		}
	}
	for _, raw := range []string{
		`{"version":1,"snapshot_at":1700000000}`, `{"version":0,"snapshot_at":1700000000,"record":null}`,
		`{"version":1,"snapshot_at":1700000000,"record":null,"record":null}`,
		`{"version":1,"snapshot_at":9999999999,"record":null}`,
		`{"version":1,"snapshot_at":1700000000,"record":null,"identity":"other"}`,
		`{"version":1,"snapshot_at":1700000000,"record":null}{}`,
	} {
		if validWeeklyResponse([]byte(raw), "latest") {
			t.Fatal("invalid worker response accepted")
		}
	}
}
