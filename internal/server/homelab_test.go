package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-errors/internal/config"
	"github.com/abjelosevic88/pocket-homelab-errors/internal/logs"
	"github.com/abjelosevic88/pocket-homelab-errors/internal/store"
)

// homelabApp starts Errors behind a fake Core whose pcx_<who>_<scope> tokens
// are Pocket Insights links: alice@ is an admin of Core, bob@ a member.
// Core knows the apps money and watch (for the helper-container guess).
func homelabApp(t *testing.T) *app {
	t.Helper()
	scopes := map[string]string{"home": scopeHomelab, "read": "errors:read", "write": "errors:write", "export": core.ScopeMoveExport,
		"widget": core.ScopeWidget, "homeread": scopeHomelab + " errors:read"}
	roles := map[string]string{"alice": "admin", "bob": "member"}
	fc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/introspect":
			var in struct{ Token string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			parts := strings.Split(in.Token, "_")
			if len(parts) != 3 || parts[0] != "pcx" || scopes[parts[2]] == "" || roles[parts[1]] == "" {
				io.WriteString(w, `{"active":false}`)
				return
			}
			email := parts[1] + "@example.com"
			fmt.Fprintf(w, `{"active":true,"kind":"delegated","scope":%q,"audience":"errors","user":{"id":1,"sub":%q,"email":%q,"name":%q,"role":%q},"app":{"id":5,"slug":"insights","name":"Pocket Insights"}}`,
				scopes[parts[2]], email, email, parts[1], roles[parts[1]])
		case "/api/v1/resolve":
			switch r.URL.Query().Get("slug") {
			case "money", "watch":
				fmt.Fprintf(w, `{"url":"http://%s.internal:8080"}`, r.URL.Query().Get("slug"))
			default:
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"error":"no such app"}`)
			}
		default:
			io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(fc.Close)
	return newApp(t, func(c *config.Config) { c.CoreURL, c.CoreRegistrationKey = fc.URL, "key" })
}

const secret = "SECRET-MARKER"

// seedHomelab files private-looking errors for alice and bob and writes the
// box's logs; it returns the first issue's id.
func seedHomelab(t *testing.T, a *app) int64 {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	mk := func(who string, p *store.Project) *store.Project {
		p.UserID = a.ids[who]
		if err := a.st.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// reported by Pocket Money through its link: named after the app
	money := mk("Alice", &store.Project{Name: "Pocket Money", Platform: "go", Source: "money", AppSlug: "money"})
	// a watched helper container of Pocket Watch
	jelly := mk("Bob", &store.Project{Name: "Pocket Watch-jellyfin", Platform: "docker", Source: "docker", Container: "pocket-watch-jellyfin", AppSlug: "watch-jellyfin"})
	// made by hand for a site
	shop := mk("Bob", &store.Project{Name: "Shop", Platform: "javascript"})

	rec := func(p *store.Project, fp string, at time.Time) int64 {
		res, err := a.st.Record(ctx, p, store.Incoming{At: at, Fingerprint: fp, Title: "TypeError " + secret + " title", Culprit: "app/" + secret + ".js",
			Type: "TypeError", Level: "error", Message: secret + " message", Who: "carol@example.com",
			Data: store.EventData{Message: secret + " message", Exceptions: []store.Exception{{Type: "TypeError", Value: secret + " value",
				Frames: []store.Frame{{Function: "addItem", File: secret + "/main.js", ContextLine: "throw " + secret}}}},
				LogLines: []string{secret + " log line"}, User: map[string]string{"email": "carol@example.com"}}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Issue.ID
	}
	first := rec(money, "a", now.Add(-2*time.Hour))
	rec(money, "a", now.Add(-time.Hour))
	rec(jelly, "b", now.Add(-time.Hour))
	rec(shop, "c", now.AddDate(0, 0, -100)) // before the default 90 days
	// came back after it was resolved
	back := rec(shop, "d", now.Add(-3*time.Hour))
	if _, err := a.st.SetStatus(ctx, a.ids["Bob"], []int64{back}, "resolved", ""); err != nil {
		t.Fatal(err)
	}
	rec(shop, "d", now.Add(-time.Minute))

	// the box's logs: a Pocket container, a host service, a phone
	for _, si := range []logs.SourceInfo{
		{Kind: "docker", Name: "pocket-money", Label: "Pocket Money", Group: "pocket"},
		{Kind: "journal", Name: "docker.service", Label: "docker", Group: "system"},
		{Kind: "docker", Name: "immich_server", Label: "immich_server", Group: "docker"},
	} {
		if _, err := a.s.logs.Ensure(ctx, si); err != nil {
			t.Fatal(err)
		}
	}
	line := func(src string, lv int, msg string) logs.Entry {
		return logs.Entry{At: now.Add(-30 * time.Minute), Source: src, Level: lv, Msg: msg, Bytes: len(msg)}
	}
	if _, err := a.s.logs.Write(ctx, []logs.Entry{
		line("docker/pocket-money", logs.Error, secret+" db is down for carol@example.com"),
		line("docker/pocket-money", logs.Fatal, secret+" panic"),
		line("docker/pocket-money", logs.Info, "listening"),
		line("docker/pocket-money", logs.Warn, secret+" slow"),
		line("journal/docker.service", logs.Error, secret+" container died"),
		line("docker/immich_server", logs.Info, "fine"),
	}); err != nil {
		t.Fatal(err)
	}
	return first
}

func homelabGet(t *testing.T, a *app, tok, query string) (int, map[string]any, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", a.url+"/api/v1/pocket/homelab"+query, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return res.StatusCode, m, string(raw)
}

// homelabRows indexes days as "target|name|metric" → value (today only).
func homelabRows(t *testing.T, m map[string]any) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, v := range m["days"].([]any) {
		d := v.(map[string]any)
		out[fmt.Sprintf("%s|%s|%s|%s", d["day"], d["target"], d["name"], d["metric"])] += d["value"].(float64)
	}
	return out
}

func TestHomelab(t *testing.T) {
	a := homelabApp(t)
	first := seedHomelab(t, a)
	today := time.Now().UTC().Format("2006-01-02")

	code, m, raw := homelabGet(t, a, "pcx_alice_home", "")
	if code != 200 {
		t.Fatalf("admin → %d %s", code, raw)
	}
	if m["schema_version"] != "1" || m["app"] != "errors" || m["complete"] != true || m["until"] != today ||
		m["since"] != time.Now().UTC().AddDate(0, 0, -90).Format("2006-01-02") {
		t.Fatalf("head: %s", raw)
	}
	if _, err := time.Parse(time.RFC3339, m["generated_at"].(string)); err != nil {
		t.Fatalf("generated_at: %v", m["generated_at"])
	}
	metrics := m["metrics"].(map[string]any)
	for _, k := range []string{"error_events", "issues_new", "issues_returned", "log_errors"} {
		if s, _ := metrics[k].(string); s == "" {
			t.Errorf("metric %s has no label: %v", k, metrics)
		}
	}

	// every person's projects and the box's logs, today; the 100-day-old
	// error is outside the default window. (Events filed in the last hours
	// may fall on yesterday right after midnight UTC: sum by target.)
	byTarget := map[string]float64{}
	for k, v := range homelabRows(t, m) {
		p := strings.SplitN(k, "|", 2)[1]
		byTarget[p] += v
	}
	want := map[string]float64{
		"money|Pocket Money|error_events":          2,
		"money|Pocket Money|issues_new":            1,
		"watch|Pocket Watch-jellyfin|error_events": 1,
		"watch|Pocket Watch-jellyfin|issues_new":   1,
		"|Shop|error_events":                       2,
		"|Shop|issues_new":                         1,
		"|Shop|issues_returned":                    1,
		"money|pocket-money|log_errors":            2, // error and fatal; not info or warning
		"box|docker.service|log_errors":            1,
	}
	for k, v := range want {
		if byTarget[k] != v {
			t.Errorf("%s = %v, want %v", k, byTarget[k], v)
		}
	}
	if len(byTarget) != len(want) {
		t.Errorf("rows: %v", byTarget)
	}
	for _, v := range m["days"].([]any) {
		d := v.(map[string]any)
		if d["value"].(float64) == 0 {
			t.Errorf("a zero row: %v", d)
		}
		if len(d) != 5 {
			t.Errorf("day row fields: %v", d)
		}
	}

	// the issues first seen, newest first
	evs := m["events"].([]any)
	if len(evs) != 3 {
		t.Fatalf("events: %v", evs)
	}
	var prev string
	for i, v := range evs {
		e := v.(map[string]any)
		if e["kind"] != "issue_new" || e["value"].(float64) != 1 || e["detail"] != "new issue" || len(e) != 7 {
			t.Errorf("event: %v", e)
		}
		at := e["at"].(string)
		if _, err := time.Parse(time.RFC3339, at); err != nil || (i > 0 && at > prev) {
			t.Errorf("event at %q after %q", at, prev)
		}
		prev = at
	}
	// jellyfin's (1 h ago), money's (2 h), the shop's that came back (3 h)
	if ev := evs[1].(map[string]any); ev["url"] != "http://errors.test/issues/"+itoa(first) || ev["target"] != "money" || ev["name"] != "Pocket Money" {
		t.Errorf("money's event: %v", ev)
	}
	if ev := evs[0].(map[string]any); ev["target"] != "watch" || ev["name"] != "Pocket Watch-jellyfin" {
		t.Errorf("the newest event: %v", ev)
	}

	// nothing private leaves
	for _, bad := range []string{secret, "carol", "alice@", "bob@", "Alice", "Bob", "addItem", "main.js", "TypeError", "listening"} {
		if strings.Contains(raw, bad) {
			t.Errorf("the answer holds %q: %s", bad, raw)
		}
	}

	// a longer window takes the old error in; older than 400 days is moved up
	_, m2, raw2 := homelabGet(t, a, "pcx_alice_home", "?since="+time.Now().UTC().AddDate(0, 0, -120).Format("2006-01-02"))
	if len(m2["events"].([]any)) != 4 || strings.Contains(raw2, secret) {
		t.Errorf("120 days: %s", raw2)
	}
	if _, m3, _ := homelabGet(t, a, "pcx_alice_home", "?since=2001-01-01"); m3["since"] != time.Now().UTC().AddDate(0, 0, -400).Format("2006-01-02") {
		t.Errorf("since 2001 → %v", m3["since"])
	}
	if code, m4, _ := homelabGet(t, a, "pcx_alice_home", "?since="+today); code != 200 || m4["since"] != today {
		t.Errorf("since today: %v", m4)
	}
	for _, q := range []string{"?since=yesterday", "?since=2026-13-01", "?since=2026-1-2", "?since=" + time.Now().UTC().AddDate(0, 0, 2).Format("2006-01-02")} {
		if code, _, raw := homelabGet(t, a, "pcx_alice_home", q); code != 400 {
			t.Errorf("%s → %d %s", q, code, raw)
		}
	}
}

// Who may read it, and what the scope opens.
func TestHomelabAccess(t *testing.T) {
	a := homelabApp(t)
	seedHomelab(t, a)
	for _, c := range []struct {
		tok, method, path string
		want              int
	}{
		{"pcx_alice_home", "GET", "/api/v1/pocket/homelab", 200},
		{"pcx_alice_homeread", "GET", "/api/v1/pocket/homelab", 200},
		// a member, even with the scope: Core's role decides
		{"pcx_bob_home", "GET", "/api/v1/pocket/homelab", 403},
		{"pcx_bob_homeread", "GET", "/api/v1/pocket/homelab", 403},
		// the app's other scopes do not open it, for an admin either
		{"pcx_alice_read", "GET", "/api/v1/pocket/homelab", 403},
		{"pcx_alice_write", "GET", "/api/v1/pocket/homelab", 403},
		{"pcx_alice_export", "GET", "/api/v1/pocket/homelab", 403},
		{"pcx_alice_widget", "GET", "/api/v1/pocket/homelab", 403},
		// the scope opens nothing else
		{"pcx_alice_home", "GET", "/api/v1/issues", 403},
		{"pcx_alice_home", "GET", "/api/v1/projects", 403},
		{"pcx_alice_home", "GET", "/api/v1/summary", 403},
		{"pcx_alice_home", "GET", "/api/v1/logs", 403},
		{"pcx_alice_home", "GET", "/api/v1/logs/overview", 403},
		{"pcx_alice_home", "GET", "/api/v1/export.json", 403},
		{"pcx_alice_home", "GET", "/api/v1/export.csv", 403},
		{"pcx_alice_home", "GET", "/api/v1/pocket/widget", 403},
		{"pcx_alice_home", "POST", "/api/v1/report", 403},
		{"pcx_nobody_home", "GET", "/api/v1/pocket/homelab", 401},
		{"", "GET", "/api/v1/pocket/homelab", 401},
		// signed in on this box: its own role
		{a.alice, "GET", "/api/v1/pocket/homelab", 200},
		{a.bob, "GET", "/api/v1/pocket/homelab", 403},
	} {
		code, m, _ := a.call(c.tok, c.method, c.path, nil)
		if code != c.want {
			t.Errorf("%s %s %s → %d, want %d (%v)", c.tok, c.method, c.path, code, c.want, m)
		}
		if c.want == 403 && c.path == "/api/v1/pocket/homelab" && c.method == "GET" && strings.HasPrefix(c.tok, "pcx_bob") && m["error"] != "admins only" {
			t.Errorf("%s: %v", c.tok, m)
		}
	}
	if code, m, _ := a.call(a.bob, "GET", "/api/v1/pocket/homelab", nil); code != 403 || m["error"] != "admins only" {
		t.Errorf("member signed in: %d %v", code, m)
	}

	req := func(m, p string) *http.Request { return httptest.NewRequest(m, p, nil) }
	for _, c := range []struct {
		scope string
		r     *http.Request
		want  bool
	}{
		{scopeHomelab, req("GET", "/api/v1/pocket/homelab?since=2026-01-01"), true},
		{scopeHomelab, req("POST", "/api/v1/pocket/homelab"), false},
		{scopeHomelab, req("GET", "/api/v1/pocket/homelab/x"), false},
		{scopeHomelab, req("GET", "/api/v1/issues/1"), false},
		{scopeHomelab, req("GET", "/api/v1/export.json"), false},
		{"errors:read", req("GET", "/api/v1/pocket/homelab"), false},
		{"errors:write", req("GET", "/api/v1/pocket/homelab"), false},
		{core.ScopeMoveExport, req("GET", "/api/v1/pocket/homelab"), false},
		{core.ScopeDay, req("GET", "/api/v1/pocket/homelab"), false},
	} {
		if got := linkAllows([]string{c.scope}, c.r); got != c.want {
			t.Errorf("%s %s %s = %v, want %v", c.scope, c.r.Method, c.r.URL.Path, got, c.want)
		}
	}
}

// Errors offers the scope to Core.
func TestManifestHomelab(t *testing.T) {
	a, fc := newCapApp(t)
	if err := a.s.registerWithCore(context.Background()); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for _, o := range fc.manifest["offers"].([]any) {
		if o := o.(map[string]any); o["scope"] == scopeHomelab {
			if !strings.Contains(o["name"].(string), "admins only") {
				t.Errorf("offer: %v", o)
			}
			return
		}
	}
	t.Error("homelab:admin-read is not offered")
}
