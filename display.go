package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

type displayKey struct{}
type displayProfile struct{ user, name, email, avatar, localID string }

// Overlay display fields only on the matching user's no-store browser
// response. Do not rekey WebUI, disclose provider access, or persist a copy.
func showIdentity(res *http.Response, d displayProfile) error {
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	var m map[string]json.RawMessage
	var email, role string
	if err != nil || len(raw) > 65536 || json.Unmarshal(raw, &m) != nil || json.Unmarshal(m["email"], &email) != nil || email == "" || email != d.user || json.Unmarshal(m["role"], &role) != nil || role != "user" {
		return ErrUnavailable
	}
	var localID string
	if d.avatar != "" && d.localID != "" && json.Unmarshal(m["id"], &localID) == nil && localID == d.localID {
		m["profile_image_url"], _ = json.Marshal("/api/v1/users/" + localID + "/profile/image")
	}
	m["name"], _ = json.Marshal(d.name)
	m["email"], _ = json.Marshal(d.email)
	raw, err = json.Marshal(m)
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
