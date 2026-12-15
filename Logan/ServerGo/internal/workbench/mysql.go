package workbench

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"sync"
	"time"

	"gorm.io/gorm"
)

// MySQLStore uses an explicitly migrated namespace row. A dedicated advisory
// lock connection fences whole-runtime workers and a revision CAS rejects stale
// state. This first adapter intentionally allows one workbench writer per
// namespace; it does not claim multi-instance job execution or horizontal scale.
type MySQLStore struct {
	reader              *sql.DB
	countMu             sync.Mutex
	counts              map[string]int
	counting            map[string]chan struct{}
	seen                fingerprints
	lease               *sql.Conn
	namespace, lockName string
	revision            int64
	mu                  sync.Mutex
	closed              bool
}

func NewMySQLStore(db *gorm.DB, namespace string) (*MySQLStore, error) {
	if db == nil || namespace == "" || len(namespace) > 128 {
		return nil, errors.New("database and bounded workbench namespace required")
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, err
	}
	name := "workbench:" + digest([]byte(namespace))[:48]
	var locked int
	if err = conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", name).Scan(&locked); err != nil || locked != 1 {
		conn.Close()
		return nil, errors.New("workbench database lease unavailable")
	}
	return &MySQLStore{reader: pool, lease: conn, namespace: namespace, lockName: name}, nil
}
func (m *MySQLStore) Load() (*State, error) {
	return m.loadIndexed(false, false)
}

// ReindexEvents rebuilds projections while holding the exclusive runtime lease.
func (m *MySQLStore) ReindexEvents() error {
	_, err := m.loadIndexed(true, false)
	return err
}

func (m *MySQLStore) loadIndexed(rebuild, runtime bool) (*State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("store closed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var missing bool
	if err := m.lease.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM wb_event WHERE namespace=? AND page_key IS NULL)", m.namespace).Scan(&missing); err != nil {
		return nil, err
	}
	if missing && !rebuild {
		return nil, errors.New("run workbench-migrate -direction index before opening this namespace")
	}
	var revision int64
	var payload []byte
	var storedName string
	err := m.lease.QueryRowContext(ctx, "SELECT revision, payload, namespace FROM workbench_state WHERE namespace = ?", m.namespace).Scan(&revision, &payload, &storedName)
	if errors.Is(err, sql.ErrNoRows) {
		if err := m.checkEmpty(ctx); err != nil {
			return nil, err
		}
		m.revision = 0
		m.seen = nil
		state := emptyState()
		if runtime {
			state.cold = newColdState()
		}
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	if storedName != m.namespace {
		return nil, errors.New("namespace spelling mismatch")
	}
	if !bytes.HasPrefix(payload, []byte(recordFormat)) {
		return nil, errors.New("offline workbench migration required: apply 002_records.sql and run workbench-migrate")
	}
	tx, err := m.lease.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	state, seen, err := m.readRows(ctx, tx, payload[len(recordFormat):], runtime)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	m.seen = seen
	m.revision = revision
	if rebuild {
		for key := range seen {
			if key.kind == "events" {
				delete(seen, key)
			}
		}
		if err := m.save(state, true); err != nil {
			return nil, err
		}
	}
	return state, nil
}

func manifestCounts(s *State) map[string]int {
	counts := map[string]int{receipts: len(s.Idempotency)}
	for kind, bucket := range s.Objects {
		counts[kind] = len(bucket)
	}
	if s.cold != nil {
		counts["events"] += s.cold.eventCount
		if s.pending != nil {
			counts["events"] += s.pending.count
		}
		counts["raw"] += len(s.cold.raw)
	}
	return counts
}
func encodeManifest(counts map[string]int) []byte {
	data, _ := json.Marshal(counts)
	return append([]byte(recordFormat), data...)
}

func (m *MySQLStore) Save(state *State) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.save(state, false)
}

func (m *MySQLStore) save(state *State, verify bool) error {
	if m.closed {
		return errors.New("store closed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var tx *sql.Tx
	var err error
	if state.pending != nil {
		tx = state.pending.tx
		if tx == nil {
			return errors.New("missing event transaction")
		}
	} else {
		tx, err = m.beginWrite(ctx)
		if err != nil {
			return err
		}
	}
	defer tx.Rollback()
	committed := state
	if state.cold != nil {
		// Stage only accounting metadata. A rollback must leave the caller's
		// pending rows and quota counters unchanged, including on a retry.
		staged := *state
		cold := *state.cold
		cold.raw = maps.Clone(cold.raw)
		cold.byProject = maps.Clone(cold.byProject)
		if p := state.pending; p != nil {
			cold.eventCount += p.count
			cold.eventBytes += p.size
			cold.byProject[p.project] += p.size
			staged.pending = nil
		}

		staged.cold = &cold
		state = &staged
		if err = m.prepareCold(ctx, tx, state); err != nil {
			return err
		}
	}
	payload := encodeManifest(manifestCounts(state))
	next := m.revision + 1
	if m.revision == 0 {
		_, err = tx.ExecContext(ctx, "INSERT INTO workbench_state (namespace, revision, payload) VALUES (?, ?, ?)", m.namespace, next, payload)
	} else {
		var result sql.Result
		result, err = tx.ExecContext(ctx, "UPDATE workbench_state SET payload = ?, revision = ? WHERE namespace = ? AND revision = ?", payload, next, m.namespace, m.revision)
		if err == nil {
			if n, _ := result.RowsAffected(); n != 1 {
				return errors.New("database state revision conflict")
			}
		}
	}
	if err != nil {
		return err
	}

	seen, err := m.writeRows(ctx, tx, state)
	if err != nil {
		return err
	}
	if verify {
		restored, _, err := m.readRows(ctx, tx, payload[len(recordFormat):], false)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(restored, state) {
			return errors.New("migration round trip differs")
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if state.cold != nil {
		committed.cold = state.cold
		committed.pending = nil
		// Drop oversized parse maps as well as references to the row bodies.
		committed.Objects["events"] = map[string]Record{}
		committed.Objects["raw"] = map[string]Record{}
	}
	m.revision = next
	m.seen = seen
	return nil
}

// Convert runs under the same exclusive lease as the server. A reverse conversion
// rebuilds the original payload from current rows, including post-cutover writes.
func (m *MySQLStore) Convert(reverse bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("store closed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var revision int64
	var payload []byte
	err := m.lease.QueryRowContext(ctx, "SELECT revision, payload FROM workbench_state WHERE BINARY namespace = ?", m.namespace).Scan(&revision, &payload)
	if err != nil {
		return err
	}
	if bytes.HasPrefix(payload, []byte(recordFormat)) != reverse {
		return errors.New("namespace already in requested format")
	}
	if !reverse {
		var state State
		if err = json.Unmarshal(payload, &state); err != nil || state.Objects == nil || state.Idempotency == nil {
			return errors.New("invalid source state")
		}
		if err = m.checkEmpty(ctx); err != nil {
			return err
		}
		// Refuse a lossy conversion of unrecognised fields or large JSON numbers.
		encoded, err := json.Marshal(state)
		if err != nil {
			return err
		}
		var original, converted any
		for _, item := range []struct {
			data []byte
			dst  *any
		}{{payload, &original}, {encoded, &converted}} {
			decoder := json.NewDecoder(bytes.NewReader(item.data))
			decoder.UseNumber()
			if err = decoder.Decode(item.dst); err != nil {
				return err
			}
		}
		if !reflect.DeepEqual(original, converted) {
			return errors.New("conversion would change source JSON")
		}
		m.revision = revision
		m.seen = nil
		return m.save(&state, true)
	}
	tx, err := m.lease.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state, _, err := m.readRows(ctx, tx, payload[len(recordFormat):], false)
	if err != nil {
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "UPDATE workbench_state SET payload=?,revision=revision+1 WHERE namespace=? AND revision=? AND IS_USED_LOCK(?)=CONNECTION_ID()", data, m.namespace, revision, m.lockName)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return errors.New("migration lease or revision changed")
	}
	var stored []byte
	if err = tx.QueryRowContext(ctx, "SELECT payload FROM workbench_state WHERE namespace=?", m.namespace).Scan(&stored); err != nil {
		return err
	}
	if !bytes.Equal(data, stored) {
		return errors.New("reverse conversion differs")
	}
	for _, table := range tables {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE namespace=?", m.namespace); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (m *MySQLStore) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var released int
	_ = m.lease.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", m.lockName).Scan(&released)
	return m.lease.Close()
}

func (m *MySQLStore) checkEmpty(ctx context.Context) error {
	for _, table := range tables {
		var exists bool
		if err := m.lease.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+table+" WHERE namespace=?)", m.namespace).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return errors.New("target contains existing rows")
		}
	}
	return nil
}

func (m *MySQLStore) beginWrite(ctx context.Context) (*sql.Tx, error) {
	var held int
	if err := m.lease.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?) = CONNECTION_ID()", m.lockName).Scan(&held); err != nil || held != 1 {
		return nil, errors.New("database runtime lease lost")
	}
	return m.lease.BeginTx(ctx, nil)
}
