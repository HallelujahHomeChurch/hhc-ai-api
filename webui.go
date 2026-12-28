package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"regexp"
	"time"
	"unicode/utf8"
)

const uiBase = "/priv/v1/webui"
const alias = "hhc-chat"

const maxChatTools = 128

var chatFunctionName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var chatCallID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type chatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
type chatToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}
type chatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Name       string          `json:"name"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []chatToolCall  `json:"tool_calls"`
}

func strictChatDecode(raw []byte, value any) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(value) == nil
}

func chatTextContent(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, true
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if !strictChatDecode(raw, &blocks) || len(blocks) == 0 || len(blocks) > 64 {
		return "", false
	}
	var b bytes.Buffer
	for _, part := range blocks {
		if part.Type != "text" {
			return "", false
		}
		b.WriteString(part.Text)
	}
	return b.String(), true
}

func functionArguments(raw string) bool {
	var obj map[string]json.RawMessage
	return len(raw) <= 64<<10 && strictChatDecode([]byte(raw), &obj) && obj != nil
}

func translateToolDefinitions(raw json.RawMessage) ([]any, map[string]bool, bool) {
	names := map[string]bool{}
	if len(raw) == 0 {
		return nil, names, true
	}
	var tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Strict      *bool           `json:"strict"`
		} `json:"function"`
	}
	if !strictChatDecode(raw, &tools) || tools == nil || len(tools) > maxChatTools {
		return nil, nil, false
	}
	result := make([]any, 0, len(tools))
	for _, t := range tools {
		f := t.Function
		if t.Type != "function" || !chatFunctionName.MatchString(f.Name) || names[f.Name] || len(f.Description) > 32<<10 {
			return nil, nil, false
		}
		params := f.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		var schema map[string]json.RawMessage
		if len(params) > 64<<10 || !strictChatDecode(params, &schema) || schema == nil {
			return nil, nil, false
		}
		names[f.Name] = true
		fn := map[string]any{"type": "function", "name": f.Name, "parameters": params, "strict": f.Strict != nil && *f.Strict}
		if f.Description != "" {
			fn["description"] = f.Description
		}
		result = append(result, fn)
	}
	return result, names, true
}

func translateToolChoice(raw json.RawMessage, names map[string]bool) (any, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var choice string
	if json.Unmarshal(raw, &choice) == nil {
		switch choice {
		case "none":
			if len(names) == 0 {
				return nil, true
			}
			return choice, true
		case "auto", "required":
			return choice, len(names) != 0
		default:
			return nil, false
		}
	}
	var target struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if !strictChatDecode(raw, &target) || target.Type != "function" || !names[target.Function.Name] {
		return nil, false
	}
	return map[string]string{"type": "function", "name": target.Function.Name}, true
}

// Translate the native caller's tool loop. Provider-side tools and arbitrary
// upstream URLs remain outside this contract; the model only requests functions.
func chatRequest(raw []byte, limit int64) ([]byte, bool, chatTier) {
	return chatPayload(raw, limit, false)
}
func chatPayload(raw []byte, limit int64, dispatch bool) ([]byte, bool, chatTier) {
	var v struct {
		PNG      string        `json:"document_png"`
		Model    string        `json:"model"`
		Messages []chatMessage `json:"messages"`
		Stream   bool          `json:"stream"`
		Options  *struct {
			Usage bool `json:"include_usage"`
		} `json:"stream_options"`
		Max               int64           `json:"max_tokens"`
		MaxCompletion     int64           `json:"max_completion_tokens"`
		Tools             json.RawMessage `json:"tools"`
		ToolChoice        json.RawMessage `json:"tool_choice"`
		ParallelToolCalls json.RawMessage `json:"parallel_tool_calls"`
	}
	if !strictChatDecode(raw, &v) || len(v.Messages) < 1 || len(v.Messages) > 64 || v.Max < 0 || v.MaxCompletion < 0 || v.Max != 0 && v.MaxCompletion != 0 || v.Max > limit || v.MaxCompletion > limit {
		return nil, false, chatTier{}
	}
	tier, ok := chatModel(v.Model)
	if !ok {
		return nil, false, chatTier{}
	}
	if dispatch && (len(v.Tools) != 0 || len(v.ToolChoice) != 0 || len(v.ParallelToolCalls) != 0) {
		return nil, false, chatTier{}
	}
	tools, names, ok := translateToolDefinitions(v.Tools)
	if !ok {
		return nil, false, chatTier{}
	}
	choice, ok := translateToolChoice(v.ToolChoice, names)
	if !ok {
		return nil, false, chatTier{}
	}
	var parallel *bool
	if len(v.ParallelToolCalls) != 0 && (!strictChatDecode(v.ParallelToolCalls, &parallel) || parallel == nil) {
		return nil, false, chatTier{}
	}
	// Pinned Open WebUI rewrites a leading system message for GPT model IDs.
	// Only reverse this on the private hop. Browsers cannot provide developer.
	if tier.ID != alias && v.Messages[0].Role == "developer" {
		v.Messages[0].Role = "system"
	}
	items := make([]any, 0, len(v.Messages))
	pending := map[string]string{}
	seen := map[string]bool{}
	for _, m := range v.Messages {
		text, ok := chatTextContent(m.Content)
		if !ok {
			return nil, false, chatTier{}
		}
		switch m.Role {
		case "system", "user", "assistant":
			if len(pending) != 0 || m.ToolCallID != "" || m.Name != "" || len(m.ToolCalls) > maxChatTools || (m.Role != "assistant" && len(m.ToolCalls) != 0) || (dispatch && len(m.ToolCalls) != 0) || (text == "" && len(m.ToolCalls) == 0) {
				return nil, false, chatTier{}
			}
			if text != "" {
				items = append(items, map[string]string{"role": m.Role, "content": text})
			}
			for _, c := range m.ToolCalls {
				if c.Type != "function" || seen[c.ID] || !chatCallID.MatchString(c.ID) || !chatFunctionName.MatchString(c.Function.Name) || !functionArguments(c.Function.Arguments) {
					return nil, false, chatTier{}
				}
				seen[c.ID], pending[c.ID] = true, c.Function.Name
				items = append(items, map[string]string{"type": "function_call", "call_id": c.ID, "name": c.Function.Name, "arguments": c.Function.Arguments})
			}
		case "tool":
			name, ok := pending[m.ToolCallID]
			if dispatch || !ok || len(m.ToolCalls) != 0 || m.Name != "" && m.Name != name || len(m.Content) == 0 || string(m.Content) == "null" {
				return nil, false, chatTier{}
			}
			delete(pending, m.ToolCallID)
			items = append(items, map[string]string{"type": "function_call_output", "call_id": m.ToolCallID, "output": text})
		default:
			return nil, false, chatTier{}
		}
		if len(items) > 512 {
			return nil, false, chatTier{}
		}
	}
	if len(pending) != 0 {
		return nil, false, chatTier{}
	}
	if n := max(v.Max, v.MaxCompletion); n > 0 {
		limit = n
	}
	if v.PNG != "" {
		raw, e := base64.StdEncoding.Strict().DecodeString(v.PNG)
		if e != nil || len(raw) > 700000 || v.Messages[len(v.Messages)-1].Role != "user" || len(tools) != 0 || len(seen) != 0 {
			return nil, false, chatTier{}
		}
		cfg, e := png.DecodeConfig(bytes.NewReader(raw))
		if e != nil || cfg.Width > 768 || cfg.Height > 768 {
			return nil, false, chatTier{}
		}
		last := items[len(items)-1].(map[string]string)
		items[len(items)-1] = map[string]any{"role": "user", "content": []any{map[string]string{"type": "input_text", "text": last["content"]}, map[string]string{"type": "input_image", "image_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)}}}
	}
	payload := map[string]any{"store": false, "max_output_tokens": limit, "input": items}
	if len(tools) != 0 {
		payload["tools"] = tools
		if choice != nil {
			payload["tool_choice"] = choice
		}
		if parallel != nil {
			payload["parallel_tool_calls"] = *parallel
		}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, false, chatTier{}
	}
	return b, v.Stream, tier
}

// Buffer until the ledger settles. Never emit partial provider output before
// quota and response checks have completed.
func writeChat(w http.ResponseWriter, raw []byte, id, model string, stream bool, in, out int64, request map[string]any) {
	var res struct {
		Status string
		Output []struct {
			Type, Role, Status, Name, Arguments string
			CallID                              string `json:"call_id"`
			Content                             []struct{ Type, Text string }
		}
	}
	if !utf8.Valid(raw) || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &res) != nil || res.Status != "completed" {
		reject(w, 502)
		return
	}
	names := map[string]bool{}
	if tools, ok := request["tools"].([]any); ok {
		for _, entry := range tools {
			t, _ := entry.(map[string]any)
			name, _ := t["name"].(string)
			names[name] = true
		}
	}
	seen := map[string]bool{}
	if items, ok := request["input"].([]any); ok {
		for _, entry := range items {
			item, _ := entry.(map[string]any)
			if item["type"] == "function_call" {
				callID, _ := item["call_id"].(string)
				seen[callID] = true
			}
		}
	}
	var text bytes.Buffer
	calls := []chatToolCall{}
	choice, _ := request["tool_choice"].(map[string]any)
	for _, o := range res.Output {
		switch o.Type {
		case "reasoning":
		case "message":
			if o.Role != "assistant" {
				reject(w, 502)
				return
			}
			for _, b := range o.Content {
				if b.Type == "output_text" {
					text.WriteString(b.Text)
				}
			}
		case "function_call":
			if len(calls) >= maxChatTools || seen[o.CallID] || !chatCallID.MatchString(o.CallID) || !names[o.Name] || request["tool_choice"] == "none" || choice != nil && choice["name"] != o.Name || request["parallel_tool_calls"] == false && len(calls) > 0 || o.Status != "" && o.Status != "completed" || !functionArguments(o.Arguments) {
				reject(w, 502)
				return
			}
			seen[o.CallID] = true
			calls = append(calls, chatToolCall{ID: o.CallID, Type: "function", Function: chatFunction{Name: o.Name, Arguments: o.Arguments}})
		default:
			reject(w, 502)
			return
		}
	}
	if text.Len() == 0 && len(calls) == 0 {
		reject(w, 502)
		return
	}
	msg := map[string]any{"role": "assistant", "content": text.String()}
	reason := "stop"
	if len(calls) > 0 {
		msg["tool_calls"] = calls
		if text.Len() == 0 {
			msg["content"] = nil
		}
		reason = "tool_calls"
	}
	usage := map[string]int64{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
	result := map[string]any{"id": "chatcmpl-" + id, "created": time.Now().Unix(), "model": model, "object": "chat.completion", "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": reason}}, "usage": usage}
	if !stream {
		json.NewEncoder(w).Encode(result)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	result["object"] = "chat.completion.chunk"
	delete(result, "usage")
	delta := map[string]any{"role": "assistant"}
	if text.Len() != 0 {
		delta["content"] = text.String()
	}
	if len(calls) > 0 {
		streamCalls := make([]map[string]any, 0, len(calls))
		for i, c := range calls {
			streamCalls = append(streamCalls, map[string]any{"index": i, "id": c.ID, "type": c.Type, "function": c.Function})
		}
		delta["tool_calls"] = streamCalls
	}
	for i, d := range []map[string]any{delta, {}} {
		var finish any
		if i > 0 {
			finish = reason
			result["usage"] = usage
		}
		result["choices"] = []any{map[string]any{"index": 0, "delta": d, "finish_reason": finish}}
		b, _ := json.Marshal(result)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}
