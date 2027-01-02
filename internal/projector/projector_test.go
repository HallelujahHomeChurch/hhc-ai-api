package projector

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fixtureDevice struct {
	mu                 sync.Mutex
	power, input, mute string
	writes             int
	wrongModel         bool
}

func (f *fixtureDevice) dial(_ context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_, _ = server.Write([]byte("PJLINK 0\r"))
		r := bufio.NewReader(server)
		for {
			line, err := r.ReadString('\r')
			if err != nil {
				return
			}
			fields := strings.Fields(strings.TrimSuffix(line, "\r"))
			if len(fields) != 2 {
				return
			}
			f.mu.Lock()
			response := "ERR2"
			cmd := fields[0]
			arg := fields[1]
			if arg == "?" {
				switch cmd {
				case "%1INF1":
					response = "EPSON"
				case "%1INF2":
					response = "EPSON L200SW"
					if f.wrongModel {
						response = "unknown"
					}
				case "%1POWR":
					response = f.power
				case "%1INST":
					response = "32 33"
				case "%1INPT":
					response = f.input
				case "%1AVMT":
					response = f.mute
				}
			} else {
				f.writes++
				switch cmd {
				case "%1POWR":
					f.power = arg
				case "%1INPT":
					f.input = arg
				case "%1AVMT":
					f.mute = arg
				}
				response = "OK"
			}
			f.mu.Unlock()
			if _, err := server.Write([]byte(cmd + "=" + response + "\r")); err != nil {
				return
			}
		}
	}()
	return client, nil
}
func fixture(t *testing.T) (*Controller, *fixtureDevice) {
	t.Helper()
	c, err := New(map[string]Device{"left": {"10.1.2.10", "02:00:00:00:00:01", "EPSON L200SW"}, "center": {"10.1.2.11", "02:00:00:00:00:02", "EPSON L635SU/L630SU"}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixtureDevice{power: "1", input: "32", mute: "30"}
	c.dial = f.dial
	c.neighbor = func(context.Context, string, string) bool { return true }
	return c, f
}
func TestDeviceControl(t *testing.T) {
	c, f := fixture(t)
	for _, tc := range []struct {
		tool                           string
		args                           Args
		wantPower, wantInput, wantMute string
	}{
		{Status, Args{Target: "left"}, "on", "32", "30"},
		{Input, Args{Target: "left", Input: "33"}, "on", "33", "30"},
		{Mute, Args{Target: "left", Mute: "on"}, "on", "33", "31"},
		{Mute, Args{Target: "left", Mute: "off"}, "on", "33", "30"},
		{PowerOff, Args{Target: "left"}, "standby", "", ""},
		{PowerOn, Args{Target: "left"}, "on", "", ""},
	} {
		expected := ""
		if tc.tool != Status {
			before, err := c.Run(t.Context(), Status, Args{Target: tc.args.Target}, "")
			if err != nil {
				t.Fatal(err)
			}
			expected = StateKey(before)
		}
		r, e := c.Run(t.Context(), tc.tool, tc.args, expected)
		if e != nil || r.Power != tc.wantPower || r.Input != tc.wantInput || r.Mute != tc.wantMute {
			t.Fatalf("%s: %#v %v", tc.tool, r, e)
		}
	}
	if f.writes != 5 {
		t.Fatalf("writes %d", f.writes)
	}
	if _, err := c.Run(t.Context(), PowerOff, Args{Target: "left"}, "standby\n\n\n32,33"); err == nil {
		t.Fatal("stale confirmation accepted")
	}
	if f.writes != 5 {
		t.Fatal("stale confirmation sent write")
	}
	if _, err := c.Run(t.Context(), Input, Args{Target: "left", Input: "99"}, ""); err == nil {
		t.Fatal("invalid input accepted")
	}
	if _, err := c.Run(t.Context(), Input, Args{Target: "left", Input: "11"}, ""); err == nil {
		t.Fatal("unlisted input accepted")
	}
	c.neighbor = func(context.Context, string, string) bool { return false }
	if _, err := c.Run(t.Context(), PowerOff, Args{Target: "left"}, ""); err == nil {
		t.Fatal("wrong hardware accepted")
	}
	if f.writes != 5 {
		t.Fatal("unexpected write")
	}
}
func TestMCPReadScopeAndReplay(t *testing.T) {
	c, f := fixture(t)
	read, write := strings.Repeat("a", 32), strings.Repeat("b", 32)
	h, err := Handler(c, []Credentials{{read, write}, {strings.Repeat("c", 32), strings.Repeat("d", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	connect := func(token string) *mcp.ClientSession {
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: clientTransport{http.DefaultTransport, srv.URL + "/mcp", token}}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	r := connect(read)
	defer r.Close()
	tools, err := r.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != Status {
		t.Fatalf("read scope: %v %v", tools, err)
	}
	req := Request{Args: Args{Target: "left"}, RequestID: uuid.NewString(), Expected: "on\n32\n30\n32,33", Expires: time.Now().Add(20 * time.Second).Format(time.RFC3339Nano)}
	if result, err := r.CallTool(t.Context(), &mcp.CallToolParams{Name: PowerOff, Arguments: req}); err == nil && (result == nil || !result.IsError) {
		t.Fatal("read scope wrote")
	}
	w := connect(write)
	defer w.Close()
	for i := 0; i < 2; i++ {
		res, e := w.CallTool(t.Context(), &mcp.CallToolParams{Name: PowerOff, Arguments: req})
		if e != nil || res == nil || res.IsError != (i == 1) {
			t.Fatalf("write %d: %#v %v", i, res, e)
		}
	}
	if f.writes != 1 {
		t.Fatal("replayed write")
	}
	if _, ok := ParseArgs(Status, json.RawMessage(`{"target":"left","target":"center"}`), false); ok {
		t.Fatal("duplicate input")
	}
	if _, ok := ParseArgs(Mute, json.RawMessage(`{"target":"left","mute":"audio"}`), false); ok {
		t.Fatal("unsupported mode")
	}
}
