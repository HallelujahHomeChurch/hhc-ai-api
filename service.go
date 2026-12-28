package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"github.com/google/uuid"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

type tariff struct {
	Model                                                      string
	InputMicrosPerMillion, OutputMicrosPerMillion              int64
	CachedInputMicrosPerMillion                                *int64
	CacheWriteMicrosPerMillion, CacheWriteLongMicrosPerMillion int64
}

type cacheUsage struct {
	Cached  int64 `json:"cached_tokens"`
	Written int64 `json:"cache_write_tokens"`
	Parts   struct {
		Short int64 `json:"ttl_30m_tokens"`
		Long  int64 `json:"ttl_12h_tokens"`
	} `json:"cache_write_tokens_details"`
}

func (t tariff) reserve(in, out int64) int64 {
	peak := max(t.InputMicrosPerMillion, t.CacheWriteMicrosPerMillion, t.CacheWriteLongMicrosPerMillion)
	if t.CachedInputMicrosPerMillion != nil {
		peak = max(peak, *t.CachedInputMicrosPerMillion)
	}
	return (in*peak + out*t.OutputMicrosPerMillion + 999999) / 1000000
}
func (t tariff) charge(in, out int64, d cacheUsage) (int64, bool) {
	if d.Cached < 0 || d.Cached > in || d.Written < 0 || d.Written > in-d.Cached || d.Parts.Short < 0 || d.Parts.Short > d.Written || d.Parts.Long != d.Written-d.Parts.Short {
		return 0, false
	}
	read, short, long := t.InputMicrosPerMillion, t.CacheWriteMicrosPerMillion, t.CacheWriteLongMicrosPerMillion
	if t.CachedInputMicrosPerMillion != nil {
		read = *t.CachedInputMicrosPerMillion
	}
	if short == 0 {
		short = t.InputMicrosPerMillion
	}
	if long == 0 {
		long = short
	}
	return ((in-d.Cached-d.Written)*t.InputMicrosPerMillion + d.Cached*read + d.Parts.Short*short + d.Parts.Long*long + out*t.OutputMicrosPerMillion + 999999) / 1000000, true
}

type policy struct {
	OpenAI, Azure tariff
	MaxOutput     int64
}
type route struct {
	policy
	token string
	send  func(context.Context, string, []byte) (Result, error)
	slots chan struct{}
}
type service struct {
	routes map[string]route
	ledger ledger
	caps   map[string]int64
}

func reject(w http.ResponseWriter, code int) {
	w.WriteHeader(code)
	io.WriteString(w, `{"error":{"message":"AI request unavailable","type":"request_failed"}}`)
}
func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-AI-Outcome", "unbilled")
	work := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/priv/v1/"), "/responses")
	suffix := "/responses"
	if r.URL.Path == "/priv/v1/embedding/embeddings" {
		work = "embedding"
		suffix = "/embeddings"
	} else if work == "embedding" {
		reject(w, 404)
		return
	}
	models := r.Method == "GET" && r.URL.EscapedPath() == uiBase+"/models"
	dispatch := r.Method == "POST" && r.URL.EscapedPath() == dispatchAPI
	chat := dispatch || r.Method == "POST" && r.URL.EscapedPath() == uiBase+"/chat/completions"
	webuiVector := r.Method == "POST" && r.URL.EscapedPath() == uiBase+"/embeddings"
	usage := r.Method == "GET" && r.URL.EscapedPath() == uiBase+"/usage"
	worker := r.Method == "POST" && r.URL.EscapedPath() == workerAPI
	if models || chat || webuiVector || usage || worker {
		work = "webui"
	} else if strings.HasPrefix(work, "webui") {
		reject(w, 404)
		return
	}
	rt, ok := s.routes[work]
	if !ok || (!models && !chat && !webuiVector && !usage && !worker && (r.Method != "POST" || r.URL.EscapedPath() != "/priv/v1/"+work+suffix)) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		reject(w, 404)
		return
	}
	if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+rt.token)) != 1 {
		reject(w, 403)
		return
	}
	actor := ""
	if values := r.Header.Values("X-HHC-AI-Actor"); len(values) != 0 {
		if (!chat && !webuiVector) || len(values) != 1 || !ownerPrefix.MatchString(values[0]) {
			reject(w, 400)
			return
		}
		actor = values[0]
	}
	if worker {
		s.serveWorker(w, r)
		return
	}
	if usage {
		s.serveUsage(w, r)
		return
	}
	if models {
		json.NewEncoder(w).Encode(modelList())
		return
	}
	if chat || webuiVector {
		r.Header.Set("X-Request-ID", uuid.NewString())
	}
	if webuiVector {
		vector, ok := s.routes["embedding"]
		if !ok {
			reject(w, 503)
			return
		}
		// Retain WebUI authorization, slots and ledger workload.
		rt.policy, rt.send = vector.policy, vector.send
	}
	twoPhase := work == "line" || work == "embedding"
	matches := func(k, v string) bool { return len(r.Header.Values(k)) == 1 && r.Header.Get(k) == v }
	if (twoPhase && (!matches("X-AI-Expected-OpenAI", rt.OpenAI.Model) || !matches("X-AI-Expected-Azure", rt.Azure.Model))) ||
		(work == "evaluation" && !matches("X-AI-Expected-Revision", rt.OpenAI.Model)) ||
		(work == "embedding" && !matches("X-AI-Embedding-Version", indexVersion)) {
		reject(w, 400)
		return
	}
	// Only the version-aware CMS may opt into a moving OpenAI alias.
	// Legacy recognition and offline evaluation keep exact model pinning.
	alias := len(r.Header.Values("X-AI-Recognition-Route")) != 0
	if alias && (work != "recognition" || !matches("X-AI-Recognition-Route", "terra-v2")) {
		reject(w, 400)
		return
	}
	continuation := len(r.Header.Values("X-AI-Continue")) > 0
	if continuation && (!twoPhase || len(r.Header.Values("X-AI-Continue")) != 1 || r.Header.Get("X-AI-Continue") != "azure") {
		reject(w, 400)
		return
	}
	id := r.Header.Get("X-Request-ID")
	u, err := uuid.Parse(id)
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || u.Version() != 4 || id != u.String() || len(r.Header.Values("X-Request-ID")) != 1 || kind != "application/json" || r.Header.Get("Content-Encoding") != "" {
		reject(w, 400)
		return
	}
	select {
	case rt.slots <- struct{}{}:
		defer func(slots chan struct{}) { <-slots }(rt.slots)
	default:
		reject(w, 429)
		return
	}
	max := int64(1 << 20)
	timeout := 40 * time.Second
	switch work {
	case "webui":
		max = 2 << 20
	case "assistant":
		max = 32 << 10
		timeout = 6 * time.Second
	case "embedding":
		max = 64 << 10
	case "recognition", "evaluation":
		max = 24 << 20
		timeout = 90 * time.Second
	}
	if webuiVector {
		max = 64 << 10
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err != nil {
		reject(w, 413)
		return
	}
	stream := false
	var tier chatTier
	if chat {
		raw, stream, tier = chatPayload(raw, rt.MaxOutput, dispatch)
		selected, exists := s.routes[tier.Key]
		if !exists || selected.token != rt.token || selected.slots != rt.slots {
			reject(w, 400)
			return
		}
		rt = selected
	}
	var m map[string]any
	var out int64
	if webuiVector {
		m = webuiVectorRequest(raw)
	} else {
		m, out = validate(raw, work, rt.MaxOutput)
	}
	if m == nil {
		reject(w, 400)
		return
	}
	if dispatch {
		if actor == "" || stream || tier.Key != "webui" || len(raw) > 128<<10 || out > 512 {
			reject(w, 400)
			return
		}
		setDispatchTool(m)
	}
	var binding []byte
	if twoPhase {
		mac := hmac.New(sha256.New, []byte(rt.token))
		mac.Write([]byte(id))
		mac.Write(raw)
		binding = mac.Sum(nil)
	}
	for _, provider := range []string{"openai", "azure"} {
		if continuation && provider == "openai" {
			continue
		}
		price := rt.OpenAI
		expectedModel := rt.OpenAI.Model
		if alias && provider == "openai" {
			price.Model = "gpt-6.1-terra"
			expectedModel = price.Model
		}
		if provider == "azure" {
			price = rt.Azure
		}
		m["model"] = price.Model
		payload, err := json.Marshal(m)
		if err != nil {
			reject(w, 400)
			return
		}
		a := attempt{id, provider, work, price.Model, price.reserve(reserveInput(work, rt.OpenAI.Model, m, len(payload)), out), s.caps[provider], binding, actor}
		switch err := s.ledger.reserve(ctx, a); err {
		case nil:
		case errCap:
			reject(w, 429)
			return
		case errExpired:
			reject(w, 410)
			return
		case errDuplicate:
			w.Header().Del("X-AI-Outcome")
			reject(w, 409)
			return
		default:
			reject(w, 503)
			return
		}
		w.Header().Del("X-AI-Outcome")
		result, callErr := rt.send(ctx, provider, payload)
		state := "unknown"
		var cost, in, used int64
		var envelope struct {
			Usage struct {
				Details cacheUsage `json:"input_tokens_details"`
				Input   *int64     `json:"input_tokens"`
				Output  *int64     `json:"output_tokens"`
			}
			Model string
		}
		if (work == "embedding" || webuiVector) && callErr == nil && result.Status == 200 {
			if tokens, ok := vectorUsage(result.Body, len(m["input"].([]any))); ok && tokens <= 100_000_000 {
				in = tokens
				cost = price.reserve(in, 0)
				state = "settled"
			}
		} else if callErr == errIdentity {
			state = "rejected"
		} else if callErr == nil && exhausted(result) {
			state = "exhausted"
		} else if callErr == nil && result.Status == 200 && json.Unmarshal(result.Body, &envelope) == nil && envelope.Usage.Input != nil && envelope.Usage.Output != nil {
			in, used = *envelope.Usage.Input, *envelope.Usage.Output
			if in >= 0 && used >= 0 && in+used > 0 && in <= 100_000_000 && used <= 100_000_000 {
				if v, ok := price.charge(in, used, envelope.Usage.Details); ok {
					state = "settled"
					cost = v
				}
			} else {
				in = 0
				used = 0
			}
		} else if callErr == nil && (result.Status == 429 || result.Status == 401 || result.Status == 403) {
			state = "rejected"
		}
		finalize, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		err = s.ledger.finish(finalize, a, state, in, used, cost, result.Status)
		stop()
		if err != nil || ctx.Err() != nil {
			reject(w, 503)
			return
		}
		if state == "exhausted" || state == "rejected" {
			w.Header().Set("X-AI-Outcome", "unbilled")
		}
		if state == "exhausted" && provider == "openai" {
			if twoPhase {
				w.Header().Set("X-AI-Continue", "azure")
				reject(w, 409)
				return
			}
			continue
		}
		if state != "settled" || cost > a.Reserve || used > out {
			reject(w, 502)
			return
		}
		// Azure can echo the deployment name instead of a dated model. The
		// CMS release checks this exact deployment, revision and NoAutoUpgrade.
		pinnedDeployment := alias && provider == "azure" && price.Model == "hhc-bulletin-ai" && envelope.Model == price.Model
		if (work == "recognition" || work == "evaluation") && envelope.Model != expectedModel && !pinnedDeployment {
			reject(w, 502)
			return
		}
		if dispatch {
			writeDispatch(w, result.Body)
			return
		}
		if chat {
			writeChat(w, result.Body, id, tier.ID, stream, in, used, m)
			return
		}
		if webuiVector {
			var ok bool
			result.Body, ok = webuiVectorResponse(result.Body, len(m["input"].([]any)))
			if !ok {
				reject(w, 502)
				return
			}
		}
		w.Header().Set("X-AI-Provider", provider)
		w.Header().Set("X-AI-Model", price.Model)
		w.Write(result.Body)
		return
	}
}
