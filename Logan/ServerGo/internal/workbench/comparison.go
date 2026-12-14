package workbench

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
)

// compareRuns compares immutable publications from the same original asset.
// A strict failed publication stays empty; a later readable run never repairs or
// renumbers it. Results contain references and hashes, not duplicated log text.
func (q *request) compareRuns(left Record) (any, int, *apiError) {
	right, err := q.get("parseRuns", q.r.URL.Query().Get("otherRunId"))
	if err != nil {
		return nil, 0, err
	}
	if left["assetId"] != right["assetId"] {
		return nil, 0, fail(422, "DIFFERENT_SOURCE", "Compare parse versions of the same original asset")
	}
	for _, run := range []Record{left, right} {
		if run["status"] == "queued" || run["status"] == "running" {
			return nil, 0, fail(409, "PARSE_ACTIVE", "Wait for both parse attempts to finish")
		}
	}
	f, e := q.eventFilter(left, nil)
	if e != nil {
		return nil, 0, e
	}
	other, e := q.eventFilter(right, nil)
	if e != nil {
		return nil, 0, e
	}
	var diff comparison
	diff.differences = []Record{}
	if m, ok := q.s.store.(*MySQLStore); ok {
		e = q.readRepository(f, func(ctx context.Context, _ eventRepository) error { return m.compareLines(ctx, f, other, &diff) })
		if e != nil {
			return nil, 0, e
		}
		right, e = q.get("parseRuns", other.run)
		if e != nil {
			return nil, 0, e
		}
		if q.expired(right) {
			return nil, 0, fail(410, "SOURCE_EXPIRED", "Parsed events expired")
		}
	} else {
		type pair struct{ before, after Record }
		pairs := map[int]pair{}
		for _, ev := range q.s.state.bucket("events") {
			if ev["projectId"] != q.project || ev["runId"] != f.run && ev["runId"] != other.run {
				continue
			}
			n := num(ev["line"])
			pair := pairs[n]
			if ev["runId"] == f.run {
				pair.before = ev
			}
			if ev["runId"] == other.run {
				pair.after = ev
			}
			pairs[n] = pair
		}
		lines := make([]int, 0, len(pairs))
		for n := range pairs {
			lines = append(lines, n)
		}
		sort.Ints(lines)
		for _, n := range lines {
			pair := pairs[n]
			diff.add(n, pair.before, pair.after)
		}
	}
	summary := func(run Record) Record {
		return Record{"id": run["id"], "status": run["status"], "format": run["format"], "mode": run["mode"], "parserVersion": run["parserVersion"], "eventCount": run["eventCount"], "errorCount": run["errorCount"], "errors": run["errors"]}
	}
	return Record{"assetId": left["assetId"], "sameAsset": true, "left": summary(left), "right": summary(right), "addedCount": diff.added, "removedCount": diff.removed, "changedCount": diff.changed, "unchangedCount": diff.unchanged, "differences": diff.differences, "truncated": len(diff.differences) < diff.added+diff.removed+diff.changed}, 200, nil
}

type comparison struct {
	added, removed, changed, unchanged int
	differences                        []Record
}

func eventDigest(ev Record) string {
	if ev == nil {
		return ""
	}
	body, _ := json.Marshal(Record{"time": ev["time"], "level": ev["level"], "module": ev["module"], "content": ev["content"], "fields": ev["fields"]})
	return digest(body)
}
func (d *comparison) add(line int, before, after Record) {
	var l, r string
	kind := ""
	switch {
	case before == nil:
		d.added++
		kind = "added"
	case after == nil:
		d.removed++
		kind = "removed"
	default:
		l, r = eventDigest(before), eventDigest(after)
		if l == r {
			d.unchanged++
			return
		}
		d.changed++
		kind = "changed"
	}
	if len(d.differences) >= 1000 {
		return
	}
	if l == "" {
		l = eventDigest(before)
	}
	if r == "" {
		r = eventDigest(after)
	}
	d.differences = append(d.differences, Record{"line": line, "kind": kind, "leftEventId": before["id"], "rightEventId": after["id"], "leftHash": l, "rightHash": r})
}

// Materialize only the union of line numbers. The two indexed lookups run
// in a single statement snapshot. Equal lines never transfer their bodies.
// Keep the Go digest for the public hash and for JSON encoding differences.
func (m *MySQLStore) compareLines(ctx context.Context, left, right eventFilter, d *comparison) error {
	const query = `SELECT positions.line_no,
 CASE WHEN a.key_hash IS NULL THEN 'added'
      WHEN b.key_hash IS NULL THEN 'removed'
      WHEN CAST(JSON_EXTRACT(CONVERT(a.payload USING utf8mb4),'$.time','$.level','$.module','$.content','$.fields') AS BINARY)
         = CAST(JSON_EXTRACT(CONVERT(b.payload USING utf8mb4),'$.time','$.level','$.module','$.content','$.fields') AS BINARY)
      THEN 'unchanged' ELSE 'candidate' END AS classification,
 IF((SELECT classification)='unchanged',NULL,a.payload),
 IF((SELECT classification)='unchanged',NULL,b.payload)
 FROM (SELECT DISTINCT line_no FROM wb_event FORCE INDEX(run_line)
 WHERE namespace=? AND project_id=? AND run_id IN (?,?)) AS positions
 LEFT JOIN wb_event a FORCE INDEX(run_line)
 ON a.namespace=? AND a.project_id=? AND a.run_id=? AND a.line_no=positions.line_no
 LEFT JOIN wb_event b FORCE INDEX(run_line)
 ON b.namespace=? AND b.project_id=? AND b.run_id=? AND b.line_no=positions.line_no
 ORDER BY positions.line_no`
	rows, err := m.reader.QueryContext(ctx, query, m.namespace, left.project, left.run, right.run, m.namespace, left.project, left.run, m.namespace, left.project, right.run)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n int
		var kind string
		var a, b sql.RawBytes
		if err := rows.Scan(&n, &kind, &a, &b); err != nil {
			return err
		}
		if kind == "unchanged" {
			d.unchanged++
			continue
		}
		if len(d.differences) >= 1000 {
			if kind == "added" {
				d.added++
				continue
			}
			if kind == "removed" {
				d.removed++
				continue
			}
		}
		var before, after Record
		if a != nil {
			if err := json.Unmarshal(a, &before); err != nil {
				return err
			}
		}
		if b != nil {
			if err := json.Unmarshal(b, &after); err != nil {
				return err
			}
		}
		d.add(n, before, after)
	}
	return rows.Err()
}
