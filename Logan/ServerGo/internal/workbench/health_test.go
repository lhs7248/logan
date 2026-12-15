package workbench

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthReadiness(t *testing.T) {
	s, err := Open(Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, state := range []string{"healthy", "unhealthy", "closed"} {
		s.mu.Lock()
		s.unhealthy = nil
		s.closed = false
		if state == "unhealthy" {
			s.unhealthy = errors.New("private-token-secret")
		}
		if state == "closed" {
			s.closed = true
		}
		s.mu.Unlock()
		for _, path := range []string{"/healthz", "/readyz"} {
			w := httptest.NewRecorder()
			s.HealthHTTP(w, httptest.NewRequest("GET", path, nil))
			want := 200
			if path == "/readyz" && state != "healthy" {
				want = 503
			}
			if w.Code != want || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("%s %s: %d %s", state, path, w.Code, w.Body.String())
			}
		}
	}
	s.closed = false
}

func TestParseJobCounts(t *testing.T) {
	st := emptyState()
	for _, status := range []string{"queued", "running", "failed", "queued", "succeeded", "partial", "canceled"} {
		st.add("parseRuns", "p", Record{"status": status})
	}
	s := &Server{state: st}
	if q, r, f := s.ParseJobCounts(); q != 2 || r != 1 || f != 1 {
		t.Fatal(q, r, f)
	}
}

func TestQueueFairnessAndSnapshot(t *testing.T) {
	s := &Server{state: emptyState(), cfg: Config{ParseQueueSize: 4}}
	now := time.Now()
	add := func(project, status string, age time.Duration) Record {
		r := s.state.add("parseRuns", project, Record{"status": status})
		r["createdAt"] = now.Add(-age).UTC().Format(time.RFC3339Nano)
		return r
	}
	active := add("p", "running", time.Hour)
	older := add("p", "queued", time.Minute)
	newer := add("q", "queued", time.Second)
	retry := add("r", "queued", 2*time.Minute)
	retry["retryAt"] = now.Add(time.Minute).UTC().Format(time.RFC3339Nano)
	if r, next := s.nextParse(now); r["id"] != newer["id"] || !next.Equal(now.Add(time.Minute)) {
		t.Fatal(r, next)
	}
	active["status"] = "succeeded"
	if r, _ := s.nextParse(now); r["id"] != older["id"] {
		t.Fatal(r)
	}
	p := s.ParseQueueSnapshot()
	if p.Pending != 3 || p.Capacity != 4 || p.OldestSeconds < 120 || p.OldestSeconds >= 180 {
		t.Fatal(p)
	}
	for _, r := range []Record{older, newer, retry} {
		r["status"] = "canceled"
	}
	if p := s.ParseQueueSnapshot(); p.Pending != 0 || p.OldestSeconds != 0 {
		t.Fatal(p)
	}
}
