package workbench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
)

// Runtime holds only aggregate accounting for committed events and raw packets.
// The two ordinary State buckets are staging areas until the transaction commits.
type coldState struct {
	byProject  map[string]int64
	eventCount int
	eventBytes int64
	raw        map[string]rawSize
	scrubbed   map[string]bool
}
type rawSize struct{ stored, decoded int64 }

func newColdState() *coldState {
	return &coldState{byProject: make(map[string]int64), raw: make(map[string]rawSize), scrubbed: make(map[string]bool)}
}

func (s *State) rawBytes() int64 {
	return s.rawUsage("").total
}
func (s *State) rawUsage(project string) usage {
	var total usage
	for aid, ref := range s.Objects[blobRefs] {
		if !recordExpired(s.Objects["assets"][aid]) {
			total.add(str(ref["projectId"]), project, int64(num(ref["size"])))
		}
	}
	if s.cold != nil {
		for key, size := range s.cold.raw {
			if !recordExpired(s.Objects["assets"][key]) {
				total.add(str(s.Objects["assets"][key]["projectId"]), project, size.decoded)
			}
		}
	}
	for _, r := range s.Objects["raw"] {
		total.add(str(r["projectId"]), project, int64(num(r["size"])))
	}
	return total
}

func (s *State) exceeds(limit int64) bool {
	// Keep the original JSON capacity contract, including keys and punctuation.
	// Account for committed cold records without transferring their bodies.
	if s.cold == nil {
		b, err := json.Marshal(s)
		return err != nil || int64(len(b)) > limit
	}
	size := int64(len(`{"objects":{},"idempotency":{}}`))
	for kind, bucket := range s.Objects {
		key, _ := json.Marshal(kind)
		size += int64(len(key) + 4)
		count := len(bucket)
		if kind == "events" {
			size += s.cold.eventBytes
			count += s.cold.eventCount
			if s.pending != nil {
				size += s.pending.size
				count += s.pending.count
			}
		}
		if kind == "raw" {
			for id, r := range s.cold.raw {
				if !recordExpired(s.Objects["assets"][id]) {
					size += r.stored
					count++
				}
			}
		}
		if count > 0 {
			size--
		}
	}
	if len(s.Objects) > 0 {
		size--
	}
	if len(s.Idempotency) > 0 {
		size--
	}
	err := walkRecords(s, &size, func(r rowData) error {
		k, _ := json.Marshal(r.id)
		size += int64(len(k) + len(r.body) + 2)
		if size > limit {
			return errors.New("capacity exceeded")
		}
		return nil
	})
	return err != nil || size > limit
}

// File stores retain snapshot rollback. With MySQL the last committed revision
// is the rollback point, so successful mutations require no deep copy.
func (s *Server) beginChange() *State {
	if s.state.cold != nil {
		return nil
	}
	before := s.state
	s.state = clone(before)
	return before
}

func (s *Server) rollbackChange(before *State) {
	if before != nil {
		s.state = before
		return
	}
	s.epoch++
	restored, err := s.store.(*MySQLStore).LoadRuntime()
	if err != nil {
		s.unhealthy = err
		return
	}
	s.state = restored
}

func (m *MySQLStore) LoadRuntime() (*State, error) {
	return m.loadIndexed(false, true)
}

func (m *MySQLStore) loadCold(ctx context.Context, tx *sql.Tx, s *State, counts map[string]int) error {
	c := newColdState()
	if err := m.refreshEvents(ctx, tx, c); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT object_key,OCTET_LENGTH(payload),JSON_EXTRACT(CONVERT(payload USING utf8mb4),'$.size')
 FROM wb_raw WHERE namespace=? AND kind='raw'`, m.namespace)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var r rawSize
		if err = rows.Scan(&id, &r.stored, &r.decoded); err != nil {
			return err
		}
		key, _ := json.Marshal(id)
		r.stored += int64(len(key) + 2)
		c.raw[id] = r
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if counts["events"] != c.eventCount || counts["raw"] != len(c.raw) {
		return errors.New("incomplete workbench cold records")
	}
	delete(counts, "events")
	delete(counts, "raw")
	s.cold = c
	return nil
}

// prepareCold is transaction-local. On failure the caller reloads the last
// committed revision. No absent staging row implies a delete.
func (m *MySQLStore) prepareCold(ctx context.Context, tx *sql.Tx, s *State) error {
	c := s.cold
	for id := range c.raw {
		if !recordExpired(s.Objects["assets"][id]) {
			continue
		}
		hash := sha256.Sum256([]byte(id))
		result, err := tx.ExecContext(ctx, "DELETE FROM wb_raw WHERE namespace=? AND kind='raw' AND key_hash=?", m.namespace, hash[:])
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return errors.New("missing expired raw object")
		}
		delete(c.raw, id)
	}
	refreshSize := false
	for id, run := range s.Objects["parseRuns"] {
		if c.scrubbed[id] || !recordExpired(run) {
			continue
		}
		result, err := tx.ExecContext(ctx, `UPDATE wb_event SET search_text='',
   payload=JSON_SET(CONVERT(payload USING utf8mb4),'$.content',NULL,'$.fields',NULL,'$.availability','expired')
   WHERE namespace=? AND project_id=? AND run_id=? AND
   COALESCE(JSON_UNQUOTE(JSON_EXTRACT(CONVERT(payload USING utf8mb4),'$.availability')),'') <> 'expired'`, m.namespace, str(run["projectId"]), id)
		if err != nil {
			return err
		}
		c.scrubbed[id] = true
		if n, _ := result.RowsAffected(); n > 0 {
			refreshSize = true
		}
	}
	if refreshSize {
		// The transaction already includes any staged rows.
		return m.refreshEvents(ctx, tx, c)
	}
	return nil
}
func (m *MySQLStore) refreshEvents(ctx context.Context, tx *sql.Tx, c *coldState) error {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,COUNT(*),SUM(OCTET_LENGTH(object_key)+OCTET_LENGTH(payload)+4)
 FROM wb_event WHERE namespace=? AND kind='events' GROUP BY project_id`, m.namespace)
	if err != nil {
		return err
	}
	defer rows.Close()
	clear(c.byProject)
	c.eventCount, c.eventBytes = 0, 0
	for rows.Next() {
		var project string
		var count int
		var size int64
		if err := rows.Scan(&project, &count, &size); err != nil {
			return err
		}
		c.byProject[project] = size
		c.eventBytes += size
		c.eventCount += count
	}
	return rows.Err()
}
