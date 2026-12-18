package main

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var avatarPath = regexp.MustCompile(`^/api/v1/users/([a-f0-9-]{36})/profile/image$`)
var publicAvatar = regexp.MustCompile(`^/assets/[A-Za-z0-9_-]+$`)

// Only display the public picture already selected by Account. No network
// fetches, bearer forwarding, signed blob URLs or persistent WebUI copies.
func accountAvatar(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || strings.ContainsAny(raw, "\\\r\n\t ") || strings.Contains(u.Path, "..") {
		return ""
	}
	switch u.Host {
	case "www.alive.org.tw":
		if publicAvatar.MatchString(u.Path) {
			return raw
		}
	case "lh3.googleusercontent.com", "lh4.googleusercontent.com", "lh5.googleusercontent.com", "lh6.googleusercontent.com":
		if strings.HasPrefix(u.Path, "/a/") || strings.HasPrefix(u.Path, "/a-/") {
			return raw
		}
	case "profile.line-scdn.net", "profile.line.me":
		if len(u.Path) > 1 {
			return raw
		}
	}
	return ""
}

func serveAvatar(w http.ResponseWriter, r *http.Request, d displayProfile) bool {
	parts := avatarPath.FindStringSubmatch(r.URL.Path)
	if len(parts) == 0 || r.Method != "GET" || d.avatar == "" || d.localID != parts[1] || r.Header.Get("Authorization") != "" {
		return false
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Location", d.avatar)
	w.WriteHeader(http.StatusFound)
	return true
}
