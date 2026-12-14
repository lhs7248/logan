package workbench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
)

const recordFormat = "logan-records-v2:"
const receipts = "$receipts"

var tables = []string{"wb_object", "wb_run", "wb_event", "wb_audit", "wb_receipt", "wb_raw"}

func tableFor(kind string) string {
	switch kind {
	case "parseRuns":
		return "wb_run"
	case "events":
		return "wb_event"
	case "audit":
		return "wb_audit"
	case receipts:
		return "wb_receipt"
	case "raw":
		return "wb_raw"
	default:
		return "wb_object"
	}
}

type recordKey struct{ kind, id string }
type fingerprints map[recordKey][32]byte
type rowData struct {
	recordKey
	project string
	body    []byte
}

// Walk each bucket independently. Only changed rows are retained until the next batch.
// Raw content is standard Base64, so its JSON length is its byte length.
// Count it separately on the quota path without copying it into a JSON buffer.
func walkRecords(s *State, rawBytes *int64, visit func(rowData) error) error {
	for kind, bucket := range s.Objects {
		if kind == receipts || bucket == nil {
			return errors.New("invalid workbench bucket")
		}
		for key, value := range bucket {
			if kind == "raw" && rawBytes != nil {
				if content, ok := value["content"].(string); ok {
					*rawBytes += int64(len(content))
					value = maps.Clone(value)
					value["content"] = ""
				}
			}
			data, err := json.Marshal(value)
			if err != nil {
				return err
			}
			if err = visit(rowData{recordKey{kind, key}, str(value["projectId"]), data}); err != nil {
				return err
			}
		}
	}
	for key, value := range s.Idempotency {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		project, _, _ := strings.Cut(key, "\x00")
		if err = visit(rowData{recordKey{receipts, key}, project, data}); err != nil {
			return err
		}
	}
	return nil
}

func (m *MySQLStore) readRows(ctx context.Context, tx *sql.Tx, manifest []byte, runtime bool) (*State, fingerprints, error) {
	var counts map[string]int
	if err := json.Unmarshal(manifest, &counts); err != nil || counts == nil {
		return nil, nil, errors.New("invalid record manifest")
	}
	s := emptyState()
	for kind := range counts {
		if kind != receipts {
			s.bucket(kind)
		}
	}
	if runtime {
		if err := m.loadCold(ctx, tx, s, counts); err != nil {
			return nil, nil, err
		}
	}
	seen := fingerprints{}
	for _, table := range tables {
		if runtime && (table == "wb_event" || table == "wb_raw") {
			continue
		}
		rows, err := tx.QueryContext(ctx, "SELECT kind, object_key, payload FROM "+table+" WHERE namespace = ?", m.namespace)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var key recordKey
			var data []byte
			if err = rows.Scan(&key.kind, &key.id, &data); err != nil {
				rows.Close()
				return nil, nil, err
			}
			if _, exists := seen[key]; exists || tableFor(key.kind) != table || counts[key.kind] <= 0 {
				rows.Close()
				return nil, nil, errors.New("inconsistent workbench record")
			}
			if key.kind == receipts {
				var receipt Receipt
				err = json.Unmarshal(data, &receipt)
				s.Idempotency[key.id] = receipt
			} else {
				var value Record
				err = json.Unmarshal(data, &value)
				s.bucket(key.kind)[key.id] = value
			}
			if err != nil {
				rows.Close()
				return nil, nil, err
			}
			seen[key] = sha256.Sum256(data)
			counts[key.kind]--
		}
		if err = rows.Err(); err != nil {
			return nil, nil, err
		}
		rows.Close()
	}
	for _, n := range counts {
		if n != 0 {
			return nil, nil, errors.New("incomplete workbench records")
		}
	}
	return s, seen, nil
}

func (m *MySQLStore) writeRows(ctx context.Context, tx *sql.Tx, s *State) (fingerprints, error) {
	next := fingerprints{}
	if err := m.writeBatches(ctx, tx, s, next, nil); err != nil {
		return nil, err
	}
	for key := range m.seen {
		if s.cold != nil && (key.kind == "events" || key.kind == "raw") {
			continue
		}
		if _, ok := next[key]; ok {
			continue
		}
		hash := sha256.Sum256([]byte(key.id))
		result, err := tx.ExecContext(ctx, "DELETE FROM "+tableFor(key.kind)+" WHERE namespace=? AND kind=? AND key_hash=?", m.namespace, key.kind, hash[:])
		if err != nil {
			return nil, err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return nil, fmt.Errorf("missing row in %s", tableFor(key.kind))
		}
	}
	return next, nil
}

func (m *MySQLStore) writeBatches(ctx context.Context, tx *sql.Tx, s *State, next fingerprints, stage *eventStage) error {
	var batch []rowData
	var size int
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		columns := "namespace,kind,key_hash,object_key,project_id,payload"
		tuple := "(?,?,?,?,?,?),"
		update := "project_id=VALUES(project_id), payload=VALUES(payload)"
		if batch[0].kind == "events" {
			columns += ",page_key,search_text,event_level,event_module,event_type,log_type,attempt_id"
			tuple = "(?,?,?,?,?,?,?,?,?,?,?,?,?),"
			update += ",page_key=VALUES(page_key),search_text=VALUES(search_text),event_level=VALUES(event_level),event_module=VALUES(event_module),event_type=VALUES(event_type),log_type=VALUES(log_type),attempt_id=VALUES(attempt_id)"
		}
		args := make([]any, 0, len(batch)*6)
		for _, r := range batch {
			hash := sha256.Sum256([]byte(r.id))
			args = append(args, m.namespace, r.kind, hash[:], r.id, r.project, r.body)
			if r.kind == "events" {
				fields, err := eventColumns(r.body)
				if err != nil {
					return err
				}
				args = append(args, fields...)
			}
		}
		values := strings.TrimSuffix(strings.Repeat(tuple, len(batch)), ",")
		query := "INSERT INTO " + tableFor(batch[0].kind) + " (" + columns + ") VALUES " + values + " ON DUPLICATE KEY UPDATE " + update
		if s.cold != nil && (batch[0].kind == "raw" || batch[0].kind == "events") {
			// Published run IDs and asset IDs are immutable. Reject accidental overwrites.
			query = "INSERT INTO " + tableFor(batch[0].kind) + " (" + columns + ") VALUES " + values
		}
		_, err := tx.ExecContext(ctx, query, args...)
		batch = nil
		size = 0
		return err
	}
	visit := func(r rowData) error {
		if s.cold != nil && (r.kind == "events" || r.kind == "raw") {
			key, _ := json.Marshal(r.id)
			stored := int64(len(key) + len(r.body) + 2)
			if r.kind == "events" {
				s.cold.eventCount++
				s.cold.eventBytes += stored
				s.cold.byProject[r.project] += stored
			} else {
				s.cold.raw[r.id] = rawSize{stored: stored, decoded: int64(num(s.Objects["raw"][r.id]["size"]))}
			}
		} else {
			hash := sha256.Sum256(r.body)
			next[r.recordKey] = hash
			if old, ok := m.seen[r.recordKey]; ok && old == hash {
				return nil
			}
		}
		if len(batch) > 0 && (batch[0].kind != r.kind || len(batch) >= 250 || size+len(r.body) > 1<<20) {
			if err := flush(); err != nil {
				return err
			}
		}
		batch = append(batch, r)
		size += len(r.body)
		return nil
	}
	var err error
	if stage != nil {
		err = stage.replay(visit)
	} else {
		err = walkRecords(s, nil, visit)
	}
	if err != nil {
		return err
	}
	return flush()
}
