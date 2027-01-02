package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/HallelujahHomeChurch/hhc-ai-api/internal/projector"
)

const nativeDelegateURL = "https://account-api.internal.gentleriver-81abd7bc.eastasia.azurecontainerapps.io/priv/account/v1/ai-webui/delegate"

type nativeMCPConfig struct {
	auth         *nativeInference
	printPreview bool
	weeklyRead   bool
	weeklyPath   string
	delivery     *printDelivery
	projectors   *projector.Client
	mu           sync.Mutex
	workers      map[string]nativeMCPPrincipal
	connections  map[string]nativeConnectionPending
	credentials  map[string]nativeCredentialPending
}

type nativeOIDCBinding struct {
	subject, sid, nativeUserID, nativeUserRole string
	authVersion                                int64
}

func (g *accessGate) initNativeMCP(env func(string) string) error {
	projectors, err := loadProjector(env)
	if err != nil {
		return err
	}
	profile := env("HHC_WORKER_PRINT_PROFILE")
	if profile != "" && (!ownerPrefix.MatchString(profile) || g.worker == nil || env("WEBUI_MCP_NATIVE_OIDC") != "true" ||
		env("WEBUI_MCP_PRINT_PREVIEW") != "true" || g.nas == nil || g.nas.ro == nil || env("PRINT_RELAY_IP") != "" || env("PRINT_C_PROFILE") != "") {
		return ErrUnavailable
	}
	weekly := env("HHC_WEEKLY_READ_ENABLED")
	weeklyPath := env("HHC_WEEKLY_NAS_PATH")
	if weekly != "" && weekly != "false" && weekly != "true" || (weekly == "true") != (weeklyPath != "") {
		return ErrUnavailable
	}
	switch env("WEBUI_MCP_NATIVE_OIDC") {
	case "", "false":
		if weekly == "true" {
			return ErrUnavailable
		}
		return nil
	case "true":
	default:
		return ErrUnavailable
	}
	if weekly == "true" && (g.desk == nil || g.desk.client == nil || g.nas == nil || g.nas.ro == nil ||
		!slices.Contains(g.nas.ro.roots, weeklyNASRoot) || !validWeeklyNASPath(weeklyPath)) {
		return ErrUnavailable
	}
	jwtSecret, admission := env("AI_WEBUI_NATIVE_JWT_SECRET"), env("AI_WEBUI_ACCOUNT_ADMISSION_TOKEN")
	if !validToken.MatchString(jwtSecret) || !validToken.MatchString(admission) || jwtSecret == admission || g.client == nil {
		return ErrUnavailable
	}
	for _, secret := range []string{jwtSecret, admission} {
		if secret == g.secret || g.desk != nil && secret == g.desk.token || g.worker != nil && secret == g.worker.token {
			return ErrUnavailable
		}
	}
	delivery, err := printTransport(env)
	if err != nil {
		return err
	}
	if profile != "" {
		g.worker.print = &workerPrinter{profile: profile}
	}
	g.nativeOIDC = &nativeMCPConfig{projectors: projectors, weeklyPath: weeklyPath, weeklyRead: weekly == "true", delivery: delivery, printPreview: env("WEBUI_MCP_PRINT_PREVIEW") == "true", auth: &nativeInference{userJWTSecret: jwtSecret, admissionToken: admission, client: g.client}, workers: map[string]nativeMCPPrincipal{}, connections: map[string]nativeConnectionPending{}, credentials: map[string]nativeCredentialPending{}}
	return nil
}

// Account has already verified the exact access token, native client, live
// refresh family and current role via UserInfo. The additional session binding
// is extracted from that same token solely to isolate NAS and confirmations.
type nativeAccessPayload struct {
	Sub, Sid, Typ, Iss, Role string
	ClientID                 string `json:"client_id"`
	AuthVersion              int64  `json:"auth_version"`
	Aud                      json.RawMessage
	Exp                      int64
	Act                      struct{ Sub string }
}

func nativePayload(access string) (nativeAccessPayload, bool) {
	var claims nativeAccessPayload
	parts := strings.Split(access, ".")
	if len(parts) != 3 {
		return claims, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &claims) != nil {
		return claims, false
	}
	return claims, true
}
func nativeAudience(raw json.RawMessage, expected string) bool {
	var values []string
	if json.Unmarshal(raw, &values) == nil {
		return len(values) == 1 && values[0] == expected
	}
	var value string
	return json.Unmarshal(raw, &value) == nil && value == expected
}
func nativeOIDCSession(access string, verified nativeAccountUser) (nativeOIDCBinding, time.Time, bool) {
	claims, ok := nativePayload(access)
	if !ok || claims.Sub != verified.Subject || !nativeCanonicalSubject(claims.Sid) || claims.Typ != "access" || claims.ClientID != "hhc-webui-native" ||
		!nativeAudience(claims.Aud, "hhc-webui-native") || claims.AuthVersion != verified.AuthVersion || claims.Exp <= time.Now().Unix() {
		return nativeOIDCBinding{}, time.Time{}, false
	}
	return nativeOIDCBinding{subject: claims.Sub, sid: claims.Sid, authVersion: claims.AuthVersion}, time.Unix(claims.Exp, 0), true
}

func (g *accessGate) nativeOIDCPrincipal(r *http.Request) (nativeMCPPrincipal, bool) {
	if g.nativeOIDC == nil || nativeChildHeaders(r) || len(r.Header.Values("Cookie")) != 0 || len(r.Header.Values("X-HHC-AI-Actor")) != 0 {
		return nativeMCPPrincipal{}, false
	}
	access := nativeBearer(r.Header.Values("Authorization"))
	signed, ok := g.nativeOIDC.auth.signedSubject(r)
	if access == "" || !ok || signed == "" {
		return nativeMCPPrincipal{}, false
	}
	user, status := g.nativeOIDC.auth.accountUser(r.Context(), access)
	if status != 0 || user.Subject != signed {
		return nativeMCPPrincipal{}, false
	}
	binding, expiry, ok := nativeOIDCSession(access, user)
	// The signed official user JWT has already been HMAC-verified. Also
	// retain its WebUI subject for browser-only credential entry.
	native, nativeOK := nativePayload(r.Header.Get(nativeUserJWTHeader))
	if !ok || !nativeOK || !nativeCanonicalSubject(native.Sub) {
		return nativeMCPPrincipal{}, false
	}
	binding.nativeUserID, binding.nativeUserRole = native.Sub, native.Role
	hash := agentHash("native-mcp-oidc", binding.subject, binding.sid, binding.authVersion)
	p := nativeMCPPrincipal{g: g, cookie: hex.EncodeToString(hash[:]), session: accessSession{access: access, user: signed + "@staff.invalid", role: user.Role, expiry: expiry}, direct: &binding}
	return p, p.present()
}

func (p nativeMCPPrincipal) activeOIDC(ctx context.Context) bool {
	if ctx.Err() != nil || !p.present() {
		return false
	}
	user, status := p.g.nativeOIDC.auth.accountUser(ctx, p.session.access)
	return status == 0 && user.Subject == p.direct.subject && user.Role == p.session.role && user.AuthVersion == p.direct.authVersion && ctx.Err() == nil && p.present()
}

func (p nativeMCPPrincipal) nativeNASActive(k nasKey) func(context.Context) bool {
	if p.direct == nil {
		return p.g.nasActive(k, p.session)
	}
	return func(ctx context.Context) bool {
		if !p.g.nas.admits(p.session) || !p.active(ctx) {
			p.g.nas.revoke(k.cookie)
			return false
		}
		return true
	}
}

func (p nativeMCPPrincipal) delegatedAccess(ctx context.Context) string {
	if p.direct == nil {
		return p.session.access
	}
	if p.session.role != "admin" || !p.active(ctx) {
		return ""
	}
	a := p.g.nativeOIDC.auth
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, nativeDelegateURL, strings.NewReader(`{"version":1}`))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-HHC-Account-Service-Caller", "hhc-webui")
	req.Header.Set("X-HHC-Account-Service-Token", a.admissionToken)
	req.Header.Set("Authorization", "Bearer "+p.session.access)
	var result struct {
		Version int
		Access  string `json:"access_token"`
		Type    string `json:"token_type"`
		Expires int64  `json:"expires_in"`
		Scope   string
	}
	if a.readIdentity(req, &result) != 0 || result.Version != 1 || result.Type != "Bearer" || result.Expires <= 0 || result.Expires > 120 || result.Scope == "" || len(result.Access) > 8192 || result.Access == "" || strings.ContainsAny(result.Access, " \t\r\n,") || !p.active(ctx) {
		return ""
	}
	claims, ok := nativePayload(result.Access)
	if !ok || claims.Sub != p.direct.subject || claims.Sid != p.direct.sid || claims.AuthVersion != p.direct.authVersion || claims.Typ != "access" ||
		claims.ClientID != "hhc-webui-native" || !nativeAudience(claims.Aud, "hhc-api") || claims.Act.Sub != "hhc-webui" || claims.Exp <= time.Now().Unix() || claims.Exp > p.session.expiry.Unix() || claims.Exp > time.Now().Add(125*time.Second).Unix() {
		return ""
	}
	return result.Access
}

// Worker jobs keep only the legacy pseudonymous actor and a session digest in
// the existing queue. Until claim/first running, keep the short-lived native
// session in process memory; fail closed after restart, expiry or role change.
func (p nativeMCPPrincipal) rememberWorker(session string) bool {
	if p.direct == nil {
		return true
	}
	cfg := p.g.nativeOIDC
	cfg.mu.Lock()
	defer cfg.mu.Unlock()
	for key, grant := range cfg.workers {
		if !grant.present() {
			delete(cfg.workers, key)
		}
	}
	if len(cfg.workers) >= 512 && cfg.workers[session].direct == nil {
		return false
	}
	cfg.workers[session] = p
	return true
}

func (g *accessGate) workerOIDCAdmin(ctx context.Context, j splitJob) bool {
	cfg := g.nativeOIDC
	if cfg == nil {
		return false
	}
	cfg.mu.Lock()
	p, ok := cfg.workers[j.Session]
	cfg.mu.Unlock()
	return ok && p.session.role == "admin" && j.Actor == g.workerActor(p.session) && p.active(ctx)
}

func (p nativeMCPPrincipal) workerRequest(ctx context.Context) *http.Request {
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://ai.alive.org.tw/hhc/agent/preview", nil)
	r.AddCookie(chatCookie(p.cookie))
	return r
}
func (p nativeMCPPrincipal) workerActive(ctx context.Context) bool {
	if p.session.role != "admin" || !p.active(ctx) {
		return false
	}
	if p.direct != nil {
		return true
	}
	return p.g.isCurrentAdmin(ctx, p.workerRequest(ctx), p.session)
}
func (p nativeMCPPrincipal) workerSession() string {
	return tabID(p.workerRequest(context.Background()))
}
