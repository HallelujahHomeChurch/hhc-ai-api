package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
)

func workerStoreFixture(t *testing.T, serve http.HandlerFunc) workerStore {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ai-worker-state/workers/v1/laptop-audio.json" || (r.Method != "PUT" && r.Method != "GET") {
			t.Errorf("unexpected operation %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		serve(w, r)
	}))
	t.Cleanup(srv.Close)
	client, err := azblob.NewClientWithNoCredential(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return newWorkerStore(blobStore{client})
}

func TestWorkerStoreCompareAndSwap(t *testing.T) {
	var current string
	var state []byte
	var lock sync.Mutex
	s := workerStoreFixture(t, func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if r.Method == "GET" {
			if current == "" {
				w.Header().Set("x-ms-error-code", "BlobNotFound")
				w.WriteHeader(404)
				return
			}
			w.Header().Set("ETag", current)
			w.Write(state)
			return
		}
		create, update := r.Header.Get("If-None-Match"), r.Header.Get("If-Match")
		if !(create == "*" && update == "" && current == "") && !(create == "" && update == current && current != "") {
			w.Header().Set("x-ms-error-code", "ConditionNotMet")
			w.WriteHeader(412)
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		state = b
		current = `"first"`
		if update != "" {
			current = `"second"`
		}
		w.Header().Set("ETag", current)
		w.WriteHeader(http.StatusCreated)
	})
	ctx := t.Context()
	if b, tag, err := s.load(ctx); err != nil || tag != "" || b != nil {
		t.Fatal("expected missing state", err)
	}
	data := bytes.Repeat([]byte{'a'}, maxWorkerState)
	if err := s.save(ctx, data, ""); err != nil {
		t.Fatal(err)
	}
	if s.save(ctx, data, "") == nil {
		t.Fatal("lost initial race")
	}
	raw, tag, err := s.load(ctx)
	if err != nil || tag != `"first"` || !bytes.Equal(data, raw) {
		t.Fatal("readback", err, tag)
	}
	if err := s.save(ctx, []byte("updated"), tag); err != nil {
		t.Fatal(err)
	}
	if s.save(ctx, data, tag) == nil {
		t.Fatal("stale write")
	}
	if raw, tag, err := s.load(ctx); err != nil || tag != `"second"` || string(raw) != "updated" {
		t.Fatal("overwrite after stale update", err, tag)
	}
}

func TestWorkerStoreInvalidState(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		code int
		etag string
		size int
	}{
		{404, "", 0}, {200, "", 1}, {200, "*", 1}, {200, `"tag"`, 0}, {200, `"tag"`, maxWorkerState + 1},
	} {
		s := workerStoreFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				t.Error("invalid write reached storage")
			}
			w.Header().Set("ETag", tc.etag)
			if tc.code == 404 {
				w.Header().Set("x-ms-error-code", "ContainerNotFound")
			}
			w.WriteHeader(tc.code)
			w.Write(make([]byte, tc.size))
		})
		if b, tag, err := s.load(ctx); err == nil || b != nil || tag != "" {
			t.Fatal("invalid read", tc)
		}
		if (tc.etag != "" || tc.size == 0) && s.save(ctx, make([]byte, tc.size), tc.etag) == nil {
			t.Fatal("invalid write", tc)
		}
	}
}
