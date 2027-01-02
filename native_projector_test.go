package main

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HallelujahHomeChurch/hhc-ai-api/internal/projector"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestProjectorCatalogCompatibility(t *testing.T) {
	old := []byte(`[{"ID":"fixture"}]`)
	catalog, ok := decodeNativeCatalog(old)
	if !ok || len(catalog.Tools) != 1 || catalog.Tools[0].ID != "fixture" || catalog.Projectors != nil {
		t.Fatal("old catalog changed")
	}
	catalog, ok = decodeNativeCatalog([]byte(`{"Tools":[],"Projectors":{"Endpoint":"https://fixture.example/mcp","ReadToken":"test","ControlToken":"test","CA":"test"}}`))
	if !ok || catalog.Tools == nil || catalog.Projectors == nil {
		t.Fatal("projector profile missing")
	}
	if _, ok := decodeNativeCatalog([]byte(`{"Tools":[],"Tools":[],"Projectors":null}`)); ok {
		t.Fatal("duplicate catalog field")
	}
}

func TestNativeProjectorRoleDiscovery(t *testing.T) {
	host := httptest.NewTLSServer(http.NotFoundHandler())
	defer host.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: host.Certificate().Raw})
	client, err := projector.NewClient(host.URL+"/mcp", projector.Credentials{Read: strings.Repeat("r", 32), Control: strings.Repeat("w", 32)}, ca)
	if err != nil {
		t.Fatal(err)
	}
	g := &accessGate{nativeOIDC: &nativeMCPConfig{projectors: client}}
	for _, test := range []struct {
		role, child string
		count       int
	}{{"user", "", 1}, {"admin", "", 5}, {"admin", "child", 1}} {
		server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		g.nativeProjectorTools(server, nativeMCPPrincipal{g: g, direct: &nativeOIDCBinding{}, session: accessSession{role: test.role}, child: test.child})
		a, b := mcp.NewInMemoryTransports()
		session, err := server.Connect(t.Context(), a, nil)
		if err != nil {
			t.Fatal(err)
		}
		other, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(t.Context(), b, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools, err := other.ListTools(t.Context(), nil)
		if err != nil || len(tools.Tools) != test.count {
			t.Fatalf("role %s child %s: %v %v", test.role, test.child, tools, err)
		}
		other.Close()
		session.Close()
	}
}
