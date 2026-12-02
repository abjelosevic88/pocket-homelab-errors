package store

import (
	"context"
	"time"
)

// The box's own counts for an admin (GET /pocket/homelab): every person's
// projects, only numbers and times — never a title, a message, a stack or
// who it happened to.

// HomelabProject is what a homelab answer may say about a project.
type HomelabProject struct {
	ID        int64
	Name      string
	AppSlug   string
	Container string
}

// HomelabCount is one project's count of something on one UTC day.
type HomelabCount struct {
	Day       string // YYYY-MM-DD (UTC)
	ProjectID int64
	N         int64
}

// HomelabIssue is an issue first seen in the window.
type HomelabIssue struct {
	ID        int64
	ProjectID int64
	FirstSeen string
}

// HomelabProjects lists every person's projects (archived ones too: their
// history still counts).
func (s *Store) HomelabProjects(ctx context.Context) (map[int64]HomelabProject, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, app_slug, container FROM projects`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]HomelabProject{}
	for rows.Next() {
		var p HomelabProject
		if err := rows.Scan(&p.ID, &p.Name, &p.AppSlug, &p.Container); err != nil {
			return nil, err
		}
		out[p.ID] = p
	}
	return out, rows.Err()
}

// HomelabEvents is how many events each project received per UTC day in
// [from, to), from issue_hours (kept a year; the events themselves only for
// the days a person keeps).
func (s *Store) HomelabEvents(ctx context.Context, from, to time.Time) ([]HomelabCount, error) {
	return s.homelabCounts(ctx, `SELECT substr(h.hour, 1, 10) AS day, i.project_id, SUM(h.n) FROM issue_hours h JOIN issues i ON i.id = h.issue_id
		WHERE h.hour >= ? AND h.hour < ? GROUP BY day, i.project_id`, HourKey(from), HourKey(to))
}

// HomelabNewIssues is how many issues each project first saw per UTC day.
func (s *Store) HomelabNewIssues(ctx context.Context, from, to time.Time) ([]HomelabCount, error) {
	return s.homelabCounts(ctx, `SELECT substr(first_seen, 1, 10) AS day, project_id, COUNT(*) FROM issues
		WHERE first_seen >= ? AND first_seen < ? GROUP BY day, project_id`, Stamp(from), Stamp(to))
}

// HomelabReturnedIssues is how many issues came back after they were
// resolved per UTC day. Only the last time an issue came back is kept
// (regressed_at), so an issue that came back twice counts once, on the later day.
func (s *Store) HomelabReturnedIssues(ctx context.Context, from, to time.Time) ([]HomelabCount, error) {
	return s.homelabCounts(ctx, `SELECT substr(regressed_at, 1, 10) AS day, project_id, COUNT(*) FROM issues
		WHERE regressed_at IS NOT NULL AND regressed_at >= ? AND regressed_at < ? GROUP BY day, project_id`, Stamp(from), Stamp(to))
}

func (s *Store) homelabCounts(ctx context.Context, q string, args ...any) ([]HomelabCount, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HomelabCount
	for rows.Next() {
		var c HomelabCount
		if err := rows.Scan(&c.Day, &c.ProjectID, &c.N); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// HomelabIssuesFirstSeen lists the issues first seen in [from, to), newest
// first, at most limit.
func (s *Store) HomelabIssuesFirstSeen(ctx context.Context, from, to time.Time, limit int) ([]HomelabIssue, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, project_id, first_seen FROM issues WHERE first_seen >= ? AND first_seen < ?
		ORDER BY first_seen DESC, id DESC LIMIT ?`, Stamp(from), Stamp(to), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HomelabIssue
	for rows.Next() {
		var is HomelabIssue
		if err := rows.Scan(&is.ID, &is.ProjectID, &is.FirstSeen); err != nil {
			return nil, err
		}
		out = append(out, is)
	}
	return out, rows.Err()
}
