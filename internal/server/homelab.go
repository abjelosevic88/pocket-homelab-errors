package server

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-errors/internal/store"
)

// Server-wide reads for admins (docs/homelab.md in pocket-homelab-core):
// GET /api/v1/pocket/homelab?since=YYYY-MM-DD gives the box's own error
// counts per UTC day — every person's projects and every log source — for
// Pocket Insights' homelab views. Through a link only the scope
// homelab:admin-read reaches it (and nothing else), and only when Core says
// the person is an admin; a signed-in admin (or an admin's own token) reads
// it too. Only counts, machine labels and times leave: never an issue's
// title or message, a stack, a log line or who an error happened to.

const (
	scopeHomelab      = "homelab:admin-read"
	homelabDefault    = 90
	homelabMaxDays    = 400
	homelabMaxEvents  = 2000
	homelabDateFormat = "2006-01-02"
)

// homelabMetrics names every metric this answer can carry.
var homelabMetrics = map[string]string{
	"error_events":    "Error events received",
	"issues_new":      "New issues",
	"issues_returned": "Issues that came back after they were resolved",
	"log_errors":      "Error lines in the box's logs",
}

type homelabDay struct {
	Day    string `json:"day"`
	Target string `json:"target"`
	Name   string `json:"name"`
	Metric string `json:"metric"`
	Value  int64  `json:"value"`
}

type homelabEvent struct {
	At     string `json:"at"`
	Target string `json:"target"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Value  int64  `json:"value"`
	Detail string `json:"detail"`
	URL    string `json:"url"`
}

type homelabAnswer struct {
	SchemaVersion string            `json:"schema_version"`
	App           string            `json:"app"`
	Complete      bool              `json:"complete"`
	Since         string            `json:"since"`
	Until         string            `json:"until"`
	GeneratedAt   string            `json:"generated_at"`
	Metrics       map[string]string `json:"metrics"`
	Days          []homelabDay      `json:"days"`
	Events        []homelabEvent    `json:"events"`
}

// homelabAdmin: through a link Core's word on the person's role counts
// (user.role in the introspection); otherwise this box's own role.
func homelabAdmin(ctx context.Context) bool {
	u := userFrom(ctx)
	if u == nil {
		return false
	}
	if linkApp(ctx) != "" {
		return u.CoreRole == "admin"
	}
	return u.Role == "admin"
}

// homelabSince reads ?since=: a UTC date not in the future, default 90 days
// back, at most 400 days back (an older one is moved up to that).
func homelabSince(v string, today time.Time) (time.Time, bool) {
	if v == "" {
		return today.AddDate(0, 0, -homelabDefault), true
	}
	t, err := time.Parse(homelabDateFormat, v)
	if err != nil || t.After(today) {
		return time.Time{}, false
	}
	if oldest := today.AddDate(0, 0, -homelabMaxDays); t.Before(oldest) {
		t = oldest
	}
	return t, true
}

func (s *Server) handleHomelab(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !homelabAdmin(ctx) {
		writeErr(w, http.StatusForbidden, "admins only")
		return
	}
	now := time.Now().UTC()
	today := now.Truncate(24 * time.Hour)
	since, ok := homelabSince(r.URL.Query().Get("since"), today)
	if !ok {
		writeErr(w, http.StatusBadRequest, "since is a date (YYYY-MM-DD) no later than today")
		return
	}
	to := today.AddDate(0, 0, 1)
	out := homelabAnswer{SchemaVersion: "1", App: "errors", Complete: true, Since: since.Format(homelabDateFormat), Until: today.Format(homelabDateFormat),
		GeneratedAt: now.Format(time.RFC3339), Metrics: homelabMetrics, Days: []homelabDay{}, Events: []homelabEvent{}}
	tg := s.newTargeter(ctx)

	projects, err := s.store.HomelabProjects(ctx)
	if err != nil {
		s.fail(w, err, "homelab projects")
		return
	}
	project := func(id int64) (target, name string) {
		p := projects[id]
		return tg.project(p), p.Name
	}

	type key struct{ day, target, name, metric string }
	sums := map[key]int64{}
	for _, m := range []struct {
		metric string
		read   func(context.Context, time.Time, time.Time) ([]store.HomelabCount, error)
	}{
		{"error_events", s.store.HomelabEvents},
		{"issues_new", s.store.HomelabNewIssues},
		{"issues_returned", s.store.HomelabReturnedIssues},
	} {
		rows, err := m.read(ctx, since, to)
		if err != nil {
			s.fail(w, err, "homelab "+m.metric)
			return
		}
		for _, c := range rows {
			target, name := project(c.ProjectID)
			sums[key{c.Day, target, name, m.metric}] += c.N
		}
	}

	if s.logs == nil {
		out.Complete = false
	} else if rows, err := s.logs.ErrorDays(ctx, since.Unix(), to.Unix()); err != nil {
		s.log.Warn("homelab: log error counts", "err", err)
		out.Complete = false
	} else {
		for _, e := range rows {
			sums[key{e.Day, tg.logSource(e.Kind, e.Name, e.Group), e.Name, "log_errors"}] += e.N
		}
	}

	for k, v := range sums {
		if v != 0 {
			out.Days = append(out.Days, homelabDay{Day: k.day, Target: k.target, Name: k.name, Metric: k.metric, Value: v})
		}
	}
	sort.Slice(out.Days, func(i, j int) bool {
		a, b := out.Days[i], out.Days[j]
		if a.Day != b.Day {
			return a.Day < b.Day
		}
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Metric < b.Metric
	})

	issues, err := s.store.HomelabIssuesFirstSeen(ctx, since, to, homelabMaxEvents+1)
	if err != nil {
		s.fail(w, err, "homelab issues")
		return
	}
	if len(issues) > homelabMaxEvents {
		issues, out.Complete = issues[:homelabMaxEvents], false
	}
	base := strings.TrimRight(s.cfg.BaseURL, "/")
	for _, is := range issues {
		at := is.FirstSeen
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
			at = t.UTC().Format(time.RFC3339)
		}
		target, name := project(is.ProjectID)
		url := ""
		if base != "" {
			url = base + "/issues/" + itoa(is.ID)
		}
		out.Events = append(out.Events, homelabEvent{At: at, Target: target, Name: name, Kind: "issue_new", Value: 1, Detail: "new issue", URL: url})
	}
	writeJSON(w, http.StatusOK, out)
}

// targeter guesses the Pocket app a project or a log source is about.
//
//   - a project reported through a Core link is named after the app and
//     carries its slug (app_slug); a watched container's project carries the
//     container's name without "pocket-" (pocket-money → money);
//   - a log source: a container pocket-<x> → x, a user service
//     pocket-<x>.service → x, the host's own services and the kernel
//     (journal) → "box";
//   - a helper container (pocket-watch-jellyfin, pocket-search-engine) is its
//     app's when Core knows the shorter slug (watch, search);
//   - anything else (other containers, phones, projects made by hand) → "".
type targeter struct {
	s     *Server
	ctx   context.Context
	known map[string]string
}

func (s *Server) newTargeter(ctx context.Context) *targeter {
	return &targeter{s: s, ctx: ctx, known: map[string]string{}}
}

func (t *targeter) project(p store.HomelabProject) string {
	if p.AppSlug != "" {
		return t.app(p.AppSlug)
	}
	return t.container(p.Container)
}

func (t *targeter) container(name string) string {
	if m := rePocketContainer.FindStringSubmatch(name); m != nil {
		return t.app(m[1])
	}
	return ""
}

func (t *targeter) logSource(kind, name, group string) string {
	switch kind {
	case "docker":
		return t.container(name)
	case "journal":
		if svc, ok := strings.CutPrefix(name, "user:"); ok {
			if base, ok := strings.CutSuffix(svc, ".service"); ok {
				return t.container(base)
			}
			return ""
		}
		if group == "system" || group == "kernel" {
			return "box"
		}
	}
	return ""
}

// app trims a hyphenated slug to the longest prefix Core knows as an app
// (watch-jellyfin → watch); without Core, or when none is known, it stays.
func (t *targeter) app(slug string) string {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !strings.Contains(slug, "-") || !t.s.core.Configured() {
		return slug
	}
	if v, ok := t.known[slug]; ok {
		return v
	}
	out := slug
	for c := slug; ; {
		if t.s.resolve(t.ctx, c).url != "" {
			out = c
			break
		}
		i := strings.LastIndex(c, "-")
		if i <= 0 {
			break
		}
		c = c[:i]
	}
	t.known[slug] = out
	return out
}
