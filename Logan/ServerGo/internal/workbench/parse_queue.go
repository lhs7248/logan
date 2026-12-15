package workbench

import (
	"io"
	"time"
)

const (
	parseWorkers     = 2
	maxParseAttempts = 3

	publishTimeout = 2 * time.Minute
)

// parseRuns is the durable queue. This channel only wakes idle workers after
// commit. Both storage implementations require an exclusive writer lease.
func (s *Server) wakeParse() {
	select {
	case s.parseWake <- struct{}{}:
	default:
	}
}

func clearParseLease(r Record) {
	delete(r, "leaseId")
	delete(r, "leaseUntil")
	delete(r, "retryAt")
}

func failParse(r Record, code string) {
	clearParseLease(r)
	r["status"] = "failed"
	r["error"] = Record{"code": code, "message": "Parse could not complete"}
	r["finishedAt"] = now()
	r["revision"] = num(r["revision"]) + 1
}

// Called after acquiring the namespace lock. No prior process may publish
// even if its wall-clock deadline has not passed yet.
func (s *Server) recoverParses() {
	for _, r := range s.state.Objects["parseRuns"] {
		if r["status"] != "running" {
			continue
		}
		if num(r["attempt"]) >= maxParseAttempts {
			failParse(r, "PROCESS_INTERRUPTED")
			continue
		}
		clearParseLease(r)
		r["status"] = "queued"
		r["lastFailure"] = "PROCESS_INTERRUPTED"
		r["revision"] = num(r["revision"]) + 1
	}
}

func (s *Server) startParseQueue() {
	s.parseWake = make(chan struct{}, parseWorkers)
	for _, r := range s.state.Objects["parseRuns"] {
		if r["status"] == "queued" {
			s.wakeParse()
		}
	}
	for range parseWorkers {
		s.jobs.Go(s.parseWorker)
	}
}

func (s *Server) parseWorker() {
	var retry <-chan time.Time
	var timer *time.Timer
	for {
		select {
		case <-s.ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-s.parseWake:
		case <-retry:
		}
		if timer != nil {
			timer.Stop()
			timer = nil
			retry = nil
		}
		for {
			s.lockWriter()
			if s.closed || s.unhealthy != nil {
				s.mu.Unlock()
				return
			}
			r, next := s.nextParse(time.Now())
			if r == nil {
				s.mu.Unlock()
				if !next.IsZero() {
					timer = time.NewTimer(time.Until(next))
					retry = timer.C
				}
				break
			}
			s.executeParse(r)
		}
	}
}

func (s *Server) nextParse(at time.Time) (Record, time.Time) {
	var first Record
	var created, next time.Time
	// Prefer a project without an active worker. Borrow idle capacity when uncontended.
	active := map[string]bool{}
	for _, r := range s.state.Objects["parseRuns"] {
		if r["status"] == "running" {
			active[str(r["projectId"])] = true
		}
	}
	for _, r := range s.state.Objects["parseRuns"] {
		if r["status"] != "queued" {
			continue
		}
		due, _ := time.Parse(time.RFC3339Nano, str(r["retryAt"]))
		if due.After(at) {
			if next.IsZero() || due.Before(next) {
				next = due
			}
			continue
		}
		t, _ := time.Parse(time.RFC3339Nano, str(r["createdAt"]))
		busy, chosenBusy := active[str(r["projectId"])], active[str(first["projectId"])]
		earlier := t.Before(created) || t.Equal(created) && str(r["id"]) < str(first["id"])
		if first == nil || (!busy && chosenBusy) || (busy == chosenBusy && earlier) {
			first = r
			created = t
		}
	}
	return first, next
}

// Distinguish transport interruptions from invalid JSON or protocol frames.
type parseInput struct {
	read func([]byte) (int, error)
	err  error
}

func (r *parseInput) Read(p []byte) (int, error) {
	n, err := r.read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}
