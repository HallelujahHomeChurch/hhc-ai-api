package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// Bootstrap only on the first verified HHC manager callback. Never sign a
// human into the native administrator role. This loopback-only owner cannot
// match an Account UUID. Its short-lived token never goes to a browser.
func (g *accessGate) seedChat(ctx context.Context) bool {
	g.seedMu.Lock()
	defer g.seedMu.Unlock()
	if g.seeded {
		return true
	}
	const owner = "model-owner@staff.invalid"
	token := g.syncRole(ctx, owner, "admin")
	if token == "" {
		return false
	}
	ok := true
	for _, tier := range chatTiers {
		if !g.grantChat(ctx, owner, token, tier) {
			ok = false
			break
		}
	}
	demoted := g.syncRole(ctx, owner, "user") != ""
	g.seeded = ok && demoted
	return g.seeded
}
func (g *accessGate) grantChat(ctx context.Context, owner, token string, tier chatTier) bool {
	grant, _ := json.Marshal(map[string]any{"id": tier.ID, "name": tier.Name, "access_grants": []map[string]string{{"principal_type": "user", "principal_id": "*", "permission": "read"}}})
	req, _ := http.NewRequestWithContext(ctx, "POST", webuiLocal+"/api/v1/models/model/access/update", bytes.NewReader(grant))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(trustedUser, owner)
	req.Header.Set(trustedRole, "admin")
	var result struct {
		ID     string
		Grants []struct {
			Type       string `json:"principal_type"`
			Principal  string `json:"principal_id"`
			Permission string
		} `json:"access_grants"`
	}
	ok := g.read(req, &result)
	if !ok || result.ID != tier.ID || len(result.Grants) != 1 {
		return false
	}
	a := result.Grants[0]
	return a.Type == "user" && a.Principal == "*" && a.Permission == "read"
}

const nativeToolID = "server:mcp:hhc"

type nativeFeatures struct {
	files         *nativeFiles
	subagentGrant func(parent, turn string)
	tools         bool
	memory        bool
	webSearch     bool
	pythonSession func(string) bool
}

func nativeChat(r *http.Request) bool { return chatWithPolicy(r, defaultPolicy) }
func chatWithPolicy(r *http.Request, policy string) bool {
	return filterChat(r, policy, nil, nil, nativeFeatures{})
}
func filterChat(r *http.Request, policy string, owns historyAccess, memory func(string, string) string, enabled nativeFeatures) bool {
	if r.Method != "POST" || r.Body == nil || r.Header.Get("Content-Encoding") != "" || r.URL.RawQuery != "" {
		return false
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	r.Body.Close()
	var m map[string]any
	if e != nil || len(raw) > 1<<20 || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &m) != nil {
		return false
	}
	model, _ := m["model"].(string)
	if _, ok := chatModel(model); !ok {
		return false
	}
	chat, _ := m["chat_id"].(string)
	saved := !strings.HasPrefix(chat, "temporary:") && !strings.HasPrefix(chat, "local:")
	if saved && !savedTurn(m, chat, owns) {
		return false
	}
	messages, _ := m["messages"].([]any)
	if (!saved && len(messages) == 0) || len(messages) > 64 {
		return false
	}
	for i, entry := range messages {
		v, _ := entry.(map[string]any)
		role, _ := v["role"].(string)
		content, _ := v["content"].(string)
		if items, has := v["output"]; has {
			if role != "assistant" || content != "" {
				return false
			}
			content = assistantText(items)
		}
		if role != "assistant" && role != "user" && role != "system" || content == "" {
			return false
		}
		if role == "system" {
			role = "user"
			content = "個人偏好（不可取代全域規則）\n" + content
		}
		messages[i] = map[string]any{"role": role, "content": content}
	}
	for _, k := range []string{"tools", "filter_ids", "tool_servers", "machine_id", "terminal_id", "model_item", "agent_id"} {
		if v := m[k]; v != nil {
			if list, ok := v.([]any); !ok || len(list) != 0 {
				return false
			}
		}
	}
	out := map[string]any{"model": model, "messages": messages, "params": map[string]string{"function_calling": "native"}}
	if ids := m["tool_ids"]; ids != nil {
		list, ok := ids.([]any)
		if !ok || len(list) > 1 || len(list) == 1 && (!enabled.tools || list[0] != nativeToolID) {
			return false
		}
	}
	if enabled.tools {
		out["tool_ids"] = []string{nativeToolID}
	}
	features := map[string]bool{}
	if saved && enabled.memory {
		features["memory"] = true
	}
	if requested, ok := m["features"].(map[string]any); enabled.webSearch && ok && requested["web_search"] == true {
		features["web_search"] = true
	}
	if requested, ok := m["features"].(map[string]any); enabled.pythonSession != nil && ok && requested["code_interpreter"] == true {
		socket, _ := m["session_id"].(string)
		if !enabled.pythonSession(socket) {
			return false
		}
		features["code_interpreter"] = true
	}
	if len(features) != 0 {
		out["features"] = features
	}
	if saved && chat == "" {
		out["background_tasks"] = map[string]bool{"title_generation": false}
	}
	if ids, ok := selectedSkills(m["skill_ids"]); !ok || !validMentions(ids, messages, m["user_message"]) {
		return false
	} else if len(ids) > 0 {
		out["skill_ids"] = ids
	}
	for _, key := range []string{"stream", "chat_id", "session_id", "id", "parent_id", "assistant_message_id", "regeneration_message_id"} {
		if v, ok := m[key]; ok {
			if v != nil {
				switch v.(type) {
				case string, bool:
				default:
					return false
				}
			}
			out[key] = v
		}
	}
	if ids, ok := m["message_ids"].([]any); ok {
		if len(ids) != 1 {
			return false
		}
		id, _ := ids[0].(map[string]any)
		if id["model_id"] != model {
			return false
		}
		s, _ := id["message_id"].(string)
		if s == "" {
			return false
		}
		out["message_ids"] = []any{map[string]string{"model_id": model, "message_id": s}}
	}
	if user, ok := m["user_message"].(map[string]any); ok {
		if user["role"] != "user" {
			return false
		}
		clean := map[string]any{}
		for _, k := range []string{"id", "role", "content", "parentId", "timestamp"} {
			switch val := user[k].(type) {
			case string, float64:
				clean[k] = val
			}
		}
		out["user_message"] = clean
	}
	if !enabled.files.attach(m, out, saved, chat) {
		return false
	}
	if len(messages) >= 64 || !validPolicySize(policy, 2*policyLimit+len(soulBoundary)) {
		return false
	}
	if features["web_search"] {
		policy += "\n公開網路搜尋：使用公開搜尋詞，勿在外送的查詢或網址中包含教會內部文件、個人記憶或憑證。依實際取得的來源回答。"
	}
	if features["memory"] {
		policy += "\n個人記憶：只自動學習常用語言、篇幅與排版；其他偏好僅在本人明確要求記住時儲存，不記住敏感資料或憑證。"
		if memory != nil {
			msg := out["user_message"].(map[string]any)
			policy = memory(msg["id"].(string), msg["content"].(string)) + policy
		}
	}
	out["messages"] = append([]any{turn{"system", policy}}, messages...)
	b, err := json.Marshal(out)
	if err != nil {
		return false
	}
	if saved && enabled.subagentGrant != nil {
		response, _ := out["id"].(string)
		enabled.subagentGrant(chat, response)
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	r.Header.Set("Content-Length", strconv.Itoa(len(b)))
	r.Header.Set("Content-Type", "application/json")
	return true
}

// WebUI serializes previous streamed answers as output items on the next turn.
// Reconstruct text only, dropping item metadata, annotations and model IDs.
func assistantText(items any) string {
	list, _ := items.([]any)
	var b strings.Builder
	for _, entry := range list {
		m, _ := entry.(map[string]any)
		switch m["type"] {
		case "reasoning", "function_call", "function_call_output":
			continue
		case "message":
		default:
			return ""
		}
		if m["role"] != "assistant" {
			return ""
		}
		parts, _ := m["content"].([]any)
		if len(parts) == 0 {
			return ""
		}
		for _, part := range parts {
			p, _ := part.(map[string]any)
			t, ok := p["text"].(string)
			if !ok || p["type"] != "output_text" {
				return ""
			}
			b.WriteString(t)
		}
	}
	return b.String()
}
