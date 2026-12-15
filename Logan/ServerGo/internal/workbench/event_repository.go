package workbench

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Workbench runs publish immutable event sets. A new parse gets its own run ID.
type eventFilter struct {
	project, run, hash string
	values             url.Values
	start, end         time.Time
	published          bool
	eventCount         int
}
type eventPage struct {
	events []Record
	total  int
	next   string
}
type eventRepository interface {
	page(context.Context, eventFilter, string, int) (eventPage, error)
	near(context.Context, eventFilter, int) ([]Record, error)
}

type memoryEvents struct{ events map[string]Record }

func (m memoryEvents) page(ctx context.Context, f eventFilter, cursor string, limit int) (eventPage, error) {
	offset, err := legacyOffset(cursor, f.hash)
	if err != nil {
		return eventPage{}, err
	}
	events := f.selectEvents(m.events)
	if offset > len(events) {
		return eventPage{}, badCursor
	}
	n := min(limit, len(events)-offset)
	p := eventPage{events: events[offset : offset+n], total: len(events)}
	if offset+n < len(events) {
		p.next = f.hash + ":" + strconv.Itoa(offset+n)
	}
	return p, nil
}

var badCursor = errors.New("invalid event cursor")

func legacyOffset(cursor, hash string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	prefix, value, ok := strings.Cut(cursor, ":")
	offset, err := strconv.Atoi(value)
	if !ok || prefix != hash || err != nil || offset < 0 {
		return 0, badCursor
	}
	return offset, nil
}

// Use the smallest code point in each SimpleFold cycle to match strings.EqualFold.
func foldLevel(s string) string {
	return strings.Map(foldLevelRune, s)
}
func foldLevelRune(r rune) rune {
	smallest := r
	for n := unicode.SimpleFold(r); n != r; n = unicode.SimpleFold(n) {
		smallest = min(smallest, n)
	}
	return smallest
}

// Fixed-width UTC time preserves nanosecond ordering. Unknown times sort last.
func timeKey(t time.Time) string { return t.UTC().Format("20060102150405.000000000") }
func eventColumns(data []byte) ([]any, error) {
	var ev Record
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, err
	}
	stamp := "~"
	if raw := str(ev["time"]); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return nil, err
		}
		stamp = timeKey(t)
	}
	key := fmt.Sprintf("%s/%020d/%s", stamp, num(ev["line"]), str(ev["id"]))
	attempt := ""
	if str(ev["schema"]) == "xlb.page-diagnostic" {
		attempt = str(ev["pageAttemptId"])
	}
	return []any{key, strings.ToLower(str(ev["content"])), foldLevel(str(ev["level"])), str(ev["module"]), fmt.Sprint(ev["type"]), fmt.Sprint(ev["logType"]), attempt}, nil
}

func (f eventFilter) condition(namespace string) (string, []any) {
	where := "namespace=? AND project_id=? AND run_id=?"
	args := []any{namespace, f.project, f.run}
	add := func(expr string, values ...any) {
		where += " AND " + expr
		args = append(args, values...)
	}
	if !f.start.IsZero() {
		add("page_key >= ? AND page_key < '~'", timeKey(f.start))
	}
	if !f.end.IsZero() {
		// Every key at the inclusive end starts with the timestamp followed by a slash.
		add("page_key < ?", timeKey(f.end)+"0")
	}
	switch f.values.Get("unknownTime") {
	case "only":
		add("page_key >= '~'")
	case "exclude":
		add("page_key < '~'")
	}
	if v := f.values.Get("level"); v != "" {
		add("event_level=?", foldLevel(v))
	}
	if v := f.values.Get("module"); v != "" {
		add("event_module=?", v)
	}
	if v := f.values.Get("type"); v != "" {
		add("(event_type=? OR log_type=?)", v, v)
	}
	if v := f.values.Get("pageAttemptId"); v != "" {
		add("attempt_id=?", v)
	}
	// Check structured predicates before scanning the content blob.
	if v := f.values.Get("query"); v != "" {
		add("LOCATE(CAST(? AS BINARY), search_text)>0", strings.ToLower(v))
	}
	return where, args
}

func (m *MySQLStore) page(ctx context.Context, f eventFilter, cursor string, limit int) (eventPage, error) {
	return m.pageBounded(ctx, f, cursor, limit, 0)
}

// Only immutable published results share counts. Waiters do not borrow a
// connection and may cancel independently. Failed loads leave no cache entry.
func (m *MySQLStore) publishedCount(ctx context.Context, key string, load func() (int, error)) (int, error) {
	for {
		m.countMu.Lock()
		if n, ok := m.counts[key]; ok {
			m.countMu.Unlock()
			return n, nil
		}
		if done := m.counting[key]; done != nil {
			m.countMu.Unlock()
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-done:
				continue
			}
		}
		if m.counting == nil {
			m.counting = make(map[string]chan struct{})
		}
		done := make(chan struct{})
		m.counting[key] = done
		m.countMu.Unlock()
		defer func() {
			m.countMu.Lock()
			delete(m.counting, key)
			close(done)
			m.countMu.Unlock()
		}()
		n, err := load()
		if err == nil {
			m.countMu.Lock()
			if m.counts == nil || len(m.counts) >= 256 {
				m.counts = make(map[string]int)
			}
			m.counts[key] = n
			m.countMu.Unlock()
		}
		return n, err
	}
}

func (m *MySQLStore) pageBounded(ctx context.Context, f eventFilter, cursor string, limit, budget int) (eventPage, error) {
	var p eventPage
	prefix := digest([]byte(m.namespace+"\x00"+f.project+"\x00"+f.hash)) + "."
	var after []byte
	var offset int
	var err error
	if strings.HasPrefix(cursor, prefix) {
		if len(cursor) > 420 {
			return p, badCursor
		}
		after, err = base64.RawURLEncoding.DecodeString(strings.TrimPrefix(cursor, prefix))
		if err != nil || len(after) == 0 || len(after) > 256 {
			return p, badCursor
		}
	} else if offset, err = legacyOffset(cursor, f.hash); err != nil {
		return p, err
	}
	where, args := f.condition(m.namespace)
	const source = " FROM wb_event FORCE INDEX (event_page) WHERE "
	var tx *sql.Tx
	begin := func() error {
		var e error
		tx, e = m.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		return e
	}
	defer func() {
		if tx != nil {
			tx.Rollback()
		}
	}()
	count := func() (int, error) {
		if e := begin(); e != nil {
			return 0, e
		}
		var n int
		e := tx.QueryRowContext(ctx, "SELECT COUNT(*)"+source+where, args...).Scan(&n)
		return n, e
	}
	switch {
	case !f.published:
		p.total, err = count()
	case len(f.values) == 0 && f.eventCount > 0:
		p.total = f.eventCount
	default:
		p.total, err = m.publishedCount(ctx, prefix, count)
	}
	if err != nil {
		return p, err
	}
	if offset > p.total {
		return p, badCursor
	}
	if p.total == 0 && after == nil {
		p.events = []Record{}
		return p, nil
	}
	if tx == nil {
		if err = begin(); err != nil {
			return p, err
		}
	}
	if after != nil {
		var valid int
		err = tx.QueryRowContext(ctx, "SELECT 1"+source+where+" AND page_key=?", append(args, after)...).Scan(&valid)
		if err == sql.ErrNoRows {
			return p, badCursor
		}
		if err != nil {
			return p, err
		}
		where += " AND page_key>?"
		args = append(args, after)
	}
	query := "SELECT page_key,payload" + source + where + " ORDER BY page_key LIMIT ?"
	args = append(args, limit+1)
	if offset > 0 {
		query += " OFFSET ?"
		args = append(args, offset)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	p.events = []Record{}
	var last []byte
	size := 0
	for rows.Next() {
		if len(p.events) == limit || budget > 0 && size >= budget {
			p.next = prefix + base64.RawURLEncoding.EncodeToString(last)
			break
		}
		var data []byte
		if err = rows.Scan(&last, &data); err != nil {
			return p, err
		}
		var event Record
		if err = json.Unmarshal(data, &event); err != nil {
			return p, err
		}
		size += len(data)
		p.events = append(p.events, event)
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	if err = rows.Close(); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

const contextRadius = 5

func (m memoryEvents) near(ctx context.Context, f eventFilter, line int) ([]Record, error) {
	result := []Record{}
	for _, ev := range f.selectEvents(m.events) {
		if delta := num(ev["line"]) - line; delta >= -contextRadius && delta <= contextRadius {
			result = append(result, ev)
		}
	}
	return result, nil
}

// Context is defined by original source lines, even if some lines failed parsing.
func (m *MySQLStore) near(ctx context.Context, f eventFilter, line int) ([]Record, error) {
	return m.queryEvents(ctx, `SELECT payload FROM wb_event FORCE INDEX (run_line)
 WHERE namespace=? AND project_id=? AND run_id=? AND line_no BETWEEN ? AND ?
 ORDER BY page_key`, m.namespace, f.project, f.run, line-contextRadius, line+contextRadius)
}

func (m *MySQLStore) queryEvents(ctx context.Context, query string, args ...any) ([]Record, error) {
	rows, err := m.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Record{}
	for rows.Next() {
		var data []byte
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		var ev Record
		if err = json.Unmarshal(data, &ev); err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	return events, rows.Err()
}
