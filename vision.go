package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"io"
	"strings"
	"unicode/utf8"
)

const nativeImagePrefix = "data:image/png;base64,"
const nativeImageLimit = 700000
const nativeImageURLLimit = len(nativeImagePrefix) + ((nativeImageLimit+2)/3)*4

// The upload worker emits a single, metadata-free PNG. Check the entire
// stream before saving and again on the private inference boundary.
func validNativePNG(raw []byte) bool {
	if len(raw) == 0 || len(raw) > nativeImageLimit {
		return false
	}
	cfg, e := png.DecodeConfig(bytes.NewReader(raw))
	if e != nil || cfg.Width > 768 || cfg.Height > 768 {
		return false
	}
	src := bytes.NewReader(raw)
	_, e = png.Decode(src)
	return e == nil && src.Len() == 0
}

func nativePNG(encoded string) []byte {
	if len(encoded) > nativeImageURLLimit-len(nativeImagePrefix) || strings.ContainsAny(encoded, "\r\n") {
		return nil
	}
	raw, e := base64.StdEncoding.Strict().DecodeString(encoded)
	if e != nil || !validNativePNG(raw) {
		return nil
	}
	return raw
}

type nativeBlock struct {
	Type  string  `json:"type"`
	Text  *string `json:"text,omitempty"`
	Image *struct {
		URL string `json:"url"`
	} `json:"image_url,omitempty"`
}

func nativeContent(raw json.RawMessage) (string, string, bool) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", "", true
	}
	var text string
	if raw[0] == '"' && json.Unmarshal(raw, &text) == nil {
		return text, "", true
	}
	var blocks []nativeBlock
	if !strictChatDecode(raw, &blocks) || len(blocks) < 1 || len(blocks) > 64 {
		return "", "", false
	}
	var b strings.Builder
	var url string
	for _, part := range blocks {
		switch {
		case part.Type == "text" && part.Text != nil && part.Image == nil:
			b.WriteString(*part.Text)
		case part.Type == "image_url" && part.Text == nil && part.Image != nil && part.Image.URL != "" && url == "":
			url = part.Image.URL
		default:
			return "", "", false
		}
	}
	return b.String(), url, true
}

func userContent(text, image string) json.RawMessage {
	if image == "" {
		raw, _ := json.Marshal(text)
		return raw
	}
	raw, _ := json.Marshal([]any{map[string]string{"type": "text", "text": text}, map[string]any{"type": "image_url", "image_url": map[string]string{"url": image}}})
	return raw
}

// Native WebUI rebuilds each saved user image as a data URL on every turn.
// Walk the envelope incrementally: the original 1 MiB text/tool budget stays
// fixed and the reader gets one additional image's credit as each is removed.
// Only the newest user image can leave this loopback hop.
func nativeReplay(src io.Reader) ([]byte, bool) {
	return nativeReplayInput(src, false)
}

func nativeReplayInput(src io.Reader, direct bool) ([]byte, bool) {
	const budget = 1 << 20
	imageLimit := nativeImageURLLimit
	content := nativeContent
	var total *io.LimitedReader
	if direct {
		// Direct official image uploads can be larger than the old normalized
		// chat files, but metadata-safe conversion still accepts only bounded data.
		total = &io.LimitedReader{R: src, N: 20<<20 + 1}
		src, imageLimit, content = total, directImageURLLimit, directNativeContent
	}
	reader := &io.LimitedReader{R: src, N: int64(budget + imageLimit + 1)}
	d := json.NewDecoder(reader)
	start, e := d.Token()
	if e != nil || start != json.Delim('{') {
		return nil, false
	}
	body := map[string]json.RawMessage{}
	credited := int64(0)
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || body[key] != nil {
			return nil, false
		}
		if key != "messages" {
			var v json.RawMessage
			if d.Decode(&v) != nil || d.InputOffset()-credited > budget {
				return nil, false
			}
			body[key] = v
			continue
		}
		start, e = d.Token()
		if e != nil || start != json.Delim('[') {
			return nil, false
		}
		var messages []json.RawMessage
		latest := -1
		var pixels json.RawMessage
		for d.More() {
			var msg json.RawMessage
			var fields map[string]json.RawMessage
			if len(messages) >= 64 || d.Decode(&msg) != nil || !strictChatDecode(msg, &fields) {
				return nil, false
			}
			if workerString(fields, "role") == "user" {
				text, url, ok := content(fields["content"])
				if !ok {
					return nil, false
				}
				if url != "" {
					latest = len(messages)
					switch {
					case !direct && strings.HasPrefix(url, nativeImagePrefix) && len(url) <= nativeImageURLLimit, direct && directImageURL(url):
						credited += int64(len(url))
						reader.N += int64(len(url))
						pixels = msg
						fields["content"] = userContent(text+"\n[較早的圖片未送出，僅保留當時的文字。]", "")
					case chatKey.MatchString(url):
						// The native resolver leaves the original ID when the file was
						// deleted or could not be read. Do not silently reuse an older image.
						pixels = nil
						fields["content"] = userContent(text+"\n[此圖片無法讀取，不可推測內容。如需看圖，請使用者重新上傳。]", "")
					default:
						return nil, false
					}
					msg, _ = json.Marshal(fields)
				}
			}
			if d.InputOffset()-credited > budget {
				return nil, false
			}
			messages = append(messages, msg)
		}
		if _, e = d.Token(); e != nil {
			return nil, false
		}
		if pixels != nil {
			if direct {
				var fields map[string]json.RawMessage
				if !strictChatDecode(pixels, &fields) {
					return nil, false
				}
				text, url, ok := content(fields["content"])
				url = normalizeDirectImage(url)
				if !ok || url == "" {
					return nil, false
				}
				fields["content"] = userContent(text, url)
				pixels, _ = json.Marshal(fields)
			}
			messages[latest] = pixels
		}
		body[key], _ = json.Marshal(messages)
	}
	if _, e = d.Token(); e != nil || d.InputOffset()-credited > budget {
		return nil, false
	}
	// At EOF the spare credit for the next image must still be unused.
	if d.Decode(new(json.RawMessage)) != io.EOF || reader.N <= int64(imageLimit) || total != nil && total.N <= 0 {
		return nil, false
	}
	for k, v := range body {
		if !utf8.ValidString(k) || !utf8.Valid(v) {
			return nil, false
		}
	}
	raw, e := json.Marshal(body)
	return raw, e == nil && len(raw) <= 2<<20
}
