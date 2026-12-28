package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

const dispatchAPI = uiBase + "/dispatch"

// The private inference service only returns a menu position and a quoted
// fragment. It never accepts user-supplied tool schemas or executes a tool.
func setDispatchTool(m map[string]any) {
	m["tools"] = []any{map[string]any{
		"type": "function", "name": "select_action", "strict": true,
		"description": "Select one offered action. Use 0 if uncertain. Copy search terms verbatim from the user's question.",
		"parameters": map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"choice", "query"},
			"properties": map[string]any{"choice": map[string]string{"type": "integer"}, "query": map[string]string{"type": "string"}},
		},
	}}
	m["tool_choice"] = "required"
	m["parallel_tool_calls"] = false
}

type dispatchCall struct {
	Choice int    `json:"choice"`
	Query  string `json:"query"`
}

func writeDispatch(w http.ResponseWriter, raw []byte) {
	var result struct {
		Status string
		Output []struct{ Type, Name, Arguments, Status string }
	}
	if !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &result) != nil || result.Status != "completed" {
		reject(w, 502)
		return
	}
	var chosen *dispatchCall
	for _, item := range result.Output {
		if item.Type == "reasoning" {
			continue
		}
		var args map[string]json.RawMessage
		var call dispatchCall
		data := []byte(item.Arguments)
		if chosen != nil || item.Type != "function_call" || item.Name != "select_action" || item.Status != "" && item.Status != "completed" ||
			len(data) > 1024 || !utf8.Valid(data) || !unique(json.NewDecoder(bytes.NewReader(data)), 0) ||
			json.Unmarshal(data, &args) != nil || len(args) != 2 || args["choice"] == nil || args["query"] == nil ||
			string(args["choice"]) == "null" || string(args["query"]) == "null" || json.Unmarshal(data, &call) != nil ||
			call.Choice < 0 || strings.IndexFunc(call.Query, unicode.IsControl) >= 0 {
			reject(w, 502)
			return
		}
		chosen = &call
	}
	if chosen == nil {
		reject(w, 502)
		return
	}
	workerJSON(w, chosen)
}
