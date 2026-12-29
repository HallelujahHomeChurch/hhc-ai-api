package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPrintWorkerEndToEnd(t *testing.T) {
	for _, tc := range []string{"user", "admin", "revoked", "changed", "expired", "unknown", "closed"} {
		t.Run(tc, func(t *testing.T) {
			fx := serviceFixture(t, "user")
			f := setupNativeOIDCMCP(t, fx.g)
			a := setupSplit(t)
			g := fx.g
			g.worker = a.g.worker
			key := strings.Repeat("a", 64)
			g.worker.print = &workerPrinter{profile: key}
			g.nativeOIDC.printPreview = true
			g.desk.ai, g.desk.token, g.desk.master = a.g.desk.ai, a.g.desk.token, a.g.desk.master
			g.desk.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == workerTestOrigin+workerAPI {
					return a.g.desk.client.Transport.RoundTrip(r)
				}
				var doc job
				if r.URL.String() != "http://127.0.0.1:8084/convert" || json.NewDecoder(r.Body).Decode(&doc) != nil || doc.Kind != "print-a3" {
					t.Error("conversion")
					return nil, ErrUnavailable
				}
				doc.Kind, doc.Text = "a3", "3"
				raw, _ := json.Marshal(doc)
				return nativeFixtureReply(200, string(raw))
			})}
			changed := false
			fx.provider.override = func(r *http.Request, v url.Values, body string) (string, error) {
				if v.Get("method") == "download" && changed {
					return "%PDF-34", nil
				}
				return body, nil
			}
			opts := &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}}
			owner := f.session(t, f.bob, nativeFixtureBob, opts)
			other := f.session(t, f.alice, nativeFixtureAlice, opts)
			if tc == "admin" || tc == "revoked" {
				owner, other = other, owner
			}
			device := func(path, body string, code int) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				g.workerDevice(w, splitRequest(workerPath+path, "", body))
				if w.Code != code {
					t.Fatalf("%s: got %d, want %d", path, w.Code, code)
				}
				return w
			}
			var search struct {
				ID    string `json:"search_id"`
				Files []nasChoice
			}
			submit := func(mode, color string) string {
				raw := nativeTestCall(t, owner, "nas_search", map[string]string{"root": "/docs", "query": "Item"}, true)
				if json.Unmarshal([]byte(raw), &search) != nil || len(search.Files) != 1 {
					t.Fatal("search")
				}
				args := map[string]string{"search_id": search.ID, "handle": search.Files[0].Handle, "color": color, "fold": "set"}
				nativeTestCall(t, owner, "hhc_print_submit", args, false)
				args["fold"] = mode
				call := &mcp.CallToolParams{Name: "hhc_print_submit", Arguments: args}
				proof, err := owner.CallTool(t.Context(), call)
				if err != nil || proof.IsError || proof.RequestState == "" {
					t.Fatal("no confirmation", err)
				}
				message := proof.InputRequests["confirm"].(*mcp.ElicitParams).Message
				if !strings.Contains(message, "3 號盤") || !strings.Contains(message, "3 頁") || mode == "a3_short" && !strings.Contains(message, "2 張") {
					t.Fatal("summary", message)
				}
				call.RequestState = proof.RequestState
				call.InputResponses = mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}}
				reply, err := owner.CallTool(t.Context(), call)
				if err != nil || reply.IsError {
					t.Fatal("submit", err)
				}
				var data map[string]string
				text := reply.Content[0].(*mcp.TextContent).Text
				if json.Unmarshal([]byte(text), &data) != nil || !nasTab.MatchString(data["job_id"]) {
					t.Fatal("receipt", text)
				}
				if r, e := owner.CallTool(t.Context(), call); e == nil && !r.IsError {
					t.Fatal("approval replay")
				}
				return data["job_id"]
			}
			id := submit("a3_short", "color")
			status := map[string]string{"job_id": id}
			nativeTestCall(t, other, "hhc_print_status", status, false)
			device("claim", "{}", 204)
			device("claim", `{"print":"`+strings.Repeat("b", 64)+`"}`, 204)
			body := `{"print":"` + key + `"}`
			var j struct {
				JobID, Tool, SourceID, Profile, Mode, Color, SHA256, Guard string
				Pages                                                      int
				ExpiresAt                                                  int64
			}
			if json.Unmarshal(device("claim", body, 200).Body.Bytes(), &j) != nil || j.JobID != id || j.Tool != printTool ||
				j.Profile != key || j.Mode != "a3_short" || j.Color != "color" || j.Pages != 3 || j.ExpiresAt > time.Now().Unix()+120 ||
				!ownerPrefix.MatchString(j.Guard) || j.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("%PDF-12"))) {
				t.Fatal("bad claim", j)
			}
			device("claim", body, 204)
			fetch := fmt.Sprintf(`{"jobId":%q,"state":"running","count":0,"print":%q}`, id, j.SourceID)
			device("report", strings.Replace(fetch, j.SourceID, key, 1), 409)
			want := 200
			switch tc {
			case "changed":
				changed = true
				want = 409
			case "revoked":
				f.revoked.Store(true)
				want = 409
			case "closed":
				nativeTestCall(t, owner, "nas_close_search", map[string]string{"search_id": search.ID}, true)
				want = 409
			case "expired":
				if _, e := a.db.Exec("UPDATE ai_worker_job SET print_until=1"); e != nil {
					t.Fatal(e)
				}
				want = 409
			}
			r := device("report", fetch, want)
			if want != 200 {
				if r.Body.Len() != 0 {
					t.Fatal("leaked content")
				}
				return
			}
			if r.Body.String() != "%PDF-12" || r.Header().Get("X-Job") != id || r.Header().Get("Content-Type") != "application/pdf" || r.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("fetch")
			}
			device("report", fetch, 409)
			state, count, public := "completed", 1, "spooled"
			if tc == "unknown" {
				state, count, public = "unknown", 0, "unknown"
			}
			report := fmt.Sprintf(`{"jobId":%q,"state":%q,"count":%d}`, id, state, count)
			device("report", report, 204)
			device("report", report, 204)
			if !strings.Contains(nativeTestCall(t, owner, "hhc_print_status", status, true), public) {
				t.Fatal("state")
			}
			nativeTestCall(t, owner, "nas_close_search", map[string]string{"search_id": search.ID}, true)
			fx.loggedOut()
			fx.provider.loggedOut = make(chan struct{})
			if next := submit("a3", "mono"); (next == id) != (tc == "unknown") {
				t.Fatal("wrong dedupe", tc)
			}
			if tc == "unknown" {
				device("claim", body, 204)
			}
			nativeTestCall(t, owner, "nas_close_search", map[string]string{"search_id": search.ID}, true)
		})
	}
}
