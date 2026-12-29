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

const historyPath = "/api/v1/chats/"
const chatUUID = "[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"

var chatKey = regexp.MustCompile("^" + chatUUID + "$")

// The caller has already checked the Account grant and the pinned WebUI user.
// All upstream calls use that user's token, including for HHC administrators.
type historyAccess func(string) bool

func (g *accessGate) historyAccess(r *http.Request, v accessSession, id string) historyAccess {
	return func(chat string) bool {
		if id == "" || !chatKey.MatchString(chat) {
			return false
		}
		req, _ := http.NewRequestWithContext(r.Context(), "GET", webuiLocal+historyPath+chat, nil)
		req.Header.Set("Authorization", "Bearer "+v.localToken)
		req.Header.Set(trustedUser, v.user)
		req.Header.Set(trustedRole, "user")
		res, err := g.client.Do(req)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		var row struct {
			ID     string
			Owner  string  `json:"user_id"`
			Share  *string `json:"share_id"`
			Folder *string `json:"folder_id"`
		}
		return res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&row) == nil &&
			row.ID == chat && row.Owner == id && row.Share == nil && row.Folder == nil
	}
}

func historyRequest(r *http.Request, owns historyAccess, childAccess ...func(parent, child string) bool) bool {
	return historyWithFiles(r, owns, nil, childAccess...)
}
func historyWithFiles(r *http.Request, owns historyAccess, files *nativeFiles, childAccess ...func(parent, child string) bool) bool {
	if owns == nil || r.Header.Get("Content-Encoding") != "" {
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, historyPath)
	if r.Method == "GET" {
		switch path {
		case "", "list", "search", "pinned", "archived", "archived/count", "all/tags", "config":
			return true
		}
	}
	id, action, _ := strings.Cut(path, "/")
	if !chatKey.MatchString(id) {
		return false
	}
	if r.Method == "GET" {
		return (action == "" || action == "pinned" || action == "tags" || action == "search/snippet" || action == "view" || action == "children" && len(childAccess) == 1) && owns(id)
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		return false
	}
	if r.Method == "DELETE" {
		return action == "" && r.ContentLength == 0 && owns(id)
	}
	if r.Method != "POST" {
		return false
	}
	switch action {
	case "view":
		if !owns(id) {
			return false
		}
		if len(childAccess) == 1 {
			return privateChatView(r, func(child string) bool { return childAccess[0](id, child) })
		}
		return privateChatView(r)
	case "pin", "archive", "runs/cancel", "runs/resume":
		return r.ContentLength == 0 && owns(id)
	case "":
		// Never forward a generic chat update. Only rename or save checked file references.
		kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if kind != "application/json" || r.Body == nil {
			return false
		}
		limit := 2048
		if files != nil {
			limit = 1 << 20
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, int64(limit+1)))
		r.Body.Close()
		var body map[string]map[string]any
		if err != nil || len(raw) > limit || !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) ||
			json.Unmarshal(raw, &body) != nil || len(body) != 1 || len(body["chat"]) != 1 {
			return false
		}
		if list, ok := body["chat"]["files"].([]any); ok && files != nil {
			if !owns(id) {
				return false
			}
			refs, ok := files.references(list)
			if !ok {
				return false
			}
			body["chat"]["files"] = refs
			clean, _ := json.Marshal(body)
			r.Body = io.NopCloser(bytes.NewReader(clean))
			r.ContentLength = int64(len(clean))
			r.Header.Set("Content-Length", strconv.Itoa(len(clean)))
			return true
		}
		if len(raw) > 2048 {
			return false
		}
		title, _ := body["chat"]["title"].(string)
		title = strings.TrimSpace(title)
		if title == "" || len(title) > 512 || strings.ContainsAny(title, "\x00\r\n") {
			return false
		}
		clean, _ := json.Marshal(map[string]any{"chat": map[string]string{"title": title}})
		r.Body = io.NopCloser(bytes.NewReader(clean))
		r.ContentLength = int64(len(clean))
		r.Header.Set("Content-Length", strconv.Itoa(len(clean)))
		return owns(id)
	}
	return false
}

// Open WebUI validates the split tree and tab references. Restrict the
// capability to the main chat and the browser-only Python files panel, without
// machine, remote path or other chat tabs.
func privateChatView(r *http.Request, ownsChild ...historyAccess) bool {
	const limit = 1 << 20 // Open WebUI read_bounded_view
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 || r.Body == nil || r.ContentLength > limit {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	r.Body.Close()
	if err != nil || len(raw) > limit || !utf8.Valid(raw) || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return false
	}
	var form struct {
		State struct {
			SchemaVersion     int
			SelectedMachineID *string
			Panels            struct {
				Tabs                    []struct{ ID, Kind, Label, Href, ChatID, InitialDraft string }
				ActiveID, ActiveGroupID string
				History                 []string
				Groups, Layout          json.RawMessage
			}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&form) != nil || form.State.SchemaVersion != 1 || form.State.SelectedMachineID != nil {
		return false
	}
	tabs := form.State.Panels.Tabs
	limitTabs := 2
	if len(ownsChild) == 1 {
		limitTabs = 4
	}
	if tabs == nil || len(tabs) > limitTabs {
		return false
	}
	seen := map[string]bool{}
	children := map[string]bool{}
	for _, tab := range tabs {
		if tab.Kind == "chat" && tab.ID != "main-chat" {
			if len(ownsChild) != 1 || !strings.HasPrefix(tab.ID, "chat:") || !chatKey.MatchString(strings.TrimPrefix(tab.ID, "chat:")) ||
				!chatKey.MatchString(tab.ChatID) || tab.Href != "/c/"+tab.ChatID || tab.InitialDraft != "" ||
				strings.TrimSpace(tab.Label) == "" || len(tab.Label) > 128 || seen[tab.ID] || children[tab.ChatID] || !ownsChild[0](tab.ChatID) {
				return false
			}
			children[tab.ChatID], seen[tab.ID] = true, true
			continue
		}
		if seen[tab.Kind] || tab.Kind != "chat" && tab.Kind != "files" || tab.Href != "" || tab.ChatID != "" || tab.InitialDraft != "" ||
			tab.Kind == "files" && (!chatKey.MatchString(tab.ID) || strings.TrimSpace(tab.Label) == "" || len(tab.Label) > 128) {
			return false
		}
		seen[tab.Kind] = true
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return true
}

// Pinned WebUI creates the chat on the first turn. It reloads earlier turns
// from its own database. A browser can never supply a transcript to persist.
func savedTurn(m map[string]any, chat string, owns historyAccess) bool {
	user, _ := m["user_message"].(map[string]any)
	text, _ := user["content"].(string)
	uid, _ := user["id"].(string)
	response, _ := m["id"].(string)
	session, _ := m["session_id"].(string)
	parent, hasParent := m["parent_id"]
	if owns == nil || !hasParent || !engineID.MatchString(session) || !chatKey.MatchString(uid) || !chatKey.MatchString(response) || uid == response ||
		user["role"] != "user" || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) ||
		m["assistant_message_id"] != nil || m["regeneration_message_id"] != nil || m["folder_id"] != nil ||
		m["messages"] != nil || !utf8.ValidString(text) {
		return false
	}
	if ids, exists := m["message_ids"]; exists {
		items, _ := ids.([]any)
		if len(items) != 1 {
			return false
		}
		entry, _ := items[0].(map[string]any)
		if entry["message_id"] != response {
			return false
		}
	}
	if chat == "" {
		return m["chat_id"] == nil && parent == nil && user["parentId"] == nil
	}
	p, ok := parent.(string)
	return ok && chatKey.MatchString(p) && user["parentId"] == p && p != uid && p != response && chatKey.MatchString(chat) && owns(chat)
}
