package main

import (
	"net/http/httptest"
	"testing"
)

func TestAccountAvatarBoundary(t *testing.T) {
	const pic = "https://www.alive.org.tw/assets/example"
	for _, s := range []string{pic, "https://lh3.googleusercontent.com/a-/demo=s96-c", "https://profile.line-scdn.net/abc"} {
		if accountAvatar(s) != s {
			t.Fatal(s)
		}
	}
	for _, s := range []string{pic + "?sig=demo", pic + "/file", pic + "#part", "https://lh3.googleusercontent.com.evil.invalid/a/id", "https://x@profile.line-scdn.net/foo", "https://profile.line-scdn.net/../bad", "http://www.alive.org.tw/assets/demo", "https://lh3.googleusercontent.com/%61/id"} {
		if accountAvatar(s) != "" {
			t.Fatal(s)
		}
	}
	const id = "22222222-2222-4222-8222-222222222222"
	r := httptest.NewRequest("GET", "/api/v1/users/"+id+"/profile/image", nil)
	w := httptest.NewRecorder()
	d := displayProfile{avatar: pic}
	if serveAvatar(w, r, d) {
		t.Fatal("unknown identity")
	}
	d.localID = id
	if !serveAvatar(w, r, d) || w.Code != 302 || w.Header().Get("Location") != pic || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("profile redirect")
	}
	r.Header.Set("Authorization", "Bearer fixture")
	if serveAvatar(w, r, d) {
		t.Fatal("credentialed request")
	}
}
