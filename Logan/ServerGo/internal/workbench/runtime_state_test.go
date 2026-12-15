package workbench

import (
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func TestRuntimeStateMySQL(t *testing.T) {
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
	namespace := id()
	dir := t.TempDir()
	open := func() *Server {
		store, err := NewMySQLStore(db, namespace)
		if err != nil {
			t.Fatal(err)
		}
		s, err := Open(Config{Dir: dir, Store: store, Projects: []Project{{ID: "p"}}, Tokens: []Token{{Token: "secret", Actor: "alice", Projects: map[string]string{"p": "reviewer"}, Permissions: []string{"raw", "export"}}}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	defer func() { s.Close() }()
	content := strings.Repeat(`{"requestId":"same","content":"cold sample 🌏"}`+"\n", 500)
	asset := upload(t, s, "p", "input.jsonl", content)
	_, out := req(t, s, "POST", "/assets/"+asset+"/parse-runs", "p", "cold", "", Record{"format": "jsonl"})
	rid := str(data(t, out)["id"])
	if result := awaitRun(t, s, rid); result["status"] != "succeeded" {
		t.Fatal(result)
	}
	checkUsage := func() {
		t.Helper()
		var stored int64
		if err := pool.QueryRow("SELECT COALESCE(SUM(OCTET_LENGTH(object_key)+OCTET_LENGTH(payload)+4),0) FROM wb_event WHERE namespace=?", namespace).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		code, out := req(t, s, "GET", "/storage-usage", "p", "", "", nil)
		if code != 200 || int64(num(data(t, out)["eventBytes"])) != stored {
			t.Fatal(stored, code, out)
		}
	}
	assertCold := func() {
		t.Helper()
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.state.Objects["events"]) != 0 || len(s.state.Objects["raw"]) != 0 || s.state.cold.eventCount != 500 || s.state.rawBytes() != int64(len(content)) {
			t.Fatal("unexpected resident payload or missing accounting")
		}
		for k := range s.store.(*MySQLStore).seen {
			if k.kind == "events" || k.kind == "raw" {
				t.Fatal("retained cold fingerprint")
			}
		}
		q := request{s: s, project: "p"}
		raw, e := q.raw(s.state.Objects["assets"][asset])
		if e != nil || string(raw) != content {
			t.Fatal("raw lookup", e)
		}
	}
	assertCold()
	checkUsage()
	var rawRows int
	if err := pool.QueryRow("SELECT COUNT(*) FROM wb_raw WHERE namespace=?", namespace).Scan(&rawRows); err != nil || rawRows != 0 {
		t.Fatal("inline data", rawRows, err)
	}
	s.Close()
	s = open()
	assertCold()
	checkUsage()
	for _, path := range []string{"/parse-runs/" + rid + "/events?limit=7", "/parse-runs/" + rid + "/histogram?bins=24", "/events/" + rid + "-2/context", "/events/" + rid + "-2/related"} {
		code, r := req(t, s, "GET", path, "p", "", "", nil)
		if code != 200 {
			t.Fatal(path, code, r)
		}
		if strings.Contains(path, "histogram") {
			if num(data(t, r)["total"]) != 500 {
				t.Fatal("wrong total")
			}
		} else if len(sliceOf(data(t, r)["events"])) == 0 {
			t.Fatal("missing events")
		}
	}
	s.mu.Lock()
	snapshot, err := s.store.(*MySQLStore).Load()
	if err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	full, _ := json.Marshal(snapshot)
	budget := int64(len(full))
	fits := !s.state.exceeds(budget) && s.state.exceeds(budget-1)
	s.mu.Unlock()
	if !fits {
		t.Fatal("quota differs from full snapshot")
	}
	// Reopen to use the runtime metadata view after the offline verification.
	s.Close()
	s = open()
	s.mu.Lock()
	s.cfg.MaxStateBytes = 100
	s.mu.Unlock()
	code, _ := req(t, s, "POST", "/assets/"+asset+"/parse-runs", "p", "reject", "", Record{"format": "jsonl"})
	if code != 507 {
		t.Fatal("capacity status", code)
	}
	assertCold()
	checkUsage()
	s.mu.Lock()
	if len(s.state.Objects["parseRuns"]) != 1 {
		s.mu.Unlock()
		t.Fatal("failed write leaked")
	}
	s.cfg.MaxStateBytes = 128 << 20
	expiry := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	ok := s.persistJob(func() {
		s.state.Objects["assets"][asset]["expiresAt"] = expiry
		s.state.Objects["parseRuns"][rid]["expiresAt"] = expiry
		s.purgeExpired()
	})
	s.mu.Unlock()
	if !ok {
		t.Fatal("expiry failed", s.unhealthy)
	}
	if _, err := s.cleanupEvents(); err != nil {
		t.Fatal(err)
	}
	checkUsage()
	s.Close()
	s = open()
	checkUsage()
	var count int
	for _, query := range []string{"SELECT COUNT(*) FROM wb_raw WHERE namespace=?", "SELECT COUNT(*) FROM wb_event WHERE namespace=? AND (LENGTH(search_text)>0 OR LOCATE('cold sample',payload)>0)"} {
		if err = pool.QueryRow(query, namespace).Scan(&count); err != nil || count != 0 {
			t.Fatal(query, count, err)
		}
	}
	if code, _ = req(t, s, "GET", "/parse-runs/"+rid+"/events", "p", "", "", nil); code != 410 {
		t.Fatal("expired source", code)
	}
}

func TestStatisticsMySQL(t *testing.T) {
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
	store, err := NewMySQLStore(db, id())
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Config{Dir: t.TempDir(), Store: store, Projects: []Project{{ID: "p"}}, Tokens: []Token{{Token: "secret", Actor: "alice", Projects: map[string]string{"p": "reviewer"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	diagnostic, _ := json.Marshal(diagnosticFixture())
	raw, _ := json.Marshal([]Record{
		{"time": "2026-10-19T10:42:59.999999999+08:00", "content": "slow", "level": "ERROR"},
		{"time": "2026-10-19T02:43:00.000001Z", "content": "slow", "level": "fatal"},
		{"time": "2026-10-19T02:43:00.000001Z", "content": string(diagnostic)},
		{"content": "unknown"},
	})
	parse := func(name, content string) Record {
		a := upload(t, s, "p", name+".json", content)
		_, out := req(t, s, "POST", "/assets/"+a+"/parse-runs", "p", name, "", Record{"format": "json"})
		return awaitRun(t, s, str(data(t, out)["id"]))
	}
	if r := parse("broken", string(raw)+"x"); r["status"] != "failed" {
		t.Fatal(r)
	}
	var n int
	if err := pool.QueryRow("SELECT COUNT(*) FROM wb_event WHERE namespace=?", store.namespace).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	r := parse("valid", string(raw))
	if r["status"] != "succeeded" {
		t.Fatal(r)
	}
	rid := str(r["id"])
	mem := openTest(t, t.TempDir())
	defer mem.Close()
	mem.mu.Lock()
	mem.state.bucket("parseRuns")[rid] = r
	events, _, _ := parseRecords(t.Context(), raw, "json", rid, "p", 10)
	for _, ev := range events {
		mem.state.bucket("events")[str(ev["id"])] = ev
	}
	mem.mu.Unlock()
	for _, path := range []string{"histogram", "histogram?bins=24", "histogram?bins=24&query=SLOW", "histogram?bins=24&unknownTime=only", "histogram?bins=24&level=warn", "page-attempts", "page-attempts?query=slow"} {
		read := func(server *Server) string {
			code, out := req(t, server, "GET", "/parse-runs/"+rid+"/"+path, "p", "", "", nil)
			if code != 200 {
				t.Fatal(path, code, out)
			}
			b, _ := json.Marshal(data(t, out))
			return string(b)
		}
		if a, b := read(s), read(mem); a != b {
			t.Errorf("%s\n%s\n%s", path, a, b)
		}
	}

	t.Run("read during blocked multi-chunk publication", func(t *testing.T) {
		// Lock the namespace range so the worker cannot finish its INSERT.
		large := strings.Repeat("界", 150000)
		asset := upload(t, s, "p", "large.txt", large)
		blocker, err := pool.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback()
		rows, err := blocker.Query("SELECT key_hash FROM wb_event FORCE INDEX(PRIMARY) WHERE namespace=? FOR UPDATE", store.namespace)
		if err != nil {
			t.Fatal(err)
		}
		if err = rows.Close(); err != nil {
			t.Fatal(err)
		}
		// Capacity rejection must finish even while INSERT is blocked.
		s.mu.Lock()
		s.cfg.Projects[0].MaxEventBytes = s.state.cold.eventBytes
		s.mu.Unlock()
		rejected := waitParseStatus(t, s, enqueueTest(t, s, asset, "project-quota"), "failed")
		if record(rejected["error"])["code"] != "STORE_CAPACITY" {
			t.Fatal(rejected)
		}
		s.mu.Lock()
		s.cfg.Projects[0].MaxEventBytes = 0
		s.mu.Unlock()
		_, out := req(t, s, "POST", "/assets/"+asset+"/parse-runs", "p", "large", "", Record{"format": "auto"})
		next := str(data(t, out)["id"])
		deadline := time.Now().Add(3 * time.Second)
		for {
			if s.mu.TryLock() {
				active := s.publishing != nil
				s.mu.Unlock()
				if active {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("worker never released state mutex during insert")
			}
			time.Sleep(time.Millisecond)
		}
		done := make(chan int, 1)
		go func() {
			code, _ := req(t, s, "GET", "/parse-runs/"+rid+"/events?limit=2", "p", "", "", nil)
			done <- code
		}()
		select {
		case code := <-done:
			if code != 200 {
				t.Fatal(code)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("published page blocked on insert")
		}
		if err := blocker.Rollback(); err != nil {
			t.Fatal(err)
		}
		if result := awaitRun(t, s, next); result["status"] != "succeeded" || num(result["eventCount"]) != 1 {
			t.Fatal(result)
		}
		_, page := req(t, s, "GET", "/parse-runs/"+next+"/events", "p", "", "", nil)
		if record(sliceOf(data(t, page)["events"])[0])["content"] != large {
			t.Fatal("chunk boundary lost content")
		}
		// Force quota rejection after the worker has staged a full batch.
		s.mu.Lock()
		// Raw files no longer count toward the serialized metadata budget.
		s.cfg.MaxStateBytes = 1500 << 10
		s.mu.Unlock()
		_, again := req(t, s, "POST", "/assets/"+asset+"/parse-runs", "p", "quota", "", Record{"format": "text"})
		failed := str(data(t, again)["id"])
		result := awaitRun(t, s, failed)
		if result["status"] != "failed" || record(result["error"])["code"] != "STORE_CAPACITY" {
			t.Fatal(result)
		}
		var leaked int
		if err := pool.QueryRow("SELECT COUNT(*) FROM wb_event WHERE namespace=? AND run_id=?", store.namespace, failed).Scan(&leaked); err != nil || leaked != 0 {
			t.Fatal(leaked, err)
		}
		if code, _ := req(t, s, "GET", "/parse-runs/"+next+"/events?limit=1", "p", "", "", nil); code != 200 {
			t.Fatal(code)
		}

	})
}
