package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAgentBookingDecisionReceipt(t *testing.T) {
	const current = `"startsAt":"2026-12-20T01:00:00Z","endsAt":"2026-12-20T02:00:00Z"`
	const change = `"startsAt":"2026-12-21T01:00:00Z","endsAt":"2026-12-21T02:00:00Z"`
	const local = `"startsAt":"2026-12-21T09:00:00+08:00","endsAt":"2026-12-21T10:00:00+08:00"`
	for _, tc := range []struct {
		verb, applied string
		want          int
	}{
		{"approve", local, 200},
		{"approve", current, 502},
		{"reject", current, 200},
		{"reject", change, 502},
		{"approve", `"startsAt":"2026-12-21T01:00:00Z","endsAt":"2026-12-21T02:00:01Z"`, 502},
	} {
		a := agentSetup(t, "operations:reservations:read", "operations:reservations:approve")
		pending := change
		a.handle = func(r *http.Request) string {
			switch r.URL.Path {
			case "/api/operations/me/access":
				return `{"version":"1"}`
			case "/api/admin/operations/booking-queue":
				return `{"items":[{"reservationId":"booking","resourceId":"room","resourceName":"場地","version":2,"status":"approved","availableActions":["approve","reject"],` + current + `}]}`
			case "/api/admin/operations/resource-reservations/booking":
				return `{"id":"booking","resourceId":"room","version":2,"status":"approved","canReview":true,` + current + `,"pendingReschedule":{` + pending + `}}`
			case "/api/admin/operations/resource-reservations/booking/" + tc.verb:
				if r.Method != "POST" || r.Header.Get("If-Match") != `"2"` {
					t.Fatal("wrong booking mutation")
				}
				a.writes.Add(1)
				return `{"id":"booking","resourceId":"room","version":3,"status":"approved",` + tc.applied + `}`
			default:
				t.Fatalf("unexpected path %s", r.URL.Path)
				return ""
			}
		}
		in := agentInput{Tool: "bookings." + tc.verb, Values: map[string]string{"id": "booking"}}
		p := a.preview(in)
		pending = strings.Replace(change, "02:00:00", "02:15:00", 1)
		if code, _ := a.call("one", "confirm", p); code != 422 || a.writes.Load() != 0 {
			t.Fatal("changed proposal applied")
		}
		pending = `"startsAt":"invalid","endsAt":"2026-12-21T02:00:00Z"`
		if code, _ := a.call("one", "preview", in); code != 422 {
			t.Fatal("malformed proposed time accepted")
		}
		pending = change
		code, out := a.call("one", "preview", in)
		text := fmt.Sprint(out.arr("summary"))
		decision := map[string]string{"approve": "核准改期", "reject": "駁回改期"}[tc.verb]
		if code != 200 || !strings.Contains(text, "台北時間") || !strings.Contains(text, "12-20 09:00") || !strings.Contains(text, "12-21 09:00") || !strings.Contains(text, decision) {
			t.Fatalf("unclear decision: %s", text)
		}
		in.Ticket = out.str("ticket")
		if code, _ := a.call("one", "confirm", in); code != tc.want || a.writes.Load() != 1 {
			t.Fatalf("%s %s got %d want %d", tc.verb, tc.applied, code, tc.want)
		}
	}
}

func TestAgentRosterReceiptPreservesAssignments(t *testing.T) {
	a := agentSetup(t, "operations:resources:write")
	const before = `"memberIds":["first","second"],"resourceIds":["room","car"]`
	var after string
	a.handle = func(r *http.Request) string {
		switch r.URL.Path {
		case "/api/operations/me/access":
			return `{"version":"1"}`
		case "/api/admin/operations/booking-rosters":
			return `{"items":[{"id":"roster","name":"值班表","version":2,"memberCount":2}]}`
		case "/api/admin/operations/booking-rosters/roster":
			if r.Method == "GET" {
				return `{"id":"roster","name":"值班表","version":2,"memberCount":2,` + before + `}`
			}
			var body agentRow
			if r.Method != "PUT" || r.Header.Get("If-Match") != `"2"` || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 3 || body.str("name") != "新名稱" || fmt.Sprint(body.arr("memberIds")) != "[first second]" || fmt.Sprint(body.arr("resourceIds")) != "[room car]" {
				t.Fatal("wrong roster mutation")
			}
			return `{"id":"roster","name":"新名稱","version":3,"memberCount":2,` + after + `}`
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
			return ""
		}
	}
	for applied, want := range map[string]int{
		`"memberIds":["second","first"],"resourceIds":["car","room"]`:  200,
		`"memberIds":["first","unknown"],"resourceIds":["room","car"]`: 502,
		`"memberIds":["first","second"],"resourceIds":["car","car"]`:   502,
		`"memberIds":["first","second"]`:                               502,
	} {
		after = applied
		in := a.preview(agentInput{Tool: "rosters.update", Values: map[string]string{"id": "roster", "name": "新名稱"}})
		if code, _ := a.call("one", "confirm", in); code != want {
			t.Fatalf("%s got %d want %d", after, code, want)
		}
	}
}

func TestAgentMemberRejectPrompt(t *testing.T) {
	a := agentSetup(t, "memberships:read", "memberships:manage")
	a.handle = func(r *http.Request) string {
		switch r.URL.Path {
		case "/api/operations/me/access":
			return `{"version":"1"}`
		case "/api/admin/operations/org-units":
			return `[{"id":"church","status":"active","kind":"church","name":"測試堂","version":1}]`
		case "/api/admin/operations/church-memberships":
			return `[{"id":"request","memberId":"fixture","churchOrgUnitId":"church","status":"pending","version":1}]`
		case "/api/admin/operations/members/fixture":
			return `{"id":"fixture","account":{"displayName":"合成名字"}}`
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
			return ""
		}
	}
	code, out := a.call("one", "preview", agentInput{Tool: "members.reject", Values: map[string]string{"id": "request"}})
	text := fmt.Sprint(out.arr("summary"))
	if code != 200 || !strings.Contains(text, "駁回") || strings.Contains(text, "核准後") || strings.Contains(text, "合成名字") {
		t.Fatalf("incorrect rejection prompt %s", text)
	}
}

func TestAgentLineGroupChecksAtPreviewAndConfirmation(t *testing.T) {
	const operation = "1fd76f99-5cc9-41e5-a984-dab8ce9e3432"
	const group = agentFixtureID
	token := strings.Repeat("a", 43)
	var bookingOnly string
	var previews int
	a := agentSetup(t)
	a.handle = func(r *http.Request) string {
		var body agentRow
		if r.Method == "POST" && json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Fatal("malformed LINE payload")
		}
		switch r.URL.Path {
		case "/api/line/harness/admin/groups":
			return fmt.Sprintf(`{"groups":[{"id":%q,"display_name":"測試群組","state":"active","revision":"12"%s}]}`, group, bookingOnly)
		case "/api/line/harness/admin/groups/" + group + "/preview":
			previews++
			if body.str("action") != "pause" || body["expectedRevision"] != float64(12) || len(body) != 2 {
				t.Fatal("wrong LINE preview")
			}
			return fmt.Sprintf(`{"id":%q,"groupId":%q,"revision":12,"action":"pause","expiresAt":%q,"token":%q,"text":"停止收錄"}`, operation, group, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339), token)
		case "/api/line/harness/admin/operations/" + operation + "/confirm":
			if len(body) != 1 || body.str("token") != token {
				t.Fatal("wrong LINE confirmation")
			}
			a.writes.Add(1)
			return `{"state":"completed"}`
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
			return ""
		}
	}
	in := agentInput{Tool: "groups.disable", Values: map[string]string{"id": group}}
	for _, invalid := range []string{"", `,"bookingOnly":true`, `,"bookingOnly":"false"`} {
		bookingOnly = invalid
		if code, _ := a.call("one", "preview", in); code != 422 || previews != 0 {
			t.Fatal("unverified group reached preview")
		}
	}
	bookingOnly = `,"bookingOnly":false`
	p := a.preview(in)
	bookingOnly = ""
	if code, _ := a.call("one", "confirm", p); code != 422 || a.writes.Load() != 0 {
		t.Fatal("changed group reached confirmation")
	}
	bookingOnly = `,"bookingOnly":false`
	p = a.preview(in)
	if code, _ := a.call("one", "confirm", p); code != 200 || a.writes.Load() != 1 || previews != 2 {
		t.Fatalf("LINE confirmation %d", code)
	}
}

func TestAgentLineFileRetryRevision(t *testing.T) {
	a := agentSetup(t)
	revision := "9223372036854775807"
	a.handle = func(r *http.Request) string {
		var body agentRow
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Fatal("invalid LINE file payload")
		}
		switch r.URL.Path {
		case "/api/line/harness/admin/files/search":
			if len(body) != 1 || body["attentionOnly"] != true {
				t.Fatal("unfiltered file search")
			}
			return fmt.Sprintf(`{"files":[{"id":%q,"name":"fixture.pdf","canRetry":true,"revision":%q,"status":"failed"}]}`, agentFixtureID, revision)
		case "/api/line/harness/admin/files/" + agentFixtureID + "/retry":
			id, err := uuid.Parse(body.str("operationId"))
			if err != nil || id.Version() != 4 || len(body) != 2 || body.str("expectedRevision") != revision {
				t.Fatal("wrong file retry revision or operation")
			}
			a.writes.Add(1)
			return `{"state":"completed"}`
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
			return ""
		}
	}
	in := agentInput{Tool: "files.retry", Values: map[string]string{"id": agentFixtureID}}
	p := a.preview(in)
	revision = "9223372036854775806"
	if code, _ := a.call("one", "confirm", p); code != 422 || a.writes.Load() != 0 {
		t.Fatal("stale file revision accepted")
	}
	p = a.preview(in)
	if code, _ := a.call("one", "confirm", p); code != 200 || a.writes.Load() != 1 {
		t.Fatalf("retry %d", code)
	}
	revision = "0"
	if code, _ := a.call("one", "preview", in); code != 422 {
		t.Fatal("invalid file revision accepted")
	}
}
