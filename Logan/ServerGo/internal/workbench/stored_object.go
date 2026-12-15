package workbench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"
)

// Background work and SDK ingestion can run without an HTTP request.
func (q *request) readContext() (context.Context, context.CancelFunc) {
	ctx := context.Background()
	if q.r != nil {
		ctx = q.r.Context()
	}
	return context.WithTimeout(ctx, 15*time.Second)
}

// Pending records take precedence, including raw uploads parsed before commit.
// A database read never populates the pending bucket.
func (q *request) storedObject(kind, id string) (Record, *apiError) {
	r := q.s.state.bucket(kind)[id]
	if m, ok := q.s.store.(*MySQLStore); ok && r == nil {
		ctx, cancel := q.readContext()
		defer cancel()
		hash := sha256.Sum256([]byte(id))
		var data []byte
		err := m.reader.QueryRowContext(ctx, "SELECT payload FROM "+tableFor(kind)+" WHERE namespace=? AND kind=? AND key_hash=? AND project_id=? AND object_key=?", m.namespace, kind, hash[:], q.project, id).Scan(&data)
		switch err {
		case sql.ErrNoRows:
		case nil:
			if json.Unmarshal(data, &r) != nil || r == nil {
				return nil, fail(503, "STORE_CORRUPT", "Stored object could not be read")
			}
		default:
			return nil, fail(503, "STORE_UNAVAILABLE", "Storage unavailable")
		}
	}
	if r == nil || r["projectId"] != q.project {
		return nil, fail(404, "NOT_FOUND", "Object not found in this project")
	}
	if kind == "events" && (recordExpired(r) || recordExpired(q.s.state.Objects["parseRuns"][str(r["runId"])])) {
		return nil, fail(410, "SOURCE_EXPIRED", "Event expired")
	}
	return r, nil
}
