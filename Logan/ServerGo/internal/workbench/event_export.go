package workbench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// A published run is immutable. Capture the filter and publication state so
// an export requested before publication stays empty even after a retry.
func (q *request) createEventExport(run Record, values url.Values) (any, int, *apiError) {
	f, e := q.eventFilter(run, values)
	if e != nil {
		return nil, 0, e
	}
	exp := q.s.state.add("exports", q.project, Record{
		"kind": "events", "runId": f.run, "expiresAt": run["expiresAt"],
		"selection": f.values.Encode(), "filterHash": f.hash, "published": f.published,
	})
	return Record{"id": exp["id"], "expiresAt": exp["expiresAt"]}, 201, nil
}

func (q *request) prepareEventExport(exp Record) (any, int, *apiError) {
	run, e := q.get("parseRuns", str(exp["runId"]))
	if e != nil {
		return nil, 0, e
	}
	values, err := url.ParseQuery(str(exp["selection"]))
	if err != nil {
		return nil, 0, fail(503, "STORE_CORRUPT", "Invalid export selection")
	}
	f, e := q.eventFilter(run, values)
	if e != nil {
		return nil, 0, e
	}
	if f.hash != exp["filterHash"] || exp["published"] == true && !f.published {
		return nil, 0, fail(503, "STORE_CORRUPT", "Export snapshot unavailable")
	}
	f.published = exp["published"] == true
	q.eventExport = &f
	q.filename = "logan-export-" + str(exp["id"]) + ".json"
	return nil, 200, nil
}

func (q *request) checkExport(f eventFilter) *apiError {
	if q.s.closed || q.s.unhealthy != nil {
		return fail(503, "STORE_UNAVAILABLE", "Storage unavailable")
	}
	if e := q.permission("export"); e != nil {
		return e
	}
	run, e := q.get("parseRuns", f.run)
	if e != nil {
		return e
	}
	if q.expired(run) {
		return fail(410, "SOURCE_EXPIRED", "Export expired")
	}
	return nil
}

// Never hold a database connection while acquiring the state lock or waiting
// on the client. The file backend only indexes IDs of already resident events.
func (q *request) sendEventExport(w http.ResponseWriter) {
	f := *q.eventExport
	ctx := q.r.Context()
	m, sqlStore := q.s.store.(*MySQLStore)
	var ids []string
	if f.published && !sqlStore {
		q.s.mu.Lock()
		for _, ev := range f.orderedRefs(q.s.state.bucket("events")) {
			ids = append(ids, str(ev["id"]))
		}
		q.s.mu.Unlock()
	}
	out := bufio.NewWriterSize(w, 64<<10)
	started := false
	total := 0
	cursor := ""
	for {
		if ctx.Err() != nil {
			return
		}
		var page eventPage
		if f.published && sqlStore {
			var err error
			page, err = m.pageBounded(ctx, f, cursor, 128, 1<<20)
			if err != nil {
				if !started {
					writeError(w, q.trace, fail(503, "STORE_UNAVAILABLE", "Event query unavailable"))
				}
				return
			}
		}
		q.s.mu.Lock()
		problem := q.checkExport(f)
		q.s.mu.Unlock()
		if problem != nil {
			if !started {
				writeError(w, q.trace, problem)
			}
			return
		}
		if !started {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", q.filename))
			w.WriteHeader(http.StatusOK)
			started = true
			out.WriteString(`{"events":[`)
		}
		count := len(page.events)
		if !sqlStore {
			count = min(128, len(ids)-total)
		}
		for i := 0; i < count; i++ {
			if ctx.Err() != nil {
				return
			}
			q.s.mu.Lock()
			var ev Record
			if sqlStore {
				ev = page.events[i]
			} else {
				ev = q.s.state.Objects["events"][ids[total]]
			}
			if ev == nil || ev["runId"] != f.run || ev["projectId"] != f.project || recordExpired(ev) {
				q.s.mu.Unlock()
				return
			}
			masked := q.redactRecord(ev)
			q.s.mu.Unlock()
			data, err := json.Marshal(masked)
			if err != nil {
				return
			}
			if total > 0 {
				out.WriteByte(',')
			}
			if _, err = out.Write(data); err != nil {
				return
			}
			total++
		}
		if sqlStore {
			cursor = page.next
			if cursor == "" {
				if f.published && total != page.total {
					return
				}
				break
			}
		} else if total == len(ids) {
			break
		}
		if err := out.Flush(); err != nil {
			return
		}
		if flush, ok := w.(http.Flusher); ok {
			flush.Flush()
		}
	}
	fmt.Fprintf(out, `],"filterHash":%q,"runId":%q,"total":%d,"truncated":false}`, f.hash, f.run, total)
	out.Flush()
}
