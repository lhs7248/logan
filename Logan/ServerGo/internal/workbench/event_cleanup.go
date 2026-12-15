package workbench

import (
	"context"
	"errors"
	"log"
	"maps"
	"strings"
	"time"
)

const cleanupBatch = 512

func (s *Server) logRetention(project string) time.Duration {
	for _, p := range s.cfg.Projects {
		if p.ID == project && p.RetentionDays > 0 {
			return time.Duration(p.RetentionDays) * 24 * time.Hour
		}
	}
	return s.cfg.Retention
}

func (s *Server) startEventCleanup() {
	s.jobs.Add(1)
	go func() {
		defer s.jobs.Done()
		timer := time.NewTimer(0)
		defer timer.Stop()
		retry := time.Second
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-timer.C:
				more, err := s.cleanupEvents()
				delay := time.Minute
				if err != nil {
					log.Print("workbench event cleanup failed, retrying in ", retry)
					delay = retry
					retry = min(2*retry, time.Minute)
				} else {
					retry = time.Second
					if more {
						delay = 50 * time.Millisecond
					}
				}
				timer.Reset(delay)
			}
		}
	}()
}

// Remaining indexed rows are the restart cursor. Only the immutable run
// metadata survives cleanup, so references still resolve to an expired run.
func (s *Server) cleanupEvents() (bool, error) {
	s.lockWriter()
	defer s.mu.Unlock()
	if s.closed || s.unhealthy != nil {
		return false, nil
	}
	st := s.state
	if st.cold == nil {
		// File persistence rewrites the whole snapshot, so compact it in one pass.
		var next *State
		for key, ev := range st.Objects["events"] {
			run := st.Objects["parseRuns"][str(ev["runId"])]
			if run == nil || run["projectId"] != ev["projectId"] || !recordExpired(run) {
				continue
			}
			if next == nil {
				copyState := *st
				next = &copyState
				next.Objects = maps.Clone(st.Objects)
				next.Objects["events"] = maps.Clone(st.Objects["events"])
			}
			delete(next.Objects["events"], key)
		}
		if next != nil {
			if err := s.store.Save(next); err != nil {
				return false, err
			}
			st.Objects["events"] = next.Objects["events"]
			s.epoch++
		}
		return false, nil
	}
	c := st.cold
	for rid, run := range st.Objects["parseRuns"] {
		if c.scrubbed[rid] || !recordExpired(run) {
			continue
		}
		project := str(run["projectId"])
		if project == "" || rid == "" {
			continue
		}
		m := s.store.(*MySQLStore)
		// Keep writers serialized while GETs can read committed state.
		counts := manifestCounts(st)
		budget := c.byProject[project]
		s.publishing = make(chan struct{})
		s.mu.Unlock()
		n, size, uncertain, err := m.deleteExpired(s.ctx, counts, budget, project, rid)
		s.mu.Lock()
		close(s.publishing)
		s.publishing = nil
		if err != nil {
			if uncertain {
				s.rollbackChange(nil)
			}
			return false, err
		}
		c.eventCount -= n
		c.eventBytes -= size
		c.byProject[project] -= size
		if n < cleanupBatch {
			c.scrubbed[rid] = true
		}
		if n > 0 {
			s.epoch++
		}
		return true, nil
	}
	return false, nil
}

func (m *MySQLStore) deleteExpired(parent context.Context, counts map[string]int, budget int64, project, rid string) (int, int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	tx, err := m.beginWrite(ctx)
	if err != nil {
		return 0, 0, false, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT key_hash,OCTET_LENGTH(object_key)+OCTET_LENGTH(payload)+4
 FROM wb_event FORCE INDEX(run_line) WHERE namespace=? AND project_id=? AND run_id=? AND kind='events'
 ORDER BY line_no,key_hash LIMIT ? FOR UPDATE NOWAIT`, m.namespace, project, rid, cleanupBatch)
	if err != nil {
		return 0, 0, false, err
	}
	defer rows.Close()
	args := []any{m.namespace, project, rid}
	var size int64
	for rows.Next() {
		var key []byte
		var bytes int64
		if err := rows.Scan(&key, &bytes); err != nil {
			return 0, 0, false, err
		}
		args = append(args, key)
		size += bytes
	}
	if err := rows.Err(); err != nil {
		return 0, 0, false, err
	}
	n := len(args) - 3
	if n == 0 {
		return 0, 0, false, nil
	}
	if counts["events"] < n || budget < size {
		return 0, 0, false, errors.New("event accounting mismatch")
	}
	placeholders := strings.Repeat(",?", n)[1:]
	result, err := tx.ExecContext(ctx, "DELETE FROM wb_event WHERE namespace=? AND project_id=? AND run_id=? AND kind='events' AND key_hash IN ("+placeholders+")", args...)
	if err != nil {
		return 0, 0, false, err
	}
	if count, err := result.RowsAffected(); err != nil || count != int64(n) {
		return 0, 0, false, errors.New("event cleanup mismatch")
	}
	counts["events"] -= n
	result, err = tx.ExecContext(ctx, "UPDATE workbench_state SET payload=?,revision=revision+1 WHERE namespace=? AND revision=?", encodeManifest(counts), m.namespace, m.revision)
	if err != nil {
		return 0, 0, false, err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return 0, 0, false, errors.New("cleanup revision conflict")
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, true, err
	}
	m.revision++
	return n, size, false, nil
}
