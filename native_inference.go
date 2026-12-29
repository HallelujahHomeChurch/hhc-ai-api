package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	nativeInferenceBase  = "/priv/v1/webui-native"
	nativeUserJWTHeader  = "X-OpenWebUI-User-Jwt"
	nativeUserInfoURL    = "https://account.alive.org.tw/api/account/v1/oauth/userinfo"
	nativeEligibilityURL = "https://account-api.internal.gentleriver-81abd7bc.eastasia.azurecontainerapps.io/priv/account/v1/ai-webui/eligibility"
)

// The native endpoint authenticates the official Open WebUI connection and
// hands an internally attributed request to the same private service, budget
// and ledger as the old WebUI connector. Its credential cannot use other routes.
type nativeInference struct {
	images         *nativeImages
	legacy         http.Handler
	legacyToken    string
	serviceToken   string
	userJWTSecret  string
	admissionToken string
	client         *http.Client
}

func nativeInferenceHandler(s *service, env func(string) string) (http.Handler, error) {
	token, jwtSecret, admission := env("AI_WEBUI_NATIVE_TOKEN"), env("AI_WEBUI_NATIVE_JWT_SECRET"), env("AI_WEBUI_ACCOUNT_ADMISSION_TOKEN")
	if token == "" && jwtSecret == "" && admission == "" && env("AI_WEBUI_NATIVE_IMAGES") == "" {
		return s, nil
	}
	webui, webuiOK := s.routes["webui"]
	_, embeddingOK := s.routes["embedding"]
	if !webuiOK || !embeddingOK || !validToken.MatchString(token) || !validToken.MatchString(jwtSecret) || !validToken.MatchString(admission) ||
		token == jwtSecret || token == admission || jwtSecret == admission {
		return nil, ErrUnavailable
	}
	for _, secret := range []string{token, jwtSecret, admission} {
		for _, r := range s.routes {
			if secret == r.token {
				return nil, ErrUnavailable
			}
		}
		if secret == env("AI_OPENAI_API_KEY") || secret == env("AZURE_CLIENT_ID") {
			return nil, ErrUnavailable
		}
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, ErrUnavailable
	}
	tr := transport.Clone()
	tr.Proxy = nil
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var images *nativeImages
	switch env("AI_WEBUI_NATIVE_IMAGES") {
	case "":
	case "true":
		provider, err := (&Client{}).WithPrimary(env("AI_OPENAI_PROXY_URL"), env("AI_OPENAI_API_KEY"), nativeImageModel)
		if err != nil {
			return nil, err
		}
		images = &nativeImages{s, provider}
	default:
		return nil, ErrUnavailable
	}
	return &nativeInference{images, s, webui.token, token, jwtSecret, admission, client}, nil
}

func nativeCanonicalSubject(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func nativePseudonym(value string) string {
	subject, ok := strings.CutSuffix(value, "@staff.invalid")
	if !ok || !nativeCanonicalSubject(subject) {
		return ""
	}
	return subject
}

func nativeBearer(values []string) string {
	if len(values) != 1 || len(values[0]) > 8192 || !strings.HasPrefix(values[0], "Bearer ") {
		return ""
	}
	token := strings.TrimPrefix(values[0], "Bearer ")
	if strings.ContainsAny(token, " \t\r\n,") {
		return ""
	}
	return token
}

// Exact v0.14.2 forwarded-identity JWT. The signed email is the dedicated
// HHC OIDC pseudo address, not the real email or a mutable display value.
func nativeSignedSubject(raw, secret string, now time.Time) string {
	if len(raw) > 8192 {
		return ""
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return ""
	}
	dec := base64.RawURLEncoding.Strict()
	signature, err := dec.DecodeString(parts[2])
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if err != nil || !hmac.Equal(signature, mac.Sum(nil)) {
		return ""
	}
	head, err := dec.DecodeString(parts[0])
	var header struct{ Alg, Typ string }
	if err != nil || !strictChatDecode(head, &header) || header.Alg != "HS256" || header.Typ != "JWT" {
		return ""
	}
	payload, err := dec.DecodeString(parts[1])
	var claims struct {
		Sub, Email, Name, Role, Iss string
		Iat, Exp                    int64
	}
	n := now.Unix()
	if err != nil || !strictChatDecode(payload, &claims) || claims.Iss != "open-webui" || !nativeCanonicalSubject(claims.Sub) ||
		(claims.Role != "admin" && claims.Role != "user") || claims.Iat <= 0 || claims.Iat > n+5 || claims.Exp <= n || claims.Exp < claims.Iat || claims.Exp-claims.Iat > 300 {
		return ""
	}
	return nativePseudonym(claims.Email)
}

func (a *nativeInference) signedSubject(r *http.Request) (string, bool) {
	for _, header := range []string{"X-OpenWebUI-User-Id", "X-OpenWebUI-User-Email", "X-OpenWebUI-User-Name", "X-OpenWebUI-User-Role"} {
		if len(r.Header.Values(header)) != 0 {
			// The native implementation falls back to plaintext on signing error.
			return "", false
		}
	}
	values := r.Header.Values(nativeUserJWTHeader)
	if len(values) == 0 {
		return "", len(r.Header.Values("X-OpenWebUI-Auth-Type")) == 0
	}
	if len(values) != 1 {
		return "", false
	}
	subject := nativeSignedSubject(values[0], a.userJWTSecret, time.Now())
	return subject, subject != ""
}

func (a *nativeInference) readIdentity(req *http.Request, target any) int {
	resp, err := a.client.Do(req)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return http.StatusUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return http.StatusServiceUnavailable
	}
	const limit = 16 << 10
	buf, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(buf) > limit || !unique(json.NewDecoder(bytes.NewReader(buf)), 0) || json.Unmarshal(buf, target) != nil {
		return http.StatusServiceUnavailable
	}
	return 0
}

type nativeAccountUser struct {
	Subject     string
	Role        string
	AuthVersion int64
}

func (a *nativeInference) accountSubject(ctx context.Context, access string) (string, int) {
	user, status := a.accountUser(ctx, access)
	return user.Subject, status
}

func (a *nativeInference) accountUser(ctx context.Context, access string) (nativeAccountUser, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, nativeUserInfoURL, nil)
	if err != nil {
		return nativeAccountUser{}, http.StatusServiceUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)
	var result struct {
		Sub, Email  string
		Verified    bool   `json:"email_verified"`
		Pseudonym   string `json:"hhc_webui_email"`
		AuthVersion int64  `json:"auth_version"`
		Roles       []string
	}
	if status := a.readIdentity(req, &result); status != 0 {
		return nativeAccountUser{}, status
	}
	if !nativeCanonicalSubject(result.Sub) || !result.Verified || result.Email == "" || result.Pseudonym != result.Sub+"@staff.invalid" || result.AuthVersion <= 0 ||
		len(result.Roles) != 1 || result.Roles[0] != "admin" && result.Roles[0] != "user" {
		return nativeAccountUser{}, http.StatusUnauthorized
	}
	return nativeAccountUser{Subject: result.Sub, Role: result.Roles[0], AuthVersion: result.AuthVersion}, 0
}

func (a *nativeInference) eligible(ctx context.Context, subject string) int {
	body, _ := json.Marshal(map[string]any{"version": 1, "userId": subject})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, nativeEligibilityURL, bytes.NewReader(body))
	if err != nil {
		return http.StatusServiceUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-HHC-Account-Service-Caller", "hhc-webui")
	req.Header.Set("X-HHC-Account-Service-Token", a.admissionToken)
	var result struct {
		Version int
		UserID  string `json:"userId"`
		Role    string
		Allowed bool
	}
	if status := a.readIdentity(req, &result); status != 0 {
		return status
	}
	if result.Version != 1 || result.UserID != subject || !result.Allowed || result.Role != "user" && result.Role != "admin" {
		return http.StatusUnauthorized
	}
	return 0
}

func (a *nativeInference) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != nativeInferenceBase && !strings.HasPrefix(r.URL.Path, nativeInferenceBase+"/") {
		a.legacy.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-AI-Outcome", "unbilled")
	if r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.IsAbs() {
		reject(w, http.StatusNotFound)
		return
	}
	suffix := strings.TrimPrefix(r.URL.Path, nativeInferenceBase)
	models := r.Method == http.MethodGet && suffix == "/models"
	chat := r.Method == http.MethodPost && suffix == "/chat/completions"
	vector := r.Method == http.MethodPost && suffix == "/embeddings"
	generate := a.images != nil && r.Method == http.MethodPost && suffix == "/images/generations"
	if !models && !chat && !vector && !generate {
		reject(w, http.StatusNotFound)
		return
	}
	if len(r.Header.Values("X-HHC-AI-Actor")) != 0 || len(r.Header.Values("Content-Encoding")) != 0 || models && (r.ContentLength != 0 || len(r.TransferEncoding) != 0) {
		reject(w, http.StatusBadRequest)
		return
	}
	access := nativeBearer(r.Header.Values("Authorization"))
	if access == "" {
		reject(w, http.StatusUnauthorized)
		return
	}
	signed, ok := a.signedSubject(r)
	if !ok {
		reject(w, http.StatusUnauthorized)
		return
	}
	serviceOnly := subtle.ConstantTimeCompare([]byte(access), []byte(a.serviceToken)) == 1
	subject := ""
	if vector || generate {
		// The native bearer is private to WebUI. Only embeddings permit
		// service-only requests. Images always require a signed, eligible user.
		if !serviceOnly || (generate && signed == "") {
			reject(w, http.StatusForbidden)
			return
		}
		subject = signed
		if subject != "" {
			if status := a.eligible(r.Context(), subject); status != 0 {
				reject(w, status)
				return
			}
		}
	} else if models && serviceOnly && signed == "" {
		// Service-only model discovery has no provider execution or user data.
	} else {
		if serviceOnly || signed == "" {
			reject(w, http.StatusForbidden)
			return
		}
		var status int
		subject, status = a.accountSubject(r.Context(), access)
		if status != 0 {
			reject(w, status)
			return
		}
		if signed != subject {
			reject(w, http.StatusForbidden)
			return
		}
	}
	var body io.Reader
	if !models {
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 || r.Body == nil {
			reject(w, http.StatusBadRequest)
			return
		}
		body = r.Body
		if chat {
			raw, valid := nativeReplayInput(body, true)
			if !valid {
				reject(w, http.StatusBadRequest)
				return
			}
			body = bytes.NewReader(raw)
		}
	}
	forward, err := http.NewRequestWithContext(r.Context(), r.Method, "http://native-inference"+uiBase+suffix, body)
	if err != nil {
		reject(w, http.StatusServiceUnavailable)
		return
	}
	forward.Header.Set("Authorization", "Bearer "+a.legacyToken)
	if !models {
		forward.Header.Set("Content-Type", "application/json")
		if subject != "" {
			attachActor(forward, subject+"@staff.invalid", a.legacyToken)
		}
	}
	if generate {
		a.images.generate(w, forward)
		return
	}
	a.legacy.ServeHTTP(w, forward)
}
