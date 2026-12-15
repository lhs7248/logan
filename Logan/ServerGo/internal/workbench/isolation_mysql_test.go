package workbench

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func TestWorkbenchProjectIsolationMySQL(t *testing.T) {
	dsn := os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN")
	if dsn == "" {
		t.Skip("disposable MySQL required")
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
	lease := func() *MySQLStore {
		m, err := NewMySQLStore(db, ns)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	cfg := queueConfig(t, t.TempDir())
	cfg.Projects = append(cfg.Projects, Project{ID: "q"})
	cfg.Tokens[0].Projects["q"] = "reviewer"
	cfg.Tokens[0].Permissions = []string{"raw", "export"}
	cfg.Tokens = append(cfg.Tokens, Token{Token: "limited", Actor: "bob", Projects: map[string]string{"q": "viewer"}})
	open := func() *Server {
		cfg.Store = lease()
		s, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	defer func() { s.Close() }()
	ids := map[string]string{}
	runs := map[string]string{}
	for _, project := range []string{"p", "q"} {
		body := strings.Repeat("only-"+project+" Authorization: Bearer PRIVATEVALUE user@example.com\n", 1000)
		aid := upload(t, s, project, "same.txt", body)
		ids[project] = aid
		code, out := req(t, s, "POST", "/assets/"+aid+"/parse-runs", project, "parse", "", Record{"format": "text"})
		if code != 201 {
			t.Fatal(code, out)
		}
		runs[project] = str(data(t, out)["id"])
		waitParseStatus(t, s, runs[project], "succeeded")
	}
	for _, path := range []string{"/parse-runs/" + runs["p"] + "/events", "/assets/" + ids["p"] + "/raw", "/events/" + runs["p"] + "-1/context"} {
		code, _ := req(t, s, "GET", path, "q", "", "", nil)
		if code != 404 {
			t.Fatal(path, code)
		}
	}
	for _, tc := range []struct {
		project, path string
		status        int
	}{{"p", "/workspace", 403}, {"q", "/assets/" + ids["q"] + "/raw", 403}, {"q", "/parse-runs/" + runs["q"] + "/events", 200}} {
		r := httptest.NewRequest("GET", Base+tc.path, nil)
		r.Header.Set("Authorization", "Bearer limited")
		r.Header.Set("X-Project-ID", tc.project)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(tc, w.Code)
		}
		for _, value := range []string{"only-p", "PRIVATEVALUE", "user@example.com"} {
			if strings.Contains(w.Body.String(), value) {
				t.Fatal("unexpected unmasked or cross-project content")
			}
		}
	}
	download := httptest.NewRequest("GET", Base+"/assets/"+ids["p"]+"/raw", nil)
	download.Header.Set("Authorization", "Bearer secret")
	download.Header.Set("X-Project-ID", "p")
	sink := &slowSink{httptest.NewRecorder(), make(chan struct{}), make(chan struct{}), 0}
	done := make(chan struct{})
	go func() { defer close(done); s.ServeHTTP(sink, download) }()
	select {
	case <-sink.first:
	case <-time.After(3 * time.Second):
		close(sink.release)
		t.Fatal("download not streaming")
	}
	type result struct {
		read, write int
		issue       string
	}
	saved := make(chan result, 1)
	create := func() (int, string) {
		code, out := req(t, s, "POST", "/issues", "q", "create", "", Record{"title": "cross-project save"})
		return code, str(record(out["data"])["id"])
	}
	go func() {
		code, _ := req(t, s, "GET", "/parse-runs/"+runs["q"]+"/events?limit=20", "q", "", "", nil)
		write, issue := create()
		saved <- result{code, write, issue}
	}()
	var res result
	select {
	case res = <-saved:
	case <-time.After(3 * time.Second):
		close(sink.release)
		<-done
		<-saved
		t.Fatal("cross-project operation blocked")
	}
	close(sink.release)
	<-done
	if res.read != 200 || res.write != 201 || res.issue == "" || sink.Code != 200 {
		t.Fatal(res, sink.Code)
	}
	// Compare all IDs, immutable bodies, object references and receipts before reopening.
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	m := lease()
	defer m.Close()
	before, err := m.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Convert(true); err != nil {
		t.Fatal(err)
	}
	var b []byte
	if err = pool.QueryRow("SELECT payload FROM workbench_state WHERE namespace=?", ns).Scan(&b); err != nil {
		t.Fatal(err)
	}
	var snapshot State
	if err = json.Unmarshal(b, &snapshot); err != nil || !reflect.DeepEqual(before, &snapshot) {
		t.Fatal("snapshot mismatch", err)
	}
	if err = m.Convert(false); err != nil {
		t.Fatal(err)
	}
	after, err := m.Load()
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("migration mismatch", err)
	}
	m.Close()
	s = open()
	if code, issue := create(); code != 201 || issue != res.issue {
		t.Fatal("receipt not replayed", code)
	}
	for project, rid := range runs {
		code, out := req(t, s, "GET", "/parse-runs/"+rid+"/events?limit=1000", project, "", "", nil)
		events := sliceOf(data(t, out)["events"])
		if code != 200 || len(events) != 1000 {
			t.Fatal(project, code, len(events))
		}
		for i, v := range events {
			ev := record(v)
			if num(ev["line"]) != i+1 || !strings.Contains(str(ev["content"]), "only-"+project) {
				t.Fatal(project, i)
			}
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	original := cfg.Blobs
	entered, release := make(chan struct{}, 1), make(chan struct{})
	cfg.Blobs = queueBlobs{original, func(ctx context.Context, key string) (io.ReadCloser, error) {
		entered <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return original.Get(ctx, key)
		}
	}}
	s = open()
	interrupted := enqueueTest(t, s, ids["p"], "interrupted")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not claim run")
	}
	// Release only the lease owned by this disposable namespace. A stale
	// publisher must not create rows, even with a valid cached revision.
	stale := s.store.(*MySQLStore)
	stale.mu.Lock()
	_, err = stale.lease.ExecContext(context.Background(), "SELECT RELEASE_LOCK(?)", stale.lockName)
	stale.mu.Unlock()
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		stopped := s.unhealthy != nil
		s.mu.Unlock()
		if stopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stale worker did not stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _ := req(t, s, "POST", "/assets/"+ids["p"]+"/parse-runs", "p", "lost", "", Record{"format": "text"}); code < 500 {
		t.Fatal("write without lease", code)
	}
	var count int
	if err = pool.QueryRow("SELECT COUNT(*) FROM wb_event WHERE namespace=?", ns).Scan(&count); err != nil || count != 2000 {
		t.Fatal(count, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Blobs = original
	s = open()
	recovered := waitParseStatus(t, s, interrupted, "succeeded")
	if num(recovered["attempt"]) != 2 || num(recovered["eventCount"]) != 1000 {
		t.Fatal(recovered)
	}
	if err = pool.QueryRow("SELECT COUNT(*) FROM wb_event WHERE namespace=? AND run_id=?", ns, interrupted).Scan(&count); err != nil || count != 1000 {
		t.Fatal(count, err)
	}
}
