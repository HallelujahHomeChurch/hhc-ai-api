package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	azpolicy "github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

var ErrUnavailable = errors.New("responses provider unavailable")
var modelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

type Client struct {
	azure, primary *responses.ResponseService
}
type Result struct {
	Body   []byte
	Status int
}

func validOrigin(u *url.URL) bool {
	return u != nil && u.Hostname() != "" && u.User == nil && (u.EscapedPath() == "" || u.EscapedPath() == "/") && !u.ForceQuery && u.RawQuery == "" && u.Fragment == ""
}

// Use a service directly so the SDK cannot inherit ambient API keys, custom
// headers, project IDs or endpoints from process environment variables.
func responseService(base string, client *http.Client, options ...option.RequestOption) *responses.ResponseService {
	private := *client
	if client == http.DefaultClient {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		private.Transport = tr
	}
	private.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s := responses.NewResponseService(append(options, option.WithBaseURL(base), option.WithHTTPClient(&private), option.WithMaxRetries(0))...)
	return &s
}

var errIdentity = errors.New("managed identity unavailable")
var azureOrigin = regexp.MustCompile(`^https://[a-z0-9][a-z0-9-]{0,62}\.openai\.azure\.com/?$`)

func Azure(endpoint, deployment string, cred azcore.TokenCredential, policy string) *Client {
	if cred == nil || !azureOrigin.MatchString(endpoint) || !modelName.MatchString(deployment) || !modelName.MatchString(policy) {
		return nil
	}
	base := strings.TrimSuffix(endpoint, "/") + "/openai/v1/"
	// Keep the v1 Responses endpoint unchanged. Resolve a short-lived Entra
	// credential only for this exact request, never for an OpenAI proxy call.
	auth := option.WithMiddleware(func(r *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		if r.Method != "POST" || (r.URL.String() != base+"responses" && r.URL.String() != base+"embeddings") {
			return nil, errIdentity
		}
		token, err := cred.GetToken(r.Context(), azpolicy.TokenRequestOptions{Scopes: []string{"https://cognitiveservices.azure.com/.default"}})
		if err != nil || token.Token == "" || !token.ExpiresOn.After(time.Now()) {
			return nil, errIdentity
		}
		if r.URL.String() == base+"embeddings" {
			r.Header.Del("x-policy-id")
		}
		r.Header.Set("Authorization", "Bearer "+token.Token)
		return next(r)
	})
	return &Client{azure: responseService(base, http.DefaultClient, auth, option.WithHeader("x-policy-id", policy))}
}

// WithPrimary requires a forward proxy. Never bypass it or send Azure headers
// through it. The origin and Responses path are fixed by this package.
func (c *Client) WithPrimary(proxy, key, model string) (*Client, error) {
	u, err := url.Parse(proxy)
	if c == nil || err != nil || !validOrigin(u) || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") || !modelName.MatchString(model) {
		return nil, ErrUnavailable
	}
	standard, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, ErrUnavailable
	}
	tr := standard.Clone()
	tr.Proxy = http.ProxyURL(u)
	tr.MaxConnsPerHost = 4
	tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	next := *c

	next.primary = responseService("https://api.openai.com/v1/", &http.Client{Transport: tr}, option.WithAPIKey(key))
	return &next, nil
}

func exhausted(result Result) bool {
	if result.Status != http.StatusTooManyRequests {
		return false
	}
	var envelope struct{ Error struct{ Code, Type string } }
	if json.Unmarshal(result.Body, &envelope) != nil {
		return false
	}
	switch envelope.Error.Code {
	case "insufficient_quota", "credit_balance_exhausted", "organization_usage_limit_exceeded", "organization_spend_limit_exceeded", "project_spend_limit_exceeded", "api_key_spend_limit_exceeded":
		return true
	case "":
		return envelope.Error.Type == "insufficient_quota"
	}
	return false
}

func (c *Client) send(ctx context.Context, provider string, body []byte) (Result, error) {
	svc := c.primary
	if provider == "azure" {
		svc = c.azure
	}
	return callAPI(ctx, svc, body, 4<<20, "responses")
}
func (c *Client) embed(ctx context.Context, provider string, body []byte) (Result, error) {
	svc := c.primary
	if provider == "azure" {
		svc = c.azure
	}
	return callAPI(ctx, svc, body, 1<<20, "embeddings")
}

func callAPI(ctx context.Context, svc *responses.ResponseService, body []byte, max int64, operation string) (Result, error) {
	result := Result{}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	// Bound even error bodies before the SDK reads or decodes them.
	limit := option.WithMiddleware(func(r *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		res, err := next(r)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, max+1))
		if err != nil || int64(len(data)) > max {
			return nil, ErrUnavailable
		}
		result.Body, result.Status = data, res.StatusCode
		res.Body = io.NopCloser(bytes.NewReader(data))
		return res, nil
	})
	var raw *http.Response
	opts := []option.RequestOption{option.WithRequestBody("application/json", body), option.WithResponseBodyInto(&raw), limit}
	var err error
	switch operation {
	case "images/generations":
		api := openai.NewImageService(svc.Options...)
		_, err = api.Generate(ctx, openai.ImageGenerateParams{}, opts...)
	case "embeddings":
		api := openai.NewEmbeddingService(svc.Options...)
		_, err = api.New(ctx, openai.EmbeddingNewParams{}, opts...)
	case "responses":
		_, err = svc.New(ctx, responses.ResponseNewParams{}, opts...)
	default:
		return result, ErrUnavailable
	}
	if raw != nil && raw.Body != nil {
		raw.Body.Close()
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if errors.Is(err, errIdentity) {
		return result, errIdentity
	}
	if result.Status == 0 || err != nil && result.Status < 400 {
		return result, ErrUnavailable
	}
	return result, nil
}
