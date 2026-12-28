package main

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

const embeddingModel = "text-embedding-3-small"
const indexVersion = "shared-text-embedding-3-small-v1"

func validVectorRequest(m map[string]any) bool {
	inputs, ok := m["input"].([]any)
	if !ok || len(m) != 4 || m["model"] != embeddingModel || m["encoding_format"] != "float" || m["dimensions"] != float64(1536) || len(inputs) < 1 || len(inputs) > 4 {
		return false
	}
	for _, v := range inputs {
		s, ok := v.(string)
		if !ok || len(s) == 0 || len(s) > 2000 || !utf8.ValidString(s) {
			return false
		}
	}
	return true
}

// Require complete, nonzero float32 vectors before returning a batch to an index.
func vectorUsage(raw []byte, n int) (int64, bool) {
	var result struct {
		Model string
		Usage struct {
			Prompt int64 `json:"prompt_tokens"`
			Total  int64 `json:"total_tokens"`
		}
		Data []struct {
			Index     *int
			Embedding []*float32
		}
	}
	if !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &result) != nil || result.Model != embeddingModel || result.Usage.Prompt <= 0 || result.Usage.Prompt != result.Usage.Total || len(result.Data) != n {
		return 0, false
	}
	seen := map[int]bool{}
	for _, row := range result.Data {
		if row.Index == nil || *row.Index < 0 || *row.Index >= n || seen[*row.Index] || len(row.Embedding) != 1536 {
			return 0, false
		}
		seen[*row.Index] = true
		nonzero := false
		for _, x := range row.Embedding {
			if x == nil {
				return 0, false
			}
			nonzero = nonzero || *x != 0
		}
		if !nonzero {
			return 0, false
		}
	}
	return result.Usage.Prompt, true
}

// Native WebUI embeddings consume the same fixed vector space, but are
// attributed to the WebUI workload instead of LINE's two-phase client.
func webuiVectorRequest(raw []byte) map[string]any {
	var v struct {
		Model      string          `json:"model"`
		Input      json.RawMessage `json:"input"`
		Encoding   string          `json:"encoding_format"`
		Dimensions *int            `json:"dimensions"`
	}
	if !strictChatDecode(raw, &v) || v.Model != embeddingModel || v.Encoding != "" && v.Encoding != "float" || v.Dimensions != nil && *v.Dimensions != 1536 {
		return nil
	}
	var single string
	var inputs []string
	if json.Unmarshal(v.Input, &single) == nil {
		inputs = []string{single}
	} else if json.Unmarshal(v.Input, &inputs) != nil {
		return nil
	}
	if len(inputs) == 0 || len(inputs) > 32 {
		return nil
	}
	list := make([]any, len(inputs))
	for i, s := range inputs {
		if len(s) == 0 || len(s) > 8192 || !utf8.ValidString(s) {
			return nil
		}
		list[i] = s
	}
	return map[string]any{"model": embeddingModel, "input": list, "dimensions": 1536, "encoding_format": "float"}
}

// Open WebUI consumes the data array in wire order, so use the validated
// indexes to align each returned vector with its input before delivery.
func webuiVectorResponse(raw []byte, n int) ([]byte, bool) {
	var result map[string]json.RawMessage
	var data []json.RawMessage
	if json.Unmarshal(raw, &result) != nil || json.Unmarshal(result["data"], &data) != nil || len(data) != n {
		return nil, false
	}
	ordered := make([]json.RawMessage, n)
	for _, item := range data {
		var row struct {
			Index *int `json:"index"`
		}
		if json.Unmarshal(item, &row) != nil || row.Index == nil || *row.Index < 0 || *row.Index >= n || ordered[*row.Index] != nil {
			return nil, false
		}
		ordered[*row.Index] = item
	}
	result["data"], _ = json.Marshal(ordered)
	b, e := json.Marshal(result)
	return b, e == nil
}
