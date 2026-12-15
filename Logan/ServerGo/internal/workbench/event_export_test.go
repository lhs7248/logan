package workbench

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func downloadEvents(t *testing.T, s *Server, id string) Record {
	t.Helper()
	r := httptest.NewRequest("GET", Base+"/exports/"+id+"/content", nil)
	r.Header.Set("Authorization", "Bearer secret")
	r.Header.Set("X-Project-ID", "p")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var out Record
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("invalid export status %d length %d", w.Code, w.Body.Len())
	}
	return out
}

func TestMySQLExportCompare(t *testing.T) {
	open := exportDB(t)
	s := open()
	defer func() { s.Close() }()
	aid := upload(t, s, "p", "many.jsonl", strings.Repeat("{\"level\":\"info\",\"content\":\"hello 世界\",\"password\":\"hidden\"}\n", 1002)+"bad\n")
	parse := func(format, key string) string {
		_, out := req(t, s, "POST", "/assets/"+aid+"/parse-runs", "p", key, "", Record{"format": format, "mode": "skip_invalid_records"})
		rid := str(data(t, out)["id"])
		if format == "text" {
			waitParseStatus(t, s, rid, "succeeded")
		} else {
			waitParseStatus(t, s, rid, "partial")
		}
		return rid
	}
	left := parse("jsonl", "left")
	right := parse("text", "right")
	same := parse("jsonl", "same")
	_, out := req(t, s, "POST", "/exports", "p", "export", "", Record{"kind": "events", "runId": left, "query": "世界", "level": "INFO"})
	eid := str(data(t, out)["id"])
	s.mu.Lock()
	snapshot, _ := json.Marshal(s.state.Objects["exports"][eid])
	s.mu.Unlock()
	if len(snapshot) > 1024 || strings.Contains(string(snapshot), "hidden") {
		t.Fatal("saved event bodies")
	}
	s.Close()
	s = open()
	payload := downloadEvents(t, s, eid)
	events := sliceOf(payload["events"])
	if len(events) != 1002 || num(payload["total"]) != 1002 || payload["truncated"] != false {
		t.Fatal("incomplete export", len(events))
	}
	for i, ev := range events {
		if num(record(ev)["line"]) != i+1 || record(record(ev)["fields"])["password"] != "[REDACTED]" {
			t.Fatal("order or masking", i)
		}
	}
	compare := func(a, b string) Record {
		code, res := compareTestRuns(t, s, a, b)
		if code != 200 {
			t.Fatal(code, res)
		}
		return data(t, res)
	}
	if v := compare(left, same); num(v["unchangedCount"]) != 1002 || len(sliceOf(v["differences"])) != 0 {
		t.Fatal("identical events differ")
	}
	for _, test := range []struct{ a, b, key string }{{left, right, "addedCount"}, {right, left, "removedCount"}} {
		v := compare(test.a, test.b)
		differences := sliceOf(v["differences"])
		if num(v["changedCount"]) != 1002 || num(v[test.key]) != 1 || v["truncated"] != true || len(differences) != 1000 {
			t.Fatal(v["changedCount"], v[test.key], len(differences))
		}
		for i, row := range differences {
			if num(record(row)["line"]) != i+1 || len(str(record(row)["leftHash"])) != 64 {
				t.Fatal(i)
			}
		}
	}
}

func exportDB(t *testing.T) func() *Server {
	return exportDBWithLimit(t, 0)
}

func exportDBWithLimit(t *testing.T, limit int64) func() *Server {
	t.Helper()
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
	t.Cleanup(func() { pool.Close() })
	ns := id()
	dir := t.TempDir()
	open := func() *Server {
		m, err := NewMySQLStore(db, ns)
		if err != nil {
			t.Fatal(err)
		}
		cfg := queueConfig(t, dir)
		cfg.MaxEventBytes = limit
		cfg.Store = m
		cfg.Tokens[0].Permissions = []string{"export"}
		s, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	return open
}

type exportSink struct {
	header              http.Header
	code, writes, bytes int
	sample              func()
}

func (w *exportSink) Header() http.Header  { return w.header }
func (w *exportSink) WriteHeader(code int) { w.code = code }
func (w *exportSink) Write(p []byte) (int, error) {
	w.bytes += len(p)
	w.writes++
	w.sample()
	return len(p), nil
}
func TestEventExportLoad(t *testing.T) {
	if os.Getenv("LOGAN_HTTP_LOAD") != "1" {
		t.Skip("opt in on disposable MySQL")
	}
	s := exportDB(t)()
	defer s.Close()
	for _, n := range []int{1000, 10000} {
		name := fmt.Sprintf("export-%d", n)
		aid := upload(t, s, "p", name+".txt", strings.Repeat(strings.Repeat("sample ", 80)+"\n", n))
		rid := enqueueTest(t, s, aid, name)
		waitParseStatus(t, s, rid, "succeeded")
		_, out := req(t, s, "POST", "/exports", "p", "create-"+name, "", Record{"runId": rid, "kind": "events"})
		eid := str(data(t, out)["id"])
		req := httptest.NewRequest("GET", Base+"/exports/"+eid+"/content", nil)
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("X-Project-ID", "p")
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		base, peak := m.HeapAlloc, m.HeapAlloc
		sink := &exportSink{header: http.Header{}, sample: func() {
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
		}}
		start := time.Now()
		s.ServeHTTP(sink, req)
		if sink.code != 200 || sink.bytes < n*1100 || sink.writes < 2 {
			t.Fatal(sink.code, sink.bytes, sink.writes)
		}
		t.Logf("rows=%d bytes=%d writes=%d elapsed=%v sampled heap delta=%.2f MiB", n, sink.bytes, sink.writes, time.Since(start), float64(peak-base)/(1<<20))
		second := enqueueTest(t, s, aid, name+"-again")
		waitParseStatus(t, s, second, "succeeded")
		runtime.GC()
		runtime.ReadMemStats(&m)
		base = m.HeapAlloc
		start = time.Now()
		code, res := compareTestRuns(t, s, rid, second)
		runtime.ReadMemStats(&m)
		if code != 200 || num(record(res["data"])["unchangedCount"]) != n {
			t.Fatal(code, res)
		}
		t.Logf("comparison rows=%d unchanged elapsed=%v end heap delta=%.2f MiB", n, time.Since(start), float64(int64(m.HeapAlloc)-int64(base))/(1<<20))

	}
}

func TestEventExportPublicationAndExpiry(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	a := upload(t, s, "p", "snapshot.txt", "immutable")
	r := enqueueTest(t, s, a, "snapshot")
	waitParseStatus(t, s, r, "succeeded")
	s.mu.Lock()
	run := s.state.Objects["parseRuns"][r]
	q := request{s: s, project: "p"}
	before, _, problem := q.createEventExport(Record{"id": r, "status": "queued", "expiresAt": run["expiresAt"]}, nil)
	s.mu.Unlock()
	if problem != nil {
		t.Fatal(problem)
	}
	if p := downloadEvents(t, s, str(record(before)["id"])); num(p["total"]) != 0 || len(sliceOf(p["events"])) != 0 {
		t.Fatal(p)
	}
	_, out := req(t, s, "POST", "/exports", "p", "export", "", Record{"kind": "events", "runId": r, "query": "immutable"})
	id := str(data(t, out)["id"])
	path := "/exports/" + id + "/content"
	if code, _ := req(t, s, "GET", path, "demo", "", "", nil); code != 404 {
		t.Fatal(code)
	}
	s.mu.Lock()
	s.cfg.Tokens[0].Permissions = nil
	s.mu.Unlock()
	if code, _ := req(t, s, "GET", path, "p", "", "", nil); code != 403 {
		t.Fatal(code)
	}
	s.mu.Lock()
	s.cfg.Tokens[0].Permissions = []string{"export"}
	s.state.Objects["parseRuns"][r]["expiresAt"] = time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	s.mu.Unlock()
	if code, _ := req(t, s, "GET", path, "p", "", "", nil); code != 410 {
		t.Fatal(code)
	}
}

func compareTestRuns(t *testing.T, s *Server, a, b string) (int, map[string]any) {
	return req(t, s, "GET", "/parse-runs/"+a+"/comparison?otherRunId="+b, "p", "", "", nil)
}
