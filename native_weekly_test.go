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
	var nasRequests, logoutCount atomic.Int32
	var malformed, revoke, metadataChanged, downloaded atomic.Bool
	const fixedPath = "/文字事工/fixture-weekly/published.json"
	row := fmt.Sprintf(`{"issue":1753,"revision":2,"source":"Weekly-1753.pdf","source_sha256":%q,"page_count":4,"payload":{"summary":"fixture summary","evidence":[{"page":1,"quote":"fixture evidence"}],"announcements":[],"sayings":[{"page":3,"quote":"fixture verified","status":"verified"},{"page":4,"quote":"fixture candidate","status":"candidate"}]},"published":1700000000}`, strings.Repeat("a", 64))
	snapshot := fmt.Sprintf(`{"version":1,"exported_at":1700000000,"issues":[%s]}`, row)
	g.nas = newNASWorkspace("", nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		nasRequests.Add(1)
		defer r.Body.Close()
		if r.URL.String() != nasFilesURL || r.Method != http.MethodPost || r.ParseForm() != nil ||
			r.Header.Get("Authorization") != "" || r.GetBody != nil {
			t.Error("unexpected NAS transport request")
			return nativeFixtureReply(403, "{}")
		}
		values := r.PostForm
		method := values.Get("method")
		if method != "login" && r.Header.Get("Cookie") != "id=weekly-fixture" {
			t.Error("unexpected NAS session")
		}
		switch method {
		case "login":
			downloaded.Store(false)
			if values.Get("account") != "svc-hhc-ai-ro" || values.Get("session") != "FileStation" || values.Get("passwd") != "synthetic-weekly-fixture" || r.Header.Get("Cookie") != "" {
				t.Error("unexpected service-reader login")
			}
			return nativeFixtureReply(200, `{"success":true,"data":{"sid":"weekly-fixture"}}`)
		case "getinfo":
			if values.Get("path") != `["`+fixedPath+`"]` || values.Get("additional") != `["real_path","size","time","mount_point_type"]` || values.Get("api") != "SYNO.FileStation.List" {
				t.Error("unexpected weekly metadata path")
			}
			mtime := 1
			if metadataChanged.Load() && downloaded.Load() {
				mtime = 2
			}
			meta := fmt.Sprintf(`{"success":true,"data":{"files":[{"path":%q,"isdir":false,"additional":{"real_path":%q,"size":%d,"time":{"mtime":%d},"mount_point_type":""}}]}}`, fixedPath, "/volume1"+fixedPath, len(snapshot), mtime)
			return nativeFixtureReply(200, meta)
		case "download":
			if values.Get("path") != `["`+fixedPath+`"]` || values.Get("api") != "SYNO.FileStation.Download" || values.Get("mode") != `"download"` {
				t.Error("unexpected weekly download path")
			}
			downloaded.Store(true)
			return nativeFixtureReply(200, snapshot)
		case "logout":
			logoutCount.Add(1)
			return nativeFixtureReply(200, `{"success":true}`)
		default:
			t.Error("unexpected weekly NAS method")
			return nativeFixtureReply(403, "{}")
		}
	}))
	g.nas.ro = &nasRO{roots: []string{weeklyNASRoot}, password: func() (string, error) { return "synthetic-weekly-fixture", nil }}
	g.desk.client = &http.Client{Transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.URL.String() != weeklyQueryURL || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || len(r.Header) != 1 {
			t.Error("unexpected weekly reader destination, identity or headers")
			return nativeFixtureReply(403, "{}")
		}
		body, err := io.ReadAll(r.Body)
		var input struct {
			Issue    string `json:"issue"`
			Snapshot []byte `json:"snapshot"`
		}
		if err != nil || !strictWeeklyJSON(body, &input) || string(input.Snapshot) != snapshot {
			t.Error("unexpected weekly source handoff")
			return nativeFixtureReply(400, "{}")
		}
		record := row
		switch input.Issue {
		case "latest", "1753":
		case "1754":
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
	env := map[string]string{"WEBUI_MCP_NATIVE_OIDC": "true", "AI_WEBUI_NATIVE_JWT_SECRET": f.key,
		"AI_WEBUI_ACCOUNT_ADMISSION_TOKEN": f.admission, "HHC_WEEKLY_READ_ENABLED": "true", "HHC_WEEKLY_NAS_PATH": fixedPath}
	if err := g.initNativeMCP(func(key string) string { return env[key] }); err != nil {
		t.Fatal("reviewed weekly path configuration", err)
	}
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
	beforeNAS := nasRequests.Load()
	for _, args := range []any{
		map[string]string{"issue": "../private"}, map[string]string{"issue": "001753"},
		map[string]string{"issue": "latest", "actor": "admin"}, map[string]string{"issue": ""},
		map[string]string{"issue": "latest", "action": "publish"},
	} {
		nativeTestCall(t, b, weeklyQueryTool, args, false)
	}
	if requests.Load() != before || nasRequests.Load() != beforeNAS {
		t.Fatal("invalid input reached document worker")
	}
	metadataChanged.Store(true)
	nativeTestCall(t, a, weeklyQueryTool, map[string]string{"issue": "latest"}, false)
	if requests.Load() != before || logoutCount.Load() != 6 {
		t.Fatal("changed published source was disclosed or NAS session not closed")
	}
	metadataChanged.Store(false)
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
	for _, name := range []string{"/文字事工/published.json", "/文字事工/backup/published.json", "/文字事工/fixture/other.json", "/其他/fixture/published.json", "/文字事工/fixture/../published.json"} {
		if validWeeklyNASPath(name) {
			t.Fatal("invalid weekly source path accepted")
		}
	}
	if !validWeeklyNASPath("/文字事工/fixture/published.json") {
		t.Fatal("reviewed weekly source path rejected")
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

func TestWeeklySnapshotIsNotGeneralNASFile(t *testing.T) {
	var file nasFile
	if err := json.Unmarshal([]byte(`{"path":"/文字事工/fixture/published.json","isdir":false,"additional":{"real_path":"/volume1/文字事工/fixture/published.json","mount_point_type":"","size":100,"time":{"mtime":2}}}`), &file); err != nil {
		t.Fatal(err)
	}
	session := nasSession{service: true, root: weeklyNASRoot}
	if !session.fileCandidate(file) || session.candidate(file) || session.valid(file) {
		t.Fatal("published JSON was exposed to ordinary NAS document search/read")
	}
}
