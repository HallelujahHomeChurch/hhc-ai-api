package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os/exec"
	"time"
)

// The existing document RPC is handled locally without a listening service.
// All payloads remain on stdin/stdout; the child has no inherited secrets.
type documentTransport struct {
	base http.RoundTripper
	slot chan struct{}
}

func (t documentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "127.0.0.1:8084" {
		return t.base.RoundTrip(r)
	}
	if r.Body == nil {
		return nil, ErrUnavailable
	}
	defer r.Body.Close()
	if r.Method != http.MethodPost || r.URL.Scheme != "http" || r.URL.RawQuery != "" ||
		r.Header.Get("Content-Type") != "application/json" || r.ContentLength <= 0 || r.ContentLength > 12<<20 {
		return nil, ErrUnavailable
	}
	var args []string
	switch r.URL.Path {
	case "/convert":
		args = []string{"-IB", "/worker/convert.py"}
	case "/weekly/query":
		if r.ContentLength > (maxFile+2)/3*4+256 {
			return nil, ErrUnavailable
		}
		args = []string{"-IB", "/worker/serve.py", "--weekly-query"}
	default:
		return nil, ErrUnavailable
	}
	select {
	case t.slot <- struct{}{}:
		defer func() { <-t.slot }()
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/local/bin/python", args...)
	cmd.Env = []string{}
	cmd.Dir = "/worker"
	cmd.Stdin = r.Body
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ErrUnavailable
	}
	if err = cmd.Start(); err != nil {
		stdout.Close()
		return nil, ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(stdout, (12<<20)+1))
	if err != nil || len(raw) > 12<<20 {
		cancel()
	}
	if wait := cmd.Wait(); err != nil || wait != nil || len(raw) == 0 || len(raw) > 12<<20 {
		return nil, ErrUnavailable
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw))}, nil
}
