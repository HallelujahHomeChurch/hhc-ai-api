package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNASROConfig(t *testing.T) {
	var roots []string
	for i := 0; i < 12; i++ {
		roots = append(roots, fmt.Sprintf("/docs-%02d", i))
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(roots, "\n"))))
	data, _ := json.Marshal(roots)
	if _, err := parseNASRO(string(data), digest); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"null", strings.TrimSuffix(string(data), "]") + `,"/old-a","/old-b","/old-c"]`, string(data) + "[]", strings.Replace(string(data), "/docs-01", "/other", 1)} {
		if _, err := parseNASRO(bad, digest); err == nil {
			t.Fatal("root list accepted")
		}
	}
	t.Setenv("NAS_SERVICE_RO_USERS", "*")
	t.Setenv("NAS_SERVICE_RO_ENABLED", "false")
	if _, err := loadNASRO(); err == nil {
		t.Fatal("silent fallback")
	}
	t.Setenv("NAS_SERVICE_RO_ENABLED", "true")
	if _, err := loadNASRO(); err == nil {
		t.Fatal("obsolete allowlist")
	}
	os.Unsetenv("NAS_SERVICE_RO_USERS")
	t.Setenv("NAS_FILES_ENABLED", "true")
	t.Setenv("NAS_FILES_ROOT", "/docs")
	if _, err := loadNASRO(); err == nil {
		t.Fatal("mixed mode")
	}
}

func TestNASROPath(t *testing.T) {
	var f nasFile
	if err := json.Unmarshal([]byte(nasFakeFile), &f); err != nil {
		t.Fatal(err)
	}
	s := nasSession{service: true, root: "/docs"}
	if !s.valid(f) {
		t.Fatal("expected valid")
	}
	for _, part := range []string{"#recycle", "@eaDir", "$RECYCLE", "..", "system", "系統", "Home", "homes", "docker", " dir", "x.", "dir ", "folder_backup", "備份版", "snapshot", "back-up", "back_up", "%2F"} {
		bad := f
		bad.Path = "/docs/" + part + "/x.pdf"
		bad.Additional.Real = "/volume1" + bad.Path
		if s.valid(bad) {
			t.Fatal(part)
		}
	}
	for _, field := range []string{"", `"mount_point_type":null,`, `"mount_point_type":"remote",`} {
		var bad nasFile
		if json.Unmarshal([]byte(strings.Replace(nasFakeFile, `"mount_point_type":"",`, field, 1)), &bad) != nil || s.valid(bad) {
			t.Fatal("unknown mount accepted")
		}
	}
	f.Additional.Real = "/volume2" + f.Path
	if s.valid(f) {
		t.Fatal("volume")
	}
}

func serviceFixture(t *testing.T, role string) *nasFixture {
	f := setupNAS(t, role)
	f.g.nas.root = ""
	f.g.policy.owner = "fixture"
	f.g.policy.token = "test-login"
	f.g.policy.until = time.Now().Add(time.Hour)
	prior := f.g.client.Transport
	f.g.client.Transport = localIAM(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get(trustedUser) == policyOwner && r.URL.Path == skillsPath+"/id/"+nasPolicyID && r.Method == "GET" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return prior.RoundTrip(r)
	})
	f.g.nas.ro = &nasRO{guide: nasGuide{NASRules: "reader-only", Hints: map[string][]int{"週報": {0}}}, roots: []string{"/docs"}, password: func() (string, error) { return "test&+", nil }}
	f.provider.service = true
	return f
}

func TestNASROAdmission(t *testing.T) {
	f := setupNAS(t, "user")
	q := httptest.NewRequest("GET", "/hhc/nas", nil)
	q.Host = strings.TrimPrefix(uiOrigin, "https://")
	q.Header.Set("Cookie", sid+"="+nasTestCookie)
	f.send(q, 403)
	f.send(f.request("login", `,"root":"/docs"`), 403)
	f.provider.check("")
}

func TestNASROService(t *testing.T) {
	for _, role := range []string{"user", "admin"} {
		t.Run(role, func(t *testing.T) {
			f := serviceFixture(t, role)
			for _, input := range []string{"", nasTestLogin, `,"root":"/docs"` + nasTestLogin, `,"root":"/other"`, `,"root":"/docs/sub"`} {
				f.send(f.request("login", input), 400)
			}
			f.provider.check("")
			f.send(f.request("login", `,"root":"/docs"`), 200)
			f.send(f.request("check", ""), 200)
			var data struct{ Files []nasChoice }
			if json.Unmarshal([]byte(f.send(f.request("search", `,"query":"Item"`), 200)), &data) != nil || len(data.Files) != 1 {
				t.Fatal("search")
			}
			body := `,"handle":"` + data.Files[0].Handle + `"`
			other := f.request("read", body)
			other.Header.Set("Cookie", sid+"=another")
			other.Header.Set("X-Document-Session", tabID(other))
			f.send(other, 401)
			f.send(f.request("read", body), 200)
			f.send(f.request("read", body), 503)
			f.revoked.Store(true)
			f.send(f.request("check", ""), 403)
			f.loggedOut()
		})
	}
}

func TestNASRORequiresVerifiedMetadataBeforeDisclosure(t *testing.T) {
	for _, mount := range []string{"", `"mount_point_type":null,`, `"mount_point_type":"remote",`} {
		f := serviceFixture(t, "user")
		f.provider.override = func(_ *http.Request, form url.Values, body string) (string, error) {
			if form.Get("method") == "getinfo" {
				body = strings.Replace(body, `"mount_point_type":"",`, mount, 1)
			}
			return body, nil
		}
		f.send(f.request("login", `,"root":"/docs"`), 200)
		if body := f.send(f.request("search", `,"query":"Item"`), 503); strings.Contains(body, "Item") {
			t.Fatal("unverified name disclosed")
		}
		f.provider.check("login,start,list,clean,getinfo")
		f.send(f.request("logout", ""), 200)
		f.loggedOut()
	}
}

func TestGuideIntegrity(t *testing.T) {
	valid := `{"globalRules":"global","nasRules":"reader","hints":{"weekly":[2,1]}}`
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	if _, e := parseGuide(valid, digest(valid)); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{"{}", strings.Replace(valid, "2,1", "1,1", 1), strings.Replace(valid, "2,1", "12,1", 1), strings.Replace(valid, "reader", "", 1)} {
		if _, e := parseGuide(bad, digest(bad)); e == nil {
			t.Fatal("invalid guide")
		}
	}
	if _, e := parseGuide(valid, digest("stale")); e == nil {
		t.Fatal("unpinned guide")
	}
}
