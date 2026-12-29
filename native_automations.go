package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const admissionOrigin = "https://account-api.internal.gentleriver-81abd7bc.eastasia.azurecontainerapps.io"
const automationPrefix = "/api/v1/automations/"
const grantHeader = "X-HHC-Automation-Grant"
const stageHeader = "X-HHC-Automation-Stage"

var automationToken = regexp.MustCompile("^[a-f0-9]{64}$")
var automationRead = regexp.MustCompile("^(" + chatUUID + ")(/runs(/" + chatUUID + ")?)?$")
var automationWrite = regexp.MustCompile("^" + chatUUID + "/(update|toggle|run)$")
var automationDelete = regexp.MustCompile("^" + chatUUID + "/delete$")

type automationGrant struct {
	User  string `json:"userId"`
	Epoch int64  `json:"authVersion"`
	Role  string `json:"role"`
}

func (g *accessGate) admitAutomation(ctx context.Context, a automationGrant) int {
	id, err := uuid.Parse(a.User)
	if g.initial || !automationToken.MatchString(g.admissionToken) || err != nil || id == uuid.Nil || id.String() != a.User || a.Epoch < 1 || a.Role != "user" && a.Role != "admin" {
		return 403
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "userId": a.User, "authVersion": a.Epoch})
	req, _ := http.NewRequestWithContext(ctx, "POST", admissionOrigin+"/priv/account/v1/ai-webui/admission", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-HHC-Account-Service-Caller", "hhc-webui")
	req.Header.Set("X-HHC-Account-Service-Token", g.admissionToken)
	res, e := g.client.Do(req)
	if e != nil {
		return 503
	}
	defer res.Body.Close()
	if res.StatusCode == 401 {
		return 401
	}
	var auth struct {
		automationGrant
		Version int
		Allowed bool
	}
	body, e := io.ReadAll(io.LimitReader(res.Body, 1025))
	if e != nil || res.StatusCode != 200 || len(body) > 1024 || !strictChatDecode(body, &auth) || auth.Version != 1 || !auth.Allowed || auth.User != a.User || auth.Epoch != a.Epoch {
		return 503
	}
	if auth.Role != a.Role {
		return 401
	}
	return 200
}

// ServeHTTP already verified this server-held access JWT via Account /me.
// The private admission endpoint independently checks the extracted epoch.
func (g *accessGate) automationRoute(r *http.Request, v accessSession) bool {
	if g.admissionToken == "" || g.initial || r.Header.Get("Content-Encoding") != "" {
		return false
	}
	p := strings.TrimPrefix(r.URL.Path, automationPrefix)
	switch r.Method {
	case "GET":
		return p == "list" || p == "owners" || automationRead.MatchString(p)
	case "DELETE":
		return automationDelete.MatchString(p) && r.ContentLength == 0 && r.URL.RawQuery == ""
	case "POST":
		if r.URL.RawQuery != "" || r.ContentLength < 0 || r.ContentLength > 65536 || r.URL.ForceQuery {
			return false
		}
		if p == "create" || strings.HasSuffix(p, "/update") && automationWrite.MatchString(p) {
			return r.ContentLength > 0
		}
		if !automationWrite.MatchString(p) || r.ContentLength != 0 {
			return false
		}
		mode := r.Header.Get("X-HHC-Automation-Mode")
		if !automationToken.MatchString(r.Header.Get("X-HHC-Automation-Version")) {
			return false
		}
		if strings.HasSuffix(p, "/run") {
			return mode == "run"
		}
		if mode == "pause" {
			return true
		}
		parts := strings.Split(v.access, ".")
		if mode != "enable" || len(parts) != 3 {
			return false
		}
		data, e := base64.RawURLEncoding.DecodeString(parts[1])
		var c struct {
			Typ, Sub string
			Client   string `json:"client_id"`
			Version  int64  `json:"auth_version"`
			Exp      int64
		}
		if e != nil || json.Unmarshal(data, &c) != nil || c.Typ != "access" || c.Client != "hhc-webui" || c.Sub+"@staff.invalid" != v.user || time.Now().Unix() >= c.Exp {
			return false
		}
		a := automationGrant{c.Sub, c.Version, v.role}
		if g.admitAutomation(r.Context(), a) != 200 || g.session(r, false) != v {
			return false
		}
		r.Header.Set(grantHeader, v.role+":"+strconv.FormatInt(c.Version, 10))
		return true
	}
	return false
}

// Only the pinned local scheduler can mint this one-use capability. It
// re-reads the live owner, generation and pending run before consuming it.
func (g *accessGate) automationBridge(w http.ResponseWriter, r *http.Request) (string, []byte, bool) {
	reject := func(s int) (string, []byte, bool) { w.WriteHeader(s); return "", nil, false }
	keys := r.Header.Values(stageHeader)
	if g.admissionToken == "" || r.Method != "POST" || len(keys) != 1 || !nativeRunKey.MatchString(keys[0]) || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || nativeChildHeaders(r) {
		return reject(403)
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, 128*1024+1))
	if e != nil || len(raw) > 128*1024 {
		return reject(403)
	}
	req, _ := http.NewRequestWithContext(r.Context(), "POST", webuiLocal+automationPrefix+"hhc-validate", nil)
	req.Header.Set(stageHeader, keys[0])
	var proof struct {
		automationGrant
		Digest, Path, Model string
		Web                 bool
	}
	sum := sha256.Sum256(raw)
	if !g.read(req, &proof) || proof.Path != r.URL.Path || proof.Digest != hex.EncodeToString(sum[:]) {
		return reject(403)
	}
	if status := g.admitAutomation(r.Context(), proof.automationGrant); status != 200 {
		return reject(status)
	}
	if r.URL.Path == "/automation/check" {
		return reject(204)
	}
	var msg struct {
		Prompt string `json:"prompt"`
		Search bool   `json:"search"`
	}
	if _, ok := chatModel(proof.Model); !ok || !strictChatDecode(raw, &msg) || strings.TrimSpace(msg.Prompt) == "" {
		return reject(403)
	}
	policy, e := g.chatText(r.Context(), "", "")
	if e != nil {
		return reject(503)
	}
	payload := map[string]any{"model": proof.Model, "messages": []map[string]string{{"role": "system", "content": policy}, {"role": "user", "content": msg.Prompt}}}
	if msg.Search {
		if !proof.Web {
			return reject(403)
		}
		payload["parallel_tool_calls"] = false
		payload["tools"] = json.RawMessage(`[{"type":"function","function":{"name":"search_web","description":"Search public web pages when necessary. Use a public query without personal or confidential information.","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}}}]`)
	}
	body, _ := json.Marshal(payload)
	return proof.User + "@staff.invalid", body, true
}
