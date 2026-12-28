package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"strings"
)

// Reject ambiguous objects at the wire boundary before decoding or re-encoding them.
func unique(d *json.Decoder, depth int) bool {
	if depth > 64 {
		return false
	}
	tok, err := d.Token()
	if err != nil {
		return false
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for d.More() {
		if tok == json.Delim('{') {
			k, e := d.Token()
			name, ok := k.(string)
			if e != nil || !ok || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !unique(d, depth+1) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

var allowed = map[string]bool{"model": true, "store": true, "background": true, "input": true, "instructions": true, "text": true, "reasoning": true, "max_output_tokens": true, "stream": true}

func inputAllowed(input any, work string) bool {
	if s, ok := input.(string); ok {
		return s != ""
	}
	items, ok := input.([]any)
	if !ok || len(items) == 0 || len(items) > 512 {
		return false
	}
	images := 0
	for _, entry := range items {
		item, ok := entry.(map[string]any)
		if !ok {
			return false
		}
		switch item["type"] {
		case "function_call", "function_call_output":
			if work != "line" && work != "webui" {
				return false
			}
			if item["type"] == "function_call_output" {
				if _, ok := item["output"].(string); !ok {
					return false
				}
			}
			continue
		case nil, "message":
		default:
			return false
		}
		if _, ok := item["content"].(string); ok {
			continue
		}
		blocks, ok := item["content"].([]any)
		if !ok || len(blocks) == 0 {
			return false
		}
		for _, v := range blocks {
			block, ok := v.(map[string]any)
			if !ok {
				return false
			}
			switch block["type"] {
			case "input_text", "output_text":
				if _, ok := block["text"].(string); !ok {
					return false
				}
			case "input_image":
				images++
				u, _ := block["image_url"].(string)
				const prefix = "data:image/png;base64,"
				if (work != "recognition" && work != "evaluation" && work != "webui") || images > 1 || !strings.HasPrefix(u, prefix) || block["file_id"] != nil {
					return false
				}
				cfg, err := png.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(u[len(prefix):])))
				if err != nil || cfg.Width > 16384 || cfg.Height > 16384 {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}
func validate(raw []byte, work string, maxOutput int64) (map[string]any, int64) {
	var m map[string]any
	if !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &m) != nil {
		return nil, 0
	}
	if work == "embedding" {
		if validVectorRequest(m) {
			return m, 0
		}
		return nil, 0
	}
	if m["store"] != false || !inputAllowed(m["input"], work) {
		return nil, 0
	}
	for k, v := range m {
		if allowed[k] {
			continue
		}
		if work != "line" && work != "webui" {
			return nil, 0
		}
		switch k {
		case "include":
			if work != "line" {
				return nil, 0
			}
			if arr, ok := v.([]any); !ok || len(arr) != 0 {
				return nil, 0
			}
		case "parallel_tool_calls":
			if flag, ok := v.(bool); !ok || work == "line" && flag {
				return nil, 0
			}
		case "tool_choice":
			if choice, ok := v.(map[string]any); ok {
				if work != "webui" || len(choice) != 2 || choice["type"] != "function" {
					return nil, 0
				}
				name, ok := choice["name"].(string)
				if !ok || !chatFunctionName.MatchString(name) {
					return nil, 0
				}
			} else if v != "auto" && v != "none" && v != "required" {
				return nil, 0
			}
		case "tools":
			list, ok := v.([]any)
			if !ok || len(list) > 128 {
				return nil, 0
			}
			for _, t := range list {
				obj, ok := t.(map[string]any)
				if !ok || obj["type"] != "function" {
					return nil, 0
				}
			}
		default:
			return nil, 0
		}
	}
	for _, key := range []string{"stream", "background"} {
		if v, ok := m[key]; ok && v != false {
			return nil, 0
		}
		m[key] = false
	}
	n := maxOutput
	if x, ok := m["max_output_tokens"]; ok {
		v, valid := x.(float64)
		if !valid || v < 1 || v > float64(maxOutput) || float64(int64(v)) != v {
			return nil, 0
		}
		n = int64(v)
	}
	m["max_output_tokens"] = n
	return m, n
}

// A PNG data URI is a transport encoding. Only the validated recognition
// request for the pinned Terra revision has this reservation policy. Keep
// every non-image byte, the envelope allowance, peak tariff and output cap.
// The Vision guide rejects above 30,000 patches before multipliers. Reserve
// 262,144 units for a large image (over 8 per patch), not a billing estimate.
// https://developers.openai.com/api/docs/guides/images-vision
func reserveInput(work, revision string, m map[string]any, size int) int64 {
	full := int64(size) + 4096
	if work != "recognition" || revision != "gpt-6.1-terra-2026-10-26" {
		return full
	}
	const budget = 262144
	const prefix = "data:image/png;base64,"
	items, _ := m["input"].([]any)
	for _, entry := range items {
		item, _ := entry.(map[string]any)
		blocks, _ := item["content"].([]any)
		for _, part := range blocks {
			block, _ := part.(map[string]any)
			if block["type"] != "input_image" {
				continue
			}
			u, _ := block["image_url"].(string)
			if len(block) != 3 || block["detail"] != "high" || !strings.HasPrefix(u, prefix) {
				return full
			}
			// inputAllowed already checked the PNG header and the one-image rule.
			data := u[len(prefix):]
			if len(data) <= budget || len(data) > size || strings.ContainsAny(data, "\r\n") {
				return full
			}
			if _, err := base64.StdEncoding.Strict().DecodeString(data); err != nil {
				return full
			}
			return full - int64(len(data)-budget)
		}
	}
	return full
}
