package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const nativeMemoryPath = "/api/v1/memories"
const legacyMemoryPath = "hhc/legacy-preferences"
const nativeMemoryContentLimit = 8000

func isNativeMemoryPath(r *http.Request) bool {
	if r.URL.Path == settingsPath+"/update" {
		return r.Method == http.MethodPost
	}
	if !strings.HasPrefix(r.URL.Path, nativeMemoryPath+"/") {
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, nativeMemoryPath+"/")
	switch r.Method {
	case http.MethodGet:
		return path == ""
	case http.MethodPost:
		return path == "add" || strings.HasSuffix(path, "/update") && chatKey.MatchString(strings.TrimSuffix(path, "/update"))
	case http.MethodDelete:
		return path == "delete/user" || chatKey.MatchString(path)
	}
	return false
}

func nativeMemoryJSON(r *http.Request, limit int) (map[string]json.RawMessage, bool) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Header.Get("Content-Encoding") != "" || len(r.Header.Values("Content-Type")) != 1 || kind != "application/json" || r.Body == nil || r.ContentLength > int64(limit) {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	r.Body.Close()
	var fields map[string]json.RawMessage
	ok := err == nil && len(raw) <= limit && utf8.Valid(raw) && unique(json.NewDecoder(bytes.NewReader(raw)), 0) && json.Unmarshal(raw, &fields) == nil && fields != nil
	return fields, ok
}

func memoryString(raw json.RawMessage) (string, bool) {
	var text string
	ok := string(raw) != "null" && json.Unmarshal(raw, &text) == nil && !strings.ContainsRune(text, 0)
	return text, ok
}

func validNativeMemoryLabel(path string) bool {
	if len(path) > 256 || strings.ContainsFunc(path, unicode.IsControl) {
		return false
	}
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' }) {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// Only the pinned client's account-level memory operations pass through the
// gateway. The native user token supplies ownership to Open WebUI.
func nativeMemoryRequest(r *http.Request) bool {
	if !isNativeMemoryPath(r) || r.URL.Path == settingsPath+"/update" ||
		r.URL.RawQuery != "" || r.Header.Get("Content-Encoding") != "" {
		return false
	}
	if r.Method == http.MethodGet {
		// The native client's empty URLSearchParams leaves a trailing '?'.
		r.URL.ForceQuery = false
		return r.ContentLength == 0
	}
	if r.URL.ForceQuery {
		return false
	}
	if r.Method == http.MethodDelete {
		return r.ContentLength == 0
	}
	fields, ok := nativeMemoryJSON(r, 65536)
	if !ok {
		return false
	}
	add := r.URL.Path == nativeMemoryPath+"/add"
	body := map[string]string{}
	for key, value := range fields {
		switch key {
		case "folder_id":
			if !add || string(value) != "null" {
				return false
			}
			continue
		case "content":
			text, ok := memoryString(value)
			if !ok || strings.TrimSpace(text) == "" || len(text) > nativeMemoryContentLimit {
				return false
			}
			body[key] = text
		case "type":
			text, ok := memoryString(value)
			if !ok || text != "user" && text != "context" {
				return false
			}
			body[key] = text
		case "path":
			text, ok := memoryString(value)
			if !ok || !validNativeMemoryLabel(text) {
				return false
			}
			body[key] = text
		default:
			return false
		}
	}
	if len(body) == 0 || add && body["content"] == "" {
		return false
	}
	raw, _ := json.Marshal(body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	r.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	return true
}

func (g *accessGate) nativeMemoryCall(ctx context.Context, v accessSession, method, path string, body any, result any) bool {
	if g.client == nil || v.user == "" || v.localToken == "" {
		return false
	}
	var input io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return false
		}
		input = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, webuiLocal+path, input)
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(trustedUser, v.user)
	req.Header.Set(trustedRole, "user")
	req.Header.Set("Authorization", "Bearer "+v.localToken)
	if method != http.MethodPost || !strings.HasPrefix(path, nativeMemoryPath+"/") {
		return g.read(req, result)
	}

	// Native memory writes wait for embedding after committing the SQL row.
	// Keep the short Account/settings timeout on every other request.
	client := *g.client
	client.Timeout = 45 * time.Second
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	return response.StatusCode == http.StatusOK && err == nil && len(raw) <= 65536 && json.Unmarshal(raw, result) == nil
}

type nativeMemorySettingsDocument struct {
	UI map[string]json.RawMessage `json:"ui"`
}

func (d nativeMemorySettingsDocument) enabled() (bool, bool) {
	raw, present := d.UI["memory"]
	if !present {
		return true, true
	}
	var enabled bool
	ok := string(raw) != "null" && json.Unmarshal(raw, &enabled) == nil
	return enabled, ok
}

func (g *accessGate) nativeMemoryEnabled(ctx context.Context, v accessSession) bool {
	// A new WebUI user has null raw settings until their first change.
	var data nativeMemorySettingsDocument
	if !g.nativeMemoryCall(ctx, v, http.MethodGet, settingsPath+"?raw=true", nil, &data) {
		return false
	}
	enabled, valid := data.enabled()
	return valid && enabled
}

type nativeMemoryRecord struct {
	ID      string
	UserID  string `json:"user_id"`
	Type    string
	Path    *string
	Folder  *string `json:"folder_id"`
	Content string
}

func legacyMemoryContent(p personalMemory) string {
	var lines []string
	for _, preference := range []struct{ label, value string }{
		{"常用語言", p.Habits.Language.Value},
		{"偏好篇幅", p.Habits.Length.Value},
		{"偏好格式", p.Habits.Format.Value},
		{"其他偏好", strings.TrimSpace(p.Text)},
	} {
		if preference.value != "" {
			lines = append(lines, preference.label+"："+preference.value)
		}
	}
	return strings.Join(lines, "\n")
}

// A native add can commit the row before embedding fails. On retry, refresh
// an exact matching row instead of inserting another. Verify the response
// and account-level listing before withdrawing the legacy preferences.
func (g *accessGate) migrateLegacyMemory(r *http.Request, v accessSession, content string) bool {
	if content == "" {
		return true
	}
	ctx := r.Context()
	localID, ok := g.localUser(ctx, v)
	if !ok || localID == "" {
		return false
	}
	matches := func(row nativeMemoryRecord) bool {
		return row.UserID == localID && row.Folder == nil && chatKey.MatchString(row.ID) &&
			row.Path != nil && *row.Path == legacyMemoryPath && row.Type == "user" && row.Content == content
	}
	var records []nativeMemoryRecord
	if !g.nativeMemoryCall(ctx, v, http.MethodGet, nativeMemoryPath+"/", nil, &records) {
		return false
	}
	path := nativeMemoryPath + "/add"
	var existing string
	for _, row := range records {
		if row.UserID != localID || row.Folder != nil {
			return false
		}
		if row.Path == nil || *row.Path != legacyMemoryPath {
			continue
		}
		if existing != "" || !matches(row) {
			return false
		}
		existing = row.ID
		path = nativeMemoryPath + "/" + row.ID + "/update"
	}
	if g.session(r, false) != v {
		return false
	}
	var migrated nativeMemoryRecord
	body := map[string]string{"content": content, "type": "user", "path": legacyMemoryPath}
	if !g.nativeMemoryCall(ctx, v, http.MethodPost, path, body, &migrated) ||
		!matches(migrated) || existing != "" && migrated.ID != existing {
		return false
	}
	records = nil
	if !g.nativeMemoryCall(ctx, v, http.MethodGet, nativeMemoryPath+"/", nil, &records) {
		return false
	}
	found := 0
	for _, row := range records {
		if row.UserID != localID || row.Folder != nil {
			return false
		}
		if row.Path != nil && *row.Path == legacyMemoryPath {
			if row.ID != migrated.ID || !matches(row) {
				return false
			}
			found++
		}
	}
	return found == 1
}

func (g *accessGate) nativeMemorySettingsUpdate(w http.ResponseWriter, r *http.Request, v accessSession) {
	if r.Method != http.MethodPost || r.URL.Path != settingsPath+"/update" || r.URL.RawQuery != "" ||
		r.URL.ForceQuery || v.user == "" || v.localToken == "" || len(r.CookiesNamed(sid)) != 1 || g.session(r, false) != v {
		denyUI(w)
		return
	}
	fields, ok := nativeMemoryJSON(r, 65536)
	var ui map[string]json.RawMessage
	if !ok || json.Unmarshal(fields["ui"], &ui) != nil || ui == nil {
		http.Error(w, "invalid user settings", http.StatusBadRequest)
		return
	}
	settings := map[string]any{}
	var enabled bool
	memory, hasMemory := ui["memory"]
	if hasMemory {
		if string(memory) == "null" || json.Unmarshal(memory, &enabled) != nil {
			http.Error(w, "invalid memory setting", http.StatusBadRequest)
			return
		}
		settings["memory"] = enabled
	}
	if raw, present := ui["largeTextAsFile"]; present {
		var value bool
		if string(raw) == "null" || json.Unmarshal(raw, &value) != nil {
			http.Error(w, "invalid file setting", http.StatusBadRequest)
			return
		}
		settings["largeTextAsFile"] = value
	}
	if raw, present := ui["webSearch"]; present {
		var value string
		if string(raw) == "null" {
			settings["webSearch"] = nil
		} else if json.Unmarshal(raw, &value) == nil && value == "always" {
			settings["webSearch"] = value
		} else {
			http.Error(w, "invalid web search setting", http.StatusBadRequest)
			return
		}
	}
	if len(settings) == 0 {
		http.Error(w, "invalid user settings", http.StatusBadRequest)
		return
	}
	defer g.lockMemory(v)()
	var encrypted []byte
	if hasMemory && enabled && g.desk != nil {
		p, ok := g.memorySettings(r.Context(), v, nil)
		if !ok {
			http.Error(w, "memory unavailable", http.StatusServiceUnavailable)
			return
		}
		if !p.Migrated {
			if p.Enabled && !g.migrateLegacyMemory(r, v, legacyMemoryContent(p)) {
				http.Error(w, "memory migration unavailable", http.StatusServiceUnavailable)
				return
			}
			p.Enabled = false
			p.Migrated = true
			p.Version = opaque()
			raw, _ := json.Marshal(p)
			encrypted = g.desk.aead("memory:v1:"+v.user).Seal(nil, nil, raw, []byte(memoryKey))
			settings[memoryKey] = encrypted
		}
	}
	if g.session(r, false) != v {
		denyUI(w)
		return
	}
	var data nativeMemorySettingsDocument
	if !g.nativeMemoryCall(r.Context(), v, http.MethodPost, settingsPath+"/update", map[string]any{"ui": settings}, &data) {
		http.Error(w, "memory unavailable", http.StatusServiceUnavailable)
		return
	}
	actual, valid := data.enabled()
	var stored []byte
	if hasMemory && (!valid || actual != enabled || data.UI["memory"] == nil) ||
		len(encrypted) != 0 && (json.Unmarshal(data.UI[memoryKey], &stored) != nil || !bytes.Equal(encrypted, stored)) {
		http.Error(w, "memory unavailable", http.StatusServiceUnavailable)
		return
	}
	for _, key := range []string{"largeTextAsFile", "webSearch"} {
		if requested, present := settings[key]; present {
			expected, _ := json.Marshal(requested)
			if !bytes.Equal(expected, data.UI[key]) && !(requested == nil && data.UI[key] == nil) {
				http.Error(w, "user settings unavailable", http.StatusServiceUnavailable)
				return
			}
		}
	}
	if hasMemory && (!enabled || len(encrypted) != 0) {
		g.revokeMemoryTickets(v.user)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}
