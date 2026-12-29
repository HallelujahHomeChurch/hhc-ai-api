package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// Ten 25 MiB stored documents are not a 250 MiB inference request. The
// official app supplies extracted text; the model boundary still bounds the
// complete serialized text/tool envelope, checks the route and reserves it.
func TestNativeAttachmentCapacityInferenceEnvelope(t *testing.T) {
	payload := func(perFile int) []byte {
		text := strings.Repeat("<document>"+strings.Repeat("x", perFile)+"</document>\n", 10)
		raw, err := json.Marshal(map[string]any{
			"model": alias, "messages": []map[string]string{
				{"role": "system", "content": "Summarize fixture documents."},
				{"role": "user", "content": text},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	body, ok := nativeReplayInput(bytes.NewReader(payload(8000)), true)
	if !ok {
		t.Fatal("bounded text from ten synthetic documents rejected")
	}
	translated, _, tier := chatPayload(body, 4096, false)
	input, output := validate(translated, "webui", 4096)
	if input == nil || tier.ID != alias || output != 4096 || reserveInput("webui", tier.Primary, input, len(translated)) < 80000 {
		t.Fatal("ten documents bypassed existing validation or reservation")
	}
	if _, ok := nativeReplayInput(bytes.NewReader(payload(120000)), true); ok {
		t.Fatal("ten large extracted texts bypassed 1 MiB inference envelope")
	}
	if directImageURL("data:image/jpeg;base64," + strings.Repeat("A", (25*(1<<20)+2)/3*4)) {
		t.Fatal("larger attachment cap implicitly expanded vision payload")
	}
}
