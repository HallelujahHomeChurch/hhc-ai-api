package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	azpolicy "github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type slideIdentity struct{}

func (slideIdentity) GetToken(_ context.Context, opts azpolicy.TokenRequestOptions) (azcore.AccessToken, error) {
	if len(opts.Scopes) != 1 || opts.Scopes[0] != "https://graph.microsoft.com/.default" {
		return azcore.AccessToken{}, ErrUnavailable
	}
	return azcore.AccessToken{Token: "synthetic", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestSlidesConfig(t *testing.T) {
	for _, k := range []string{"TENANT_ID", "CLIENT_ID", "DRIVE_ID", "FOLDER_ID", "FOLDER_NAME"} {
		t.Setenv("HHC_SLIDES_"+k, "")
	}
	d := new(desk)
	read := func(string) ([]byte, error) { return nil, ErrUnavailable }
	if d.initSlides(read) != nil || d.slides != nil {
		t.Fatal("enabled by default")
	}
	const client = "11111111-1111-4111-8111-111111111111"
	t.Setenv("HHC_SLIDES_CLIENT_ID", client)
	if d.initSlides(read) == nil {
		t.Fatal("partial config")
	}
	t.Setenv("HHC_SLIDES_DRIVE_ID", "drive")
	t.Setenv("HHC_SLIDES_FOLDER_ID", "folder")
	t.Setenv("HHC_SLIDES_FOLDER_NAME", "詩歌投影片驗收")
	t.Setenv("HHC_SLIDES_TENANT_ID", "33333333-3333-4333-8333-333333333333")
	t.Setenv("AZURE_CLIENT_ID", client)
	if d.initSlides(read) == nil {
		t.Fatal("reused identity")
	}
	t.Setenv("AZURE_CLIENT_ID", "22222222-2222-4222-8222-222222222222")
	if d.initSlides(read) == nil {
		t.Fatal("missing certificate")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	read = func(path string) ([]byte, error) {
		if path != slidesCertificate {
			t.Fatal("unexpected mount")
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})...), nil
	}
	if d.initSlides(read) != nil || d.slides == nil || d.slides.client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("invalid client")
	}
	tmpl.NotAfter = time.Now().Add(-time.Second)
	if d.initSlides(read) == nil {
		t.Fatal("expired certificate")
	}
	tmpl.NotAfter = time.Now().Add(time.Hour)
	t.Setenv("HHC_SLIDES_FOLDER_ID", "other/../folder")
	if d.initSlides(read) == nil {
		t.Fatal("unsafe folder")
	}
}

func TestSlidesPublish(t *testing.T) {
	const parent = `{"id":"folder","name":"詩歌投影片驗收","folder":{},"parentReference":{"driveId":"drive","driveType":"business","path":"/drives/drive/root:/Documents"}}`
	const receipt = `{"id":"remote","name":"測試.pptx","size":15,"file":{},"parentReference":{"driveId":"drive","id":"folder"}}`
	for _, mode := range []string{"created", "conflict", "lost", "wrong-receipt", "wrong-folder", "moved", "removed", "expired", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			g, _ := testDesk(t)
			g.sessions["another"] = g.sessions["other"]
			gets, puts := 0, 0
			s := &slidesDrive{drive: "drive", folder: "folder", label: "詩歌投影片驗收", credential: slideIdentity{}, drafts: make(map[string]slideDraft)}
			s.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme != "https" || r.Host != "graph.microsoft.com" || r.Header.Get("Authorization") != "Bearer synthetic" || r.Header.Get("Cookie") != "" {
					t.Fatal("credential boundary")
				}
				body, status := parent, 200
				const base = "/v1.0/drives/drive/items/folder"
				switch r.Method {
				case "GET":
					gets++
					if r.URL.Path != base || r.URL.RawQuery != "$select=id,name,folder,parentReference" {
						t.Fatal("unscoped folder check")
					}
					if mode == "moved" {
						body = strings.Replace(parent, "Documents", "Elsewhere", 1)
					}
					if mode == "wrong-folder" {
						body = strings.Replace(parent, "folder", "moved", 1)
					}
					if mode == "removed" {
						delete(g.sessions, "other")
					}
				case "PUT":
					puts++
					data, _ := io.ReadAll(r.Body)
					if r.URL.Path != base+":/測試.pptx:/content" || r.URL.Query().Get("@microsoft.graph.conflictBehavior") != "fail" || r.Header.Get("If-None-Match") != "*" || string(data) != "updated content" || r.GetBody != nil {
						t.Fatal("unsafe PUT")
					}
					status, body = 201, receipt
					switch mode {
					case "conflict":
						status = 409
					case "lost":
						return nil, ErrUnavailable
					case "wrong-receipt":
						body = strings.Replace(receipt, "drive\"", "other\"", 1)
					}
				default:
					t.Fatal("unexpected graph operation")
				}
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			call := func(cookie, path, data string, status int) string {
				r := splitRequest(deskPath+"/"+path, cookie, data)
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != status || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
					t.Fatalf("%s %d want %d", path, w.Code, status)
				}
				return w.Body.String()
			}
			call("other", "slides", "{}", 403)
			g.desk.slides = s
			call("session", "slides", "{}", 403)
			call("other", "slides", `{"id":"x","title":"A","drive":"evil"}`, 400)
			const ask = `{"question":"fixture document","format":"pptx"}`
			var a answer
			if json.Unmarshal([]byte(call("session", "ask", ask, 200)), &a) != nil || a.CanPublish {
				t.Fatal("staff received offer")
			}
			if json.Unmarshal([]byte(call("other", "ask", ask, 200)), &a) != nil || a.File == nil || !a.CanPublish {
				t.Fatal("no draft")
			}
			id := a.File.ID
			request := func(name string) string { return fmt.Sprintf(`{"id":%q,"title":%q}`, id, name) }
			for _, name := range []string{"../else", "folder/a", "測試.pptx", "CON", "a%2f", "a\nb", "x\u202eye", "_vti_", ""} {
				call("other", "slides", request(name), 400)
			}
			body := request("測試")
			call("another", "slides", body, 409)
			call("other", "slides", strings.Replace(body, id, opaque()+".pptx", 1), 409)
			var preview struct {
				Ticket, Name, Folder string
				Bytes                int
			}
			if json.Unmarshal([]byte(call("other", "slides", body, 200)), &preview) != nil || preview.Ticket == "" || preview.Name != "測試.pptx" || preview.Bytes != 15 || preview.Folder != s.label || gets+puts != 0 {
				t.Fatal("preview side effect")
			}
			confirm := strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"ticket":%q}`, preview.Ticket)
			call("other", "slides", strings.Replace(confirm, "測試", "改名", 1), 409)
			call("another", "slides", confirm, 409)
			if mode == "expired" {
				for k, d := range s.drafts {
					d.expires = time.Now().Add(-time.Second)
					s.drafts[k] = d
				}
			}
			if mode == "deleted" {
				call("other", "delete", fmt.Sprintf(`{"ids":[%q]}`, id), 200)
			}
			if mode == "deleted" || mode == "expired" {
				call("other", "slides", confirm, 409)
				if gets+puts != 0 {
					t.Fatal("expired or deleted file access")
				}
				return
			}
			if mode == "removed" {
				call("other", "slides", confirm, 403)
				if gets != 1 || puts != 0 {
					t.Fatal("stale admin")
				}
				return
			}
			result := call("other", "slides", confirm, 200)
			want, writes := mode, 1
			switch mode {
			case "wrong-folder", "moved":
				want, writes = "blocked", 0
			case "lost", "wrong-receipt":
				want = "unknown"
			}
			call("other", "slides", confirm, 409)
			if gets != 1 || puts != writes || result != fmt.Sprintf("{\"outcome\":%q}\n", want) {
				t.Fatalf("outcome %s gets %d puts %d", result, gets, puts)
			}
		})
	}
}

func TestSlidesConcurrentConfirm(t *testing.T) {
	s := &slidesDrive{drafts: make(map[string]slideDraft)}
	s.offer("session", "admin", "file", [32]byte{})
	p, _ := s.take("session", "admin", "file", "abc", "")
	var n atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, ok := s.take("session", "admin", "file", "abc", p.ticket); ok {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatal("not single-use")
	}
}
