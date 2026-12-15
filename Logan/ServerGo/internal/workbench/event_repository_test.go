package workbench

import (
	"context"
	"fmt"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestEventPageOrder(t *testing.T) {
	var last string
	for _, ts := range []string{"2026-01-01T00:00:00Z", "2026-01-01T00:00:00.000000001Z", "2026-01-01T00:00:00.1Z", "2026-01-01T00:00:01Z", ""} {
		fields, err := eventColumns([]byte(fmt.Sprintf(`{"time":%q,"line":42,"id":"a"}`, ts)))
		if err != nil || fields[0].(string) <= last {
			t.Fatalf("wrong order for %q: %v", ts, err)
		}
		last = fields[0].(string)
	}
	if foldLevel("K") != foldLevel("k") {
		t.Fatal("Unicode case folding")
	}
}

func TestEventPageMySQL(t *testing.T) {
	dsn := os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ns := id()
	m, err := NewMySQLStore(db, ns)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	state, err := m.Load()
	if err != nil {
		t.Fatal(err)
	}
	run := Record{"id": "r", "projectId": "p", "status": "succeeded", "eventCount": 10000}
	state.bucket("parseRuns")["r"] = run
	events := state.bucket("events")
	for i := 1; i <= 10000; i++ {
		key := fmt.Sprint(i)
		ev := Record{"projectId": "p", "runId": "r", "line": i, "id": key, "content": "ordinary", "time": "2026-01-01T00:00:00Z"}
		if i%17 == 0 {
			ev["time"] = ""
		}
		if i%97 == 0 {
			ev["time"] = "2026-01-01T00:00:00.000000001Z"
			ev["content"] = "中文 🌏 A%_"
			ev["level"] = "error"
			ev["module"] = "net"
			ev["logType"] = 7
			ev["schema"] = "xlb.page-diagnostic"
			ev["pageAttemptId"] = "attempt"
		}
		events[key] = ev
	}
	events["other"] = Record{"id": "other", "projectId": "q", "runId": "r", "line": 1}
	events["another"] = Record{"id": "another", "projectId": "p", "runId": "x", "line": 1}
	if err = m.Save(state); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec("UPDATE wb_event SET page_key=NULL WHERE namespace=? AND line_no=1", ns); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Load(); err == nil {
		t.Fatal("incomplete index admitted")
	}
	if err = m.ReindexEvents(); err != nil {
		t.Fatal(err)
	}
	state, err = m.Load()
	if err != nil {
		t.Fatal(err)
	}
	q := request{project: "p", s: &Server{state: state, store: m}, r: httptest.NewRequest("GET", "/", nil)}
	for _, raw := range []string{"", "unknownTime=only", "unknownTime=exclude", "query=中文+🌏+a%25_", "level=Error&module=net&type=7", "module=NET", "level=ERROR&module=net&query=中文+🌏+a%25_", "level=ERROR&query=absent", "pageAttemptId=attempt", "start=2026-01-01T00:00:00.000000001Z&end=2026-01-01T00:00:00.000000001Z"} {
		v, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		f, e := q.eventFilter(run, v)
		if e != nil {
			t.Fatal(e)
		}
		want := f.selectEvents(state.bucket("events"))
		cursor := ""
		var got []Record
		for {
			p, err := m.page(context.Background(), f, cursor, 200)
			if err != nil || p.total != len(want) {
				t.Fatalf("%s: total %d want %d err %v", raw, p.total, len(want), err)
			}
			got = append(got, p.events...)
			if p.next == "" {
				break
			}
			if len(got) >= len(want) || p.next == cursor {
				t.Fatal("invalid next cursor")
			}
			cursor = p.next
		}
		if len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
			t.Fatalf("ordering or content mismatch: %s", raw)
		}
	}
	f, _ := q.eventFilter(run, url.Values{})
	near, err := m.near(t.Context(), f, 97)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := (memoryEvents{events: state.bucket("events")}).near(t.Context(), f, 97)
	if err != nil || len(near) != 11 || !reflect.DeepEqual(near, expected) {
		t.Fatal("context mismatch", err)
	}
	page, err := m.page(t.Context(), f, f.hash+":9500", 10)
	if err != nil || len(page.events) != 10 || page.next == "" {
		t.Fatal("legacy continuation", err)
	}
	other := f
	other.project = "q"
	if _, err = m.page(t.Context(), other, page.next, 10); err != badCursor {
		t.Fatal("cross-project cursor accepted")
	}
	var plan string
	columns, err := eventColumns([]byte(`{"time":"","line":8000,"id":"8000"}`))
	if err != nil {
		t.Fatal(err)
	}
	err = pool.QueryRow("EXPLAIN ANALYZE SELECT page_key,payload FROM wb_event FORCE INDEX (event_page) WHERE namespace=? AND project_id=? AND run_id=? AND page_key>? ORDER BY page_key LIMIT 201", ns, "p", "r", columns[0]).Scan(&plan)
	if err != nil || !strings.Contains(plan, "range scan") || strings.Contains(plan, "Sort:") {
		t.Fatalf("unexpected plan %v %s", err, plan)
	}
	t.Log(plan)
	// Deliberately remove in-memory events to verify HTTP dispatch reads the repository.
	delete(state.Objects, "events")
	q.s.mu.Lock()
	defer q.s.mu.Unlock()
	result, status, problem := q.readEvents(run, "events")
	if status != 200 || problem != nil || len(result.(Record)["events"].([]Record)) != 100 {
		t.Fatalf("route: %d %v", status, problem)
	}
}

func TestSharedPublishedCount(t *testing.T) {
	m := &MySQLStore{}
	entered, release := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, e := m.publishedCount(t.Context(), "p", func() (int, error) { close(entered); <-release; return 0, nil })
		result <- e
	}()
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	unexpected := func() (int, error) { t.Error("duplicate scan"); return 1, nil }
	if _, e := m.publishedCount(ctx, "p", unexpected); e != context.Canceled {
		t.Error(e)
	}
	if n, e := m.publishedCount(t.Context(), "q", func() (int, error) { return 7, nil }); e != nil || n != 7 {
		t.Error(n, e)
	}
	close(release)
	if e := <-result; e != nil {
		t.Fatal(e)
	}
	if n, e := m.publishedCount(t.Context(), "p", unexpected); e != nil || n != 0 {
		t.Error(n, e)
	}
	if _, e := m.publishedCount(t.Context(), "failed", func() (int, error) { return 0, context.Canceled }); e == nil {
		t.Error("lost failure")
	}
	if n, e := m.publishedCount(t.Context(), "failed", func() (int, error) { return 3, nil }); e != nil || n != 3 {
		t.Error(n, e)
	}
}
