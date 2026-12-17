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
