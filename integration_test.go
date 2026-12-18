package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Optional contract test against the real, isolated consumer checkouts.
// The only listener is a temporary loopback TLS server; no external inference.
func TestConsumers(t *testing.T) {
	cms, line := os.Getenv("AI_TEST_CMS"), os.Getenv("AI_TEST_LINE")
	if cms == "" || line == "" {
		t.Skip("consumer worktrees not specified")
	}
	db := testDB(t)
	env := configFixture()
	s, err := configure(func(k string) string { return env[k] }, db)
	if err != nil {
		t.Fatal(err)
	}
	for work, rt := range s.routes {
		rt.send = func(ctx context.Context, p string, b []byte) (Result, error) {
			if work == "embedding" {
				if p == "openai" {
					return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
				}
				return vectorReply(), nil
			}
			key := work
			if work == "evaluation" {
				key = "recognition"
			}
			text := map[string]string{"translation": `{"title":"test"}`, "summary": `{"summary":"test"}`, "classification": `{"classifications":[{"id":"block","kind":"teaching"}]}`, "assistant": `{"key":"news.drafts"}`, "recognition": `{"page":1,"blocks":[{"mode":"native","role":"cover_verse","group":"verse","text":"","sourceIds":["p1-t1","p1-t2"],"box":{"x":0,"y":0,"width":0,"height":0}}],"unassignedIds":[]}`, "line": "OK"}[key]
			var item any = map[string]any{"type": "message", "role": "assistant", "status": "completed", "id": "msg_1", "content": []any{map[string]any{"type": "output_text", "annotations": []any{}, "text": text}}}
			if work == "line" && !bytes.Contains(b, []byte("function_call_output")) {
				if p == "openai" {
					return Result{Status: 429, Body: []byte(`{"error":{"code":"credit_balance_exhausted"}}`)}, nil
				}
				item = map[string]any{"type": "function_call", "status": "completed", "call_id": "call_test", "name": "check", "arguments": "{}", "id": "fc_test"}
			}
			model := "gpt-6.1-terra-2026-10-26"
			if work == "recognition" && p == "openai" && bytes.Contains(b, []byte(`"model":"gpt-6.1-terra"`)) {
				model = "gpt-6.1-terra"
			}
			resp, _ := json.Marshal(map[string]any{"id": "resp_fixture", "object": "response", "status": "completed", "model": model, "output": []any{item}, "usage": map[string]any{"input_tokens": 20, "output_tokens": 14, "total_tokens": 34, "output_tokens_details": map[string]int{"reasoning_tokens": 0}, "input_tokens_details": map[string]int{"cached_tokens": 0}}})
			return Result{Status: 200, Body: resp}, nil
		}
		s.routes[work] = rt
	}
	ts := httptest.NewTLSServer(s)
	defer ts.Close()
	tmp := t.TempDir()
	ca := filepath.Join(tmp, "fixture.crt")
	if err = os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	source, _ := filepath.Abs("testdata/contract.go")
	overlay := filepath.Join(tmp, "overlay.json")
	m, _ := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(cms, "internal/onlinebulletins/ai_wire_test.go"): source}})
	if err = os.WriteFile(overlay, m, 0600); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("testdata/line.mjs")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{cms, line} {
		cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-overlay", overlay, "-run", "^TestSyntheticSharedAI$", "./internal/onlinebulletins")
		if dir == line {
			cmd = exec.CommandContext(t.Context(), "node", "--input-type=module")
			cmd.Stdin = bytes.NewReader(script)
		}
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GOPROXY=off", "FIXTURE_ADDR=" + ts.Listener.Addr().String(), "FIXTURE_CA=" + ca, "NODE_EXTRA_CA_CERTS=" + ca}
		if out, e := cmd.CombinedOutput(); e != nil {
			rows, _ := db.report(t.Context())
			t.Fatalf("fixture %s: %s %#v", filepath.Base(dir), out, rows)
		}
	}
	totals, e := db.report(t.Context())
	if e != nil || len(totals) != 11 {
		t.Fatal(e, totals)
	}
	for _, r := range totals {
		if r.HeldMicros != 0 {
			t.Fatal("unexpected hold")
		}
		t.Log(fmt.Sprint(r.Workload, " ", r.Provider, " ", r.State, " ", r.Attempts))
	}
}
