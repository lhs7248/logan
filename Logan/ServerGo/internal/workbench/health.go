package workbench

import (
	"net/http"
	"time"
)

// HealthHTTP reports only process liveness and instance store readiness.
func (s *Server) HealthHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
		http.NotFound(w, r)
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	ready := !s.closed && s.unhealthy == nil
	s.mu.Unlock()
	if r.URL.Path == "/readyz" && !ready {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("unavailable\n"))
		return
	}
	w.Write([]byte("ok\n"))
}

// ParseJobCounts exposes aggregate retained run states without project labels.
func (s *Server) ParseJobCounts() (pending, running, failed int64) {
	p := s.ParseQueueSnapshot()
	return p.Pending, p.Running, p.Failed
}

type ParseQueueStats struct {
	Pending, Running, Failed int64
	Capacity                 int
	OldestSeconds            float64
}

func (s *Server) ParseQueueSnapshot() ParseQueueStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := ParseQueueStats{Capacity: s.cfg.ParseQueueSize}
	now := time.Now()
	for _, run := range s.state.Objects["parseRuns"] {
		switch run["status"] {
		case "queued":
			p.Pending++
			if created, err := time.Parse(time.RFC3339Nano, str(run["createdAt"])); err == nil {
				p.OldestSeconds = max(p.OldestSeconds, now.Sub(created).Seconds())
			}
		case "running":
			p.Running++
		case "failed":
			p.Failed++
		}
	}
	return p
}
