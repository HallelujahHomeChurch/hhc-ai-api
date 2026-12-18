package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

// Keep the original default ID for open tabs, the document desk and rollback.
// Keys other than webui are configuration entries, never public workloads.
type chatTier struct {
	ID, Name, Key, Primary, Fallback        string
	Input, Output, Cached, Write, LongWrite int64
}

var chatTiers = [...]chatTier{
	{alias, "GPT-6 Luna · 便宜", "webui", "gpt-6-luna", "hhc-content-ai", 200000, 750000, 20000, 250000, 500000},
	{"gpt-6.1-terra", "GPT-6.1 Terra · 中低價", "webui_terra", "gpt-6.1-terra", "hhc-bulletin-ai", 2000000, 7500000, 100000, 2500000, 5000000},
	{"gpt-6.2-sol", "GPT-6.2 Sol · 中高價", "webui_sol", "gpt-6.2-sol", "hhc-chat-sol", 4000000, 15000000, 200000, 5000000, 10000000},
	{"gpt-6.3-astra", "GPT-6.3 Astra · 高價", "webui_astra", "gpt-6.3-astra", "hhc-chat-astra", 16000000, 60000000, 800000, 20000000, 40000000},
}

func chatModel(id string) (chatTier, bool) {
	for _, t := range chatTiers {
		if t.ID == id {
			return t, true
		}
	}
	return chatTier{}, false
}

func (t chatTier) matches(p policy) bool {
	valid := func(price tariff, model string) bool {
		return price.Model == model && price.InputMicrosPerMillion == t.Input && price.OutputMicrosPerMillion == t.Output &&
			price.CachedInputMicrosPerMillion != nil && *price.CachedInputMicrosPerMillion == t.Cached &&
			price.CacheWriteMicrosPerMillion == t.Write && price.CacheWriteLongMicrosPerMillion == t.LongWrite
	}
	return p.MaxOutput == 4096 && valid(p.OpenAI, t.Primary) && valid(p.Azure, t.Fallback)
}

func modelList() map[string]any {
	data := make([]any, 0, len(chatTiers))
	for _, t := range chatTiers {
		data = append(data, map[string]any{"id": t.ID, "name": t.Name, "object": "model", "created": 0, "owned_by": "hhc"})
	}
	return map[string]any{"object": "list", "data": data}
}

// WebUI keeps the first grant's display name in its database. Relabel only
// entries already returned by its permission check, including pre-existing IDs.
func labelModels(res *http.Response) error {
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	var list map[string]json.RawMessage
	var data []map[string]json.RawMessage
	if err != nil || len(raw) > 2<<20 || json.Unmarshal(raw, &list) != nil || json.Unmarshal(list["data"], &data) != nil {
		return ErrUnavailable
	}
	visible := make([]map[string]json.RawMessage, 0, len(chatTiers))
	for _, tier := range chatTiers {
		for _, m := range data {
			var id string
			if json.Unmarshal(m["id"], &id) == nil && id == tier.ID {
				m["name"], _ = json.Marshal(tier.Name)
				visible = append(visible, m)
				break
			}
		}
	}
	list["data"], _ = json.Marshal(visible)
	raw, err = json.Marshal(list)
	if err != nil {
		return ErrUnavailable
	}
	res.Body = io.NopCloser(bytes.NewReader(raw))
	res.ContentLength = int64(len(raw))
	res.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	res.Header.Del("ETag")
	res.Header.Del("Last-Modified")
	return nil
}
