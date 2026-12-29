package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const nasRWRelayName = "nas-write.internal"
const nasRWRelayURL = "https://" + nasRWRelayName + ":15445"
const nasRWRelayLimit = 128 << 10

// The explicit wire structure keeps missing and malformed SHA fields from
// silently decoding into a zero or truncated [32]byte array.
type nasRWVersionWire struct {
	ParentID string `json:"parent_id"`
	FileID   string `json:"file_id"`
	Change   string `json:"change"`
	Exists   bool   `json:"exists"`
	Size     int    `json:"size"`
	SHA256   []int  `json:"sha256"`
}

func nasRWWire(v nasRWVersion) nasRWVersionWire {
	digest := make([]int, 32)
	for i, b := range v.Digest {
		digest[i] = int(b)
	}
	return nasRWVersionWire{v.ParentID, v.FileID, v.Change, v.Exists, v.Size, digest}
}

func nasRWDecodeVersion(raw json.RawMessage) (nasRWVersion, bool) {
	var w nasRWVersionWire
	var fields map[string]json.RawMessage
	if !strictChatDecode(raw, &w) || json.Unmarshal(raw, &fields) != nil || len(fields) != 6 {
		return nasRWVersion{}, false
	}
	for _, key := range []string{"parent_id", "file_id", "change", "exists", "size", "sha256"} {
		if field, ok := fields[key]; !ok || bytes.Equal(field, []byte("null")) {
			return nasRWVersion{}, false
		}
	}
	v := nasRWVersion{ParentID: w.ParentID, FileID: w.FileID, Change: w.Change, Exists: w.Exists, Size: w.Size}
	if len(w.SHA256) != 32 {
		return nasRWVersion{}, false
	}
	for i, b := range w.SHA256 {
		if b < 0 || b > 255 {
			return nasRWVersion{}, false
		}
		v.Digest[i] = byte(b)
	}
	return v, v.valid()
}

type nasRWRelayRequest struct {
	Version  int               `json:"version"`
	Path     string            `json:"path"`
	Password string            `json:"password"`
	ID       string            `json:"id,omitempty"`
	Expected *nasRWVersionWire `json:"expected,omitempty"`
	Content  *string           `json:"content,omitempty"`
}

type nasRWHTTPRelay struct {
	tr       http.RoundTripper
	scope    string
	password func() (string, error)
}

func (h *nasRWHTTPRelay) call(ctx context.Context, endpoint string, request nasRWRelayRequest, out any) error {
	if !nasRWTarget(h.scope, request.Path) || (endpoint != "/v1/inspect" && endpoint != "/v1/apply") || ctx.Err() != nil {
		return ErrUnavailable
	}
	password, err := h.password()
	if err != nil {
		return ErrUnavailable
	}
	request.Version, request.Password = 1, password
	raw, err := json.Marshal(request)
	defer clear(raw)
	if err != nil || len(raw) > nasRWRelayLimit {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", nasRWRelayURL+endpoint, bytes.NewReader(raw))
	if err != nil {
		return ErrUnavailable
	}
	// One fixed mTLS destination and one single-use call. No redirects, no
	// ambient proxies, no forwarded Account/session credential or logging.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	res, err := h.tr.RoundTrip(req)
	if err != nil {
		return ErrUnavailable
	}
	defer res.Body.Close()
	media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(res.Header.Values("Content-Type")) != 1 || res.StatusCode != http.StatusOK || len(res.Header.Values("Content-Encoding")) != 0 {
		return ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, nasRWRelayLimit+1))
	defer clear(body)
	if err != nil || len(body) > nasRWRelayLimit || !strictChatDecode(body, out) || ctx.Err() != nil {
		return ErrUnavailable
	}
	return nil
}

func (h *nasRWHTTPRelay) inspect(ctx context.Context, target string) (nasRWSnapshot, error) {
	var response struct {
		Version  int `json:"version"`
		Snapshot *struct {
			Version json.RawMessage `json:"version"`
			Content *string         `json:"content"`
		} `json:"snapshot"`
	}
	if h.call(ctx, "/v1/inspect", nasRWRelayRequest{Path: target}, &response) != nil || response.Version != 1 || response.Snapshot == nil || response.Snapshot.Content == nil {
		return nasRWSnapshot{}, ErrUnavailable
	}
	v, ok := nasRWDecodeVersion(response.Snapshot.Version)
	encoded := *response.Snapshot.Content
	if !ok || len(encoded) > base64.StdEncoding.EncodedLen(nasRWMaxBytes) {
		return nasRWSnapshot{}, ErrUnavailable
	}
	content, err := base64.StdEncoding.Strict().DecodeString(encoded)
	snapshot := nasRWSnapshot{v, content}
	if err != nil || base64.StdEncoding.EncodeToString(content) != encoded || !snapshot.valid() {
		return nasRWSnapshot{}, ErrUnavailable
	}
	return snapshot, nil
}

func (h *nasRWHTTPRelay) apply(ctx context.Context, request nasRWRequest) (nasRWResult, error) {
	id, err := uuid.Parse(request.ID)
	if err != nil || id.Version() != 4 || id.String() != request.ID || !request.Expected.valid() || !nasRWText(request.Content) {
		return nasRWResult{}, ErrUnavailable
	}
	var response struct {
		Version int `json:"version"`
		Result  *struct {
			State   string          `json:"state"`
			Version json.RawMessage `json:"version"`
		} `json:"result"`
	}
	encoded := base64.StdEncoding.EncodeToString(request.Content)
	expected := nasRWWire(request.Expected)
	if h.call(ctx, "/v1/apply", nasRWRelayRequest{Path: request.Path, ID: request.ID, Expected: &expected, Content: &encoded}, &response) != nil || response.Version != 1 || response.Result == nil {
		return nasRWResult{}, ErrUnavailable
	}
	result := response.Result
	if result.State == "conflict" && bytes.Equal(result.Version, []byte("null")) {
		return nasRWResult{State: "conflict"}, nil
	}
	if result.State != "verified" {
		return nasRWResult{}, ErrUnavailable
	}
	v, ok := nasRWDecodeVersion(result.Version)
	if !ok || !v.Exists {
		return nasRWResult{}, ErrUnavailable
	}
	return nasRWResult{"verified", v}, nil
}
