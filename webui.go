package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"time"
	"unicode/utf8"
)

const uiBase = "/priv/v1/webui"
const alias = "hhc-chat"

// Only translate plain chat. Never pass through tools, routing options,
// metadata, or the arbitrary URLs accepted by broader compatible APIs.
func chatRequest(raw []byte, limit int64) ([]byte, bool, chatTier) {
	var v struct {
		PNG      string `json:"document_png"`
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Stream  bool `json:"stream"`
		Options *struct {
			Usage bool `json:"include_usage"`
		} `json:"stream_options"`
		Max           int64 `json:"max_tokens"`
		MaxCompletion int64 `json:"max_completion_tokens"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !utf8.Valid(raw) || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || d.Decode(&v) != nil || len(v.Messages) < 1 || len(v.Messages) > 64 || v.Max < 0 || v.MaxCompletion < 0 || v.Max*v.MaxCompletion != 0 || v.Max > limit || v.MaxCompletion > limit {
		return nil, false, chatTier{}
	}
	tier, ok := chatModel(v.Model)
	if !ok {
		return nil, false, chatTier{}
	}
	// Pinned Open WebUI rewrites a leading system message for GPT model IDs.
	// Only reverse this on the private hop. Browsers cannot provide developer.
	if tier.ID != alias && v.Messages[0].Role == "developer" {
		v.Messages[0].Role = "system"
	}
	for _, m := range v.Messages {
		if m.Content == "" || (m.Role != "system" && m.Role != "user" && m.Role != "assistant") {
			return nil, false, chatTier{}
		}
	}
	if n := max(v.Max, v.MaxCompletion); n > 0 {
		limit = n
	}
	var input any = v.Messages
	if v.PNG != "" {
		raw, e := base64.StdEncoding.Strict().DecodeString(v.PNG)
		if e != nil || len(raw) > 700000 || v.Messages[len(v.Messages)-1].Role != "user" {
			return nil, false, chatTier{}
		}
		cfg, e := png.DecodeConfig(bytes.NewReader(raw))
		if e != nil || cfg.Width > 768 || cfg.Height > 768 {
			return nil, false, chatTier{}
		}
		var items []any
		for i, m := range v.Messages {
			if i < len(v.Messages)-1 {
				items = append(items, m)
				continue
			}
			items = append(items, map[string]any{"role": "user", "content": []any{map[string]string{"type": "input_text", "text": m.Content}, map[string]string{"type": "input_image", "image_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)}}})
		}
		input = items
	}
	b, _ := json.Marshal(map[string]any{"store": false, "max_output_tokens": limit, "input": input})
	return b, v.Stream, tier
}

// Buffer until the ledger settles. Never emit partial provider output before
// quota and response checks have completed.
func writeChat(w http.ResponseWriter, raw []byte, id, model string, stream bool, in, out int64) {
	var res struct {
		Status string
		Output []struct {
			Type, Role string
			Content    []struct{ Type, Text string }
		}
	}
	if json.Unmarshal(raw, &res) != nil || res.Status != "completed" {
		reject(w, 502)
		return
	}
	text := ""
	for _, o := range res.Output {
		if o.Type == "message" && o.Role == "assistant" {
			for _, b := range o.Content {
				if b.Type == "output_text" {
					text += b.Text
				}
			}
		}
	}
	if text == "" {
		reject(w, 502)
		return
	}
	msg := map[string]string{"role": "assistant", "content": text}
	usage := map[string]int64{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
	result := map[string]any{"id": "chatcmpl-" + id, "created": time.Now().Unix(), "model": model, "object": "chat.completion", "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": "stop"}}, "usage": usage}
	if !stream {
		json.NewEncoder(w).Encode(result)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	result["object"] = "chat.completion.chunk"
	delete(result, "usage")
	for i, delta := range []map[string]string{msg, {}} {
		var finish any
		if i > 0 {
			finish = "stop"
			result["usage"] = usage
		}
		result["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
		b, _ := json.Marshal(result)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}
