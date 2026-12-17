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
)

var owner = map[string]string{
	"translation": "CMS", "summary": "CMS", "recognition": "PDF", "classification": "PDF", "assistant": "ASSISTANT", "line": "LINE",
}
var outputs = map[string]int64{"translation": 16384, "summary": 4096, "recognition": 16384, "classification": 4096, "assistant": 256, "line": 2048}
var validToken = regexp.MustCompile(`^[a-zA-Z0-9_.~-]{32,256}$`)

func (t tariff) valid() bool {
	for _, v := range []*int64{t.CachedInputMicrosPerMillion, &t.CacheWriteMicrosPerMillion, &t.CacheWriteLongMicrosPerMillion} {
		if v != nil && (*v < 0 || *v > 1e9) {
			return false
		}
	}
	return modelName.MatchString(t.Model) && t.InputMicrosPerMillion > 0 && t.InputMicrosPerMillion <= 1e9 && t.OutputMicrosPerMillion > 0 && t.OutputMicrosPerMillion <= 1e9
}
func configure(env func(string) string, l ledger) (*service, error) {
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
	azKey := env("AI_AZURE_API_KEY")
	if shared == azKey || strings.TrimSpace(env("AI_AZURE_POLICY")) == "" {
		return nil, ErrUnavailable
	}
	for work, cfg := range plans {
		caller := owner[work]
		token := env("AI_" + caller + "_TOKEN")
		if caller == "" || !validToken.MatchString(token) || token == shared || token == azKey || seen[token] != "" && seen[token] != caller || !cfg.OpenAI.valid() || !cfg.Azure.valid() || cfg.MaxOutput < 1 || cfg.MaxOutput > outputs[work] || (work != "translation" && work != "summary" && cfg.MaxOutput != outputs[work]) {
			return nil, ErrUnavailable
		}
		seen[token] = caller
		if work == "recognition" && cfg.OpenAI.Model != "gpt-6.1-terra-2026-10-26" {
			return nil, ErrUnavailable
		}
		client, err := Azure(env("AI_AZURE_ENDPOINT"), cfg.Azure.Model, azKey, env("AI_AZURE_POLICY"), nil).WithPrimary(env("AI_OPENAI_PROXY_URL"), shared, cfg.OpenAI.Model)
		if err != nil {
			return nil, ErrUnavailable
		}
		size := 4
		if caller == "PDF" {
			size = 1
		}
		routes[work] = route{cfg, token, client.send, make(chan struct{}, size)}
	}
	return &service{routes, l, caps}, nil
}
func run() error {
	dsn := os.Getenv("AI_DATABASE_URL")
	if dsn == "" {
		return ErrUnavailable
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(4)
	d := database{db}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if len(os.Args) > 1 {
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
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/healthz" {
			w.WriteHeader(204)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/readyz" {
			c, stop := context.WithTimeout(r.Context(), 2*time.Second)
			defer stop()
			if _, err := db.ExecContext(c, "SELECT 1 FROM ai_budget,ai_attempt LIMIT 0"); err != nil {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
			return
		}
		srv.ServeHTTP(w, r)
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
	if run() != nil {
		fmt.Fprintln(os.Stderr, "AI service unavailable")
		os.Exit(1)
	}
}
