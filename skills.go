package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const skillsPath = "/api/v1/skills"

var skillSlug = regexp.MustCompile(`^[a-z0-9_-]{1,128}$`)
var skillRead = regexp.MustCompile(`^/id/[a-z0-9_-]{1,128}(/files(/content)?|/history(/[a-zA-Z0-9_-]{1,128})?)?$`)
var skillWrite = regexp.MustCompile(`^/id/([a-z0-9_-]{1,128})/(update|toggle|delete)$`)

func reservedName(name string) bool {
	name = strings.TrimSpace(name)
	return name == policyName || name == nasPolicyName || name == soulPolicyName || strings.HasPrefix(name, "共用 ·") || strings.HasPrefix(name, "已下架 ·")
}

func skillPage(path string) bool {
	switch path {
	case "/workspace/skills", "/workspace/skills/", "/workspace/skills/create", "/workspace/skills/edit":
		return true
	}
	return false
}

// These native routes still run WebUI's owner and access-grant checks under
// the authenticated local user. Keep import, export, publishing and ACLs closed.
func skillRequest(r *http.Request, bound bool) bool {
	path := strings.TrimPrefix(r.URL.Path, skillsPath)
	if !bound || r.Header.Get("Content-Encoding") != "" {
		return false
	}
	if r.Method == "GET" {
		if strings.HasPrefix(path, "/id/"+sharedPrefix) {
			return sharedID.MatchString(strings.TrimPrefix(path, "/id/")) && r.URL.RawQuery == "" && !r.URL.ForceQuery
		}
		return path == "/" || path == "/list" || skillRead.MatchString(path)
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		return false
	}
	match := skillWrite.FindStringSubmatch(path)
	if match != nil && (match[2] == "delete" || match[2] == "toggle") {
		return !strings.HasPrefix(match[1], sharedPrefix) && r.ContentLength == 0 && ((r.Method == "DELETE" && match[2] == "delete") || (r.Method == "POST" && match[2] == "toggle"))
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != "POST" || kind != "application/json" || r.Body == nil || (path != "/create" && match == nil) {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 65537))
	r.Body.Close()
	var m map[string]any
	if err != nil || len(raw) > 65536 || !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &m) != nil {
		return false
	}
	id, _ := m["id"].(string)
	name, _ := m["name"].(string)
	if strings.HasPrefix(id, sharedPrefix) || reservedName(name) || !skillSlug.MatchString(id) || strings.TrimSpace(name) == "" || len(name) > 256 || match != nil && id != match[1] {
		return false
	}
	for k, v := range m {
		switch k {
		case "id", "name", "description", "commit_message", "expected_version_id":
			if _, ok := v.(string); !ok && v != nil {
				return false
			}
		case "is_active":
			if _, ok := v.(bool); !ok {
				return false
			}
		case "access_grants":
			if list, ok := v.([]any); v != nil && (!ok || len(list) != 0) {
				return false
			}
		case "meta":
			delete(m, k)
		case "files", "operations":
		default:
			return false
		}
	}
	key := "files"
	if match != nil {
		key = "operations"
		expected, _ := m["expected_version_id"].(string)
		if expected == "" || m["files"] != nil {
			return false
		}
	} else if m["operations"] != nil || m["expected_version_id"] != nil {
		return false
	}
	files, ok := m[key].([]any)
	if !ok || len(files) > 1 || match == nil && len(files) != 1 {
		return false
	}
	for _, v := range files {
		f, _ := v.(map[string]any)
		text, ok := f["content"].(string)
		if !ok || len(text) > 32000 || strings.ContainsRune(text, 0) || f["path"] != "SKILL.md" || f["encoding"] != nil {
			return false
		}
		if match != nil && f["op"] != "put" {
			return false
		}
		clean := map[string]any{"path": "SKILL.md", "content": text}
		if match != nil {
			clean["op"] = "put"
		}
		files[0] = clean
	}
	out, _ := json.Marshal(m)
	r.Body = io.NopCloser(bytes.NewReader(out))
	r.ContentLength = int64(len(out))
	r.Header.Set("Content-Length", strconv.Itoa(len(out)))
	return true
}

func selectedSkills(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	ids, ok := v.([]any)
	if !ok || len(ids) > 8 {
		return nil, false
	}
	seen := map[string]bool{}
	var result []string
	for _, value := range ids {
		id, _ := value.(string)
		if !skillSlug.MatchString(id) || id == policyID || id == nasPolicyID || id == soulPolicyID || seen[id] {
			return nil, false
		}
		seen[id] = true
		result = append(result, id)
	}
	return result, true
}

// WebUI also extracts skill IDs from current and prior user messages.
// Count the union with the picker, including its older labelled syntax.
var skillMention = regexp.MustCompile(`<(?:\$([^|>\s]+)(?:\|[^>]*)?|/([^|>\s]+)\|[^>]*)>`)

func validMentions(ids []string, messages []any, user any) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	check := func(v any) bool {
		text, _ := v.(string)
		for _, match := range skillMention.FindAllStringSubmatch(text, -1) {
			id := match[1] + match[2]
			seen[id] = true
			if !skillSlug.MatchString(id) || id == policyID || id == nasPolicyID || id == soulPolicyID || len(seen) > 8 {
				return false
			}
		}
		return true
	}
	for _, entry := range messages {
		m, _ := entry.(map[string]any)
		if m["role"] == "user" && !check(m["content"]) {
			return false
		}
	}
	m, _ := user.(map[string]any)
	return check(m["content"])
}
