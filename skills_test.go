package main

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrivateSkills(t *testing.T) {
	const create = `{"id":"demo","name":"Demo","files":[{"path":"SKILL.md","content":"範例"}],"access_grants":[],"meta":{"injected":true}}`
	const update = `{"id":"demo","name":"Demo","operations":[{"op":"put","path":"SKILL.md","content":"更新"}],"expected_version_id":"v1"}`
	for _, c := range []struct {
		method, path, body string
		ok                 bool
	}{
		{"POST", "/create", create, true}, {"POST", "/create", strings.Replace(create, "[]", "[{}]", 1), false},
		{"POST", "/create", strings.Replace(create, "SKILL.md", "x.py", 1), false},
		{"POST", "/create", strings.Replace(create, "範例", strings.Repeat("a", 32001), 1), false},
		{"POST", "/create", strings.Replace(create, `"name"`, `"id":"x","name"`, 1), false},
		{"POST", "/id/demo/update", update, true}, {"POST", "/id/other/update", update, false},
		{"POST", "/id/demo/update", strings.Replace(update, "put", "delete", 1), false},
		{"POST", "/id/demo/update", strings.Replace(update, "v1", "", 1), false},
		{"POST", "/id/demo/access/update", update, false}, {"POST", "/import", create, false},
		{"GET", "/id/demo/files/content", "", true}, {"GET", "/list", "", true},
		{"GET", "/export", "", false}, {"DELETE", "/id/demo/delete", "", true}, {"POST", "/id/demo/toggle", "", true},
	} {
		r := httptest.NewRequest(c.method, skillsPath+c.path, strings.NewReader(c.body))
		r.Header.Set("Content-Type", "application/json")
		if skillRequest(r, false) || skillRequest(r, true) != c.ok {
			t.Errorf("%s %s expected %v", c.method, c.path, c.ok)
		}
		if c.body == create && c.ok {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "injected") {
				t.Fatal("metadata forwarded")
			}
		}
	}
	for _, v := range []any{"demo", []any{"demo", "demo"}, []any{"../x"}, []any{false}, make([]any, 9)} {
		if _, ok := selectedSkills(v); ok {
			t.Fatal(v)
		}
	}
	if ids, ok := selectedSkills([]any{"demo-1", "demo_2"}); !ok || len(ids) != 2 {
		t.Fatal(ids)
	}
}

func TestMentionLimit(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e", "f", "g"}
	msg := []any{map[string]any{"role": "user", "content": "<$a|one> <$h> </h|duplicate>"}}
	if !validMentions(ids, msg, nil) {
		t.Fatal("duplicates across messages")
	}
	for _, content := range []string{"</i|extra>", "<$i>", "<$terminal:test|test>"} {
		if validMentions(ids, msg, map[string]any{"content": content}) {
			t.Fatal(content)
		}
	}
}
