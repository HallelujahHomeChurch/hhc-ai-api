package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/google/uuid"
)

var owner = map[string]string{
	"translation": "CMS", "summary": "CMS", "recognition": "PDF", "classification": "PDF", "assistant": "ASSISTANT", "line": "LINE", "webui": "WEBUI", "evaluation": "EVAL", "embedding": "EMBEDDING",
}
var outputs = map[string]int64{"translation": 16384, "summary": 4096, "recognition": 16384, "classification": 4096, "assistant": 256, "line": 2048, "webui": 4096, "evaluation": 16384, "embedding": 0}
var validToken = regexp.MustCompile(`^[a-zA-Z0-9_.~-]{32,256}$`)

func (t tariff) valid(work string) bool {
	if work == "embedding" {
		// LINE reserves the same rate on both providers for the v1 embedding contract.
		return t.Model == embeddingModel && t.InputMicrosPerMillion == 20_000 && t.OutputMicrosPerMillion == 0 && t.CachedInputMicrosPerMillion == nil && t.CacheWriteMicrosPerMillion == 0 && t.CacheWriteLongMicrosPerMillion == 0
	}
	for _, v := range []*int64{t.CachedInputMicrosPerMillion, &t.CacheWriteMicrosPerMillion, &t.CacheWriteLongMicrosPerMillion} {
		if v != nil && (*v < 0 || *v > 1e9) {
			return false
		}
	}
	return modelName.MatchString(t.Model) && t.InputMicrosPerMillion > 0 && t.InputMicrosPerMillion <= 1e9 && t.OutputMicrosPerMillion > 0 && t.OutputMicrosPerMillion <= 1e9
}
func configure(env func(string) string, l ledger) (*service, error) {
	// Never discover a developer or CLI credential. Select this workload only.
	id := env("AZURE_CLIENT_ID")
	parsed, e := uuid.Parse(id)
	if e != nil || parsed == uuid.Nil || parsed.String() != id || env("AI_AZURE_API_KEY") != "" {
		return nil, ErrUnavailable
	}
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, ErrUnavailable
	}
	transport := tr.Clone()
	transport.Proxy = nil
	cred, e := azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{
		ID: azidentity.ClientID(id), ClientOptions: azcore.ClientOptions{Transport: &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}},
	})
	if e != nil {
		return nil, ErrUnavailable
	}
	return configureWithCredential(env, l, cred)
}

func configureWithCredential(env func(string) string, l ledger, cred azcore.TokenCredential) (*service, error) {
	caps := map[string]int64{}
	for _, p := range []string{"openai", "azure"} {
		n, e := strconv.ParseInt(env("AI_"+strings.ToUpper(p)+"_MONTHLY_MICROS"), 10, 64)
		if e != nil || n <= 0 || n > 1e15 {
			return nil, ErrUnavailable
		}
		caps[p] = n
	}
	var plans map[string]policy
	raw := env("AI_ROUTES_JSON")
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if !unique(json.NewDecoder(strings.NewReader(raw)), 0) || dec.Decode(&plans) != nil || dec.Decode(new(any)) != io.EOF || len(plans) == 0 {
		return nil, ErrUnavailable
	}
	routes := map[string]route{}
	seen := map[string]string{}
	shared := env("AI_OPENAI_API_KEY")
	if shared == "" || strings.TrimSpace(env("AI_AZURE_POLICY")) == "" {
		return nil, ErrUnavailable
	}
	chatSlots := make(chan struct{}, 4)
	_, enabled := plans["webui"]
	for _, tier := range chatTiers {
		cfg, exists := plans[tier.Key]
		if exists != enabled || exists && !tier.matches(cfg) {
			return nil, ErrUnavailable
		}
	}
	for key, cfg := range plans {
		work := key
		if key == "webui_terra" || key == "webui_sol" || key == "webui_astra" {
			work = "webui"
		}
		caller := owner[work]
		token := env("AI_" + caller + "_TOKEN")
		if caller == "" || !validToken.MatchString(token) || token == shared || token == env("AZURE_CLIENT_ID") || seen[token] != "" && seen[token] != caller || !cfg.OpenAI.valid(work) || !cfg.Azure.valid(work) || (work != "embedding" && cfg.MaxOutput < 1) || cfg.MaxOutput > outputs[work] || (work != "translation" && work != "summary" && cfg.MaxOutput != outputs[work]) {
			return nil, ErrUnavailable
		}
		seen[token] = caller
		if work == "recognition" && cfg.OpenAI.Model != "gpt-6.1-terra-2026-10-26" {
			return nil, ErrUnavailable
		}
		client, err := Azure(env("AI_AZURE_ENDPOINT"), cfg.Azure.Model, cred, env("AI_AZURE_POLICY")).WithPrimary(env("AI_OPENAI_PROXY_URL"), shared, cfg.OpenAI.Model)
		if err != nil {
			return nil, ErrUnavailable
		}
		size := 4
		if caller == "PDF" || caller == "EVAL" {
			size = 1
		}
		send := client.send
		if work == "embedding" {
			send = client.embed
		}
		slots := make(chan struct{}, size)
		if work == "webui" {
			slots = chatSlots
		}
		routes[key] = route{cfg, token, send, slots}
	}
	budget, err := parseBudget(env("AI_BUDGET_JSON"), caps, plans)
	if err != nil {
		return nil, err
	}
	if budget != nil {
		db, ok := l.(database)
		if !ok {
			return nil, ErrUnavailable
		}
		db.budget = budget
		l = db
	}
	return &service{routes, l, caps}, nil
}
func run() error {
	if len(os.Args) == 2 && os.Args[1] == "nas-ready" {
		return checkNASRelay()
	}
	if len(os.Args) == 2 && os.Args[1] == "webui-auth" {
		return webuiAccess()
	}
	dsn := os.Getenv("AI_DATABASE_URL")
	if dsn == "" {
		return ErrUnavailable
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(1)
	d := database{DB: db}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if len(os.Args) > 1 {
		db.SetMaxOpenConns(1)
		switch os.Args[1] {
		case "migrate":
			_, err = db.ExecContext(ctx, schema)
			return err
		case "report":
			v, e := d.report(ctx)
			if e != nil {
				return e
			}
			return json.NewEncoder(os.Stdout).Encode(v)
		default:
			return ErrUnavailable
		}
	}
	srv, err := configure(os.Getenv, d)
	if err != nil {
		return err
	}
	inference, err := nativeInferenceHandler(srv, os.Getenv)
	if err != nil {
		return err
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/healthz" {
			w.WriteHeader(204)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/readyz" {
			c, stop := context.WithTimeout(r.Context(), 2*time.Second)
			defer stop()
			if !d.workerReady(c) {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
			return
		}
		inference.ServeHTTP(w, r)
	})
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	server := &http.Server{Addr: ":" + port, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 130 * time.Second, IdleTimeout: 65 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0)}
	sig, done := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer done()
	exit := make(chan error, 1)
	go func() { exit <- server.ListenAndServe() }()
	select {
	case err := <-exit:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-sig.Done():
		stop, release := context.WithTimeout(context.Background(), 125*time.Second)
		defer release()
		return server.Shutdown(stop)
	}
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "image-ready" {
		status := "invalid"
		if len(os.Args) == 2 {
			status = imageReady(os.Getenv)
		}
		fmt.Println(status)
		if status != "model_match" {
			os.Exit(1)
		}
		return
	}
	if run() != nil {
		fmt.Fprintln(os.Stderr, "AI service unavailable")
		os.Exit(1)
	}
}
