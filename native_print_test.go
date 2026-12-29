package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNativePrintProof(t *testing.T) {
	for _, tc := range []struct{ mode, color, fold string }{
		{"ok", "mono", "none"}, {"ok", "color", "none"}, {"ok", "mono", "flat"}, {"ok", "color", "each"}, {"ok", "color", "set"}, {"admin", "mono", "set"},
		{"sent", "color", "set"}, {"unknown", "color", "set"}, {"cancel", "color", "set"}, {"changed", "color", "set"}, {"content", "color", "set"}, {"revoked", "color", "set"},
	} {
		t.Run(tc.mode+"-"+tc.color+"-"+tc.fold, func(t *testing.T) {
			fx := serviceFixture(t, "user")
			f := setupNativeOIDCMCP(t, fx.g)
			a := f.session(t, f.alice, nativeFixtureAlice, &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}})
			b := f.session(t, f.bob, nativeFixtureBob, &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}})
			if tc.mode == "admin" || tc.mode == "revoked" {
				a, b = b, a
			}
			name := "hhc_print_preview"
			sending := tc.mode == "sent" || tc.mode == "unknown" || tc.mode == "cancel"
			if sending {
				name = "hhc_print_submit"
			}
			tools, err := b.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools.Tools {
				if tool.Name == name {
					t.Fatal("enabled by default")
				}
			}
			fx.g.nativeOIDC.printPreview = true
			var attempts atomic.Int32
			if sending {
				fx.g.nativeOIDC.delivery = &printDelivery{strings.Repeat("d", 64), localIAM(func(r *http.Request) (*http.Response, error) {
					if r.URL.String() != "https://print-relay.internal:15446/v1/submit" || r.GetBody != nil || r.Header.Get("Authorization") != "" || !ownerPrefix.MatchString(r.Header.Get("X-Owner")) || !nasTab.MatchString(r.Header.Get("X-Job")) || !ownerPrefix.MatchString(r.Header.Get("X-Proof")) {
						t.Error("bad delivery")
					}
					attempts.Add(1)
					if tc.mode == "unknown" {
						return nil, io.ErrUnexpectedEOF
					}
					res, _ := nativeFixtureReply(200, "sent")
					res.Header.Set("X-Job", r.Header.Get("X-Job"))
					return res, nil
				})}
			}
			fx.g.desk.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
				var j job
				if r.URL.String() != "http://127.0.0.1:8084/convert" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&j) != nil || (j.Kind != "print-pdf" && j.Kind != "print-a4") {
					t.Error("unexpected conversion")
				}
				fx.converted.Add(1)
				if j.Kind == "print-a4" {
					j.Kind = "a4"
					j.Text = "7"
				} else {
					j.Kind = "preimposed"
				}
				raw, _ := json.Marshal(j)
				return nativeFixtureReply(200, string(raw))
			})}
			var changed bool
			fx.provider.override = func(r *http.Request, v url.Values, s string) (string, error) {
				if changed && v.Get("method") == "download" {
					return "%PDF-34", nil
				}
				return s, nil
			}
			var search struct {
				ID    string `json:"search_id"`
				Files []nasChoice
			}
			raw := nativeTestCall(t, b, "nas_search", map[string]string{"root": "/docs", "query": "Item"}, true)
			if json.Unmarshal([]byte(raw), &search) != nil || len(search.Files) != 1 {
				t.Fatal("no NAS selection")
			}
			args := map[string]string{"search_id": search.ID, "handle": search.Files[0].Handle, "color": tc.color, "fold": tc.fold}
			nativeTestCall(t, a, name, args, false)
			for _, key := range []string{"device", "tray", "copies", "pjl", "staple", "approve"} {
				args[key] = "1"
				nativeTestCall(t, b, name, args, false)
				delete(args, key)
			}
			if sending {
				args["color"] = "mono"
				nativeTestCall(t, b, name, args, false)
				args["color"] = "color"
			}
			call := &mcp.CallToolParams{Name: name, Arguments: args}
			proof, err := b.CallTool(t.Context(), call)
			if err != nil || proof.IsError || proof.RequestState == "" || len(proof.InputRequests) != 1 {
				t.Fatal("expected browser confirmation", err)
			}
			message := proof.InputRequests["confirm"].(*mcp.ElicitParams).Message
			if strings.Contains(message, "不會送印") == sending || strings.Contains(message, "短邊雙面") != (tc.fold != "none") || !strings.Contains(message, "Item.PDF") || attempts.Load() != 0 {
				t.Fatal("missing proof summary")
			}
			nativeTestCall(t, b, name, args, false)
			call.RequestState = proof.RequestState
			answer := &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
			call.InputResponses = mcp.InputResponseMap{"confirm": answer}
			if res, err := a.CallTool(t.Context(), call); err == nil && !res.IsError {
				t.Fatal("cross account approval")
			}
			switch tc.mode {
			case "cancel":
				answer.Action = "decline"
				answer.Content = nil
			case "changed":
				args["fold"] = "flat"
			case "content":
				changed = true
			case "revoked":
				f.revoked.Store(true)
			}
			result, err := b.CallTool(t.Context(), call)
			switch tc.mode {
			case "sent", "unknown":
				if err != nil || result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, `"state":"`+tc.mode+`"`) {
					t.Fatal("wrong delivery state", err)
				}
			case "ok", "admin":
				if err != nil || result.IsError || fx.converted.Load() != 2 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, `"dispatchAllowed":false`) {
					t.Fatal("proof not verified", err)
				}
			case "cancel":
				if err != nil || result.IsError || fx.converted.Load() != 1 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "取消") {
					t.Fatal("cancel")
				}
			default:
				if err == nil && !result.IsError {
					t.Fatal("invalid confirmation accepted")
				}
			}
			f.revoked.Store(false)
			args["fold"] = tc.fold
			if tc.mode != "revoked" {
				if res, err := b.CallTool(t.Context(), call); err == nil && !res.IsError {
					t.Fatal("replayed")
				}
			}
			if (tc.mode == "sent" || tc.mode == "unknown") && attempts.Load() != 1 || tc.mode == "cancel" && attempts.Load() != 0 {
				t.Fatal("unexpected number of attempts")
			}
			nativeTestCall(t, b, "nas_close_search", map[string]string{"search_id": search.ID}, true)
			fx.loggedOut()
		})
	}
}
