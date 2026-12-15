package workbench

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"logan/servergo/internal/config"
	"logan/servergo/internal/storage"
)

func TestVerifyRecoveryOSS(t *testing.T) {
	dsn := os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL")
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
	var mu sync.Mutex
	var body []byte
	var key string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case "PUT":
			key = r.URL.Path
			body, _ = io.ReadAll(r.Body)
			w.Header().Set("ETag", `"test"`)
		case "GET":
			if r.URL.Path != key || body == nil {
				http.NotFound(w, r)
				return
			}
			w.Write(body)
		default:
			t.Error("unexpected request", r.Method)
			w.WriteHeader(405)
		}
	}))
	defer endpoint.Close()
	blobs, err := storage.NewOSS(config.OSS{Endpoint: endpoint.URL, Region: "cn-hangzhou", Bucket: "test-bucket", Prefix: "workbench/raw/", AccessKeyID: "test-only", AccessKeySecret: "test-only", Timeout: time.Second, PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	defer blobs.Close()
	ns := id()
	store, err := NewMySQLStore(db, ns)
	if err != nil {
		t.Fatal(err)
	}
	cfg := queueConfig(t, t.TempDir())
	cfg.Store = store
	cfg.Blobs = blobs
	cfg.BlobID = "oss-test"
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	asset := upload(t, s, "p", "asset.txt", "one\ntwo")
	waitParseStatus(t, s, enqueueTest(t, s, asset, "verify"), "succeeded")
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewMySQLStore(db, ns)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before, err := store.VerifyRecovery(t.Context(), cfg)
	if err != nil || before.Events != 2 || before.Verified != 1 || before.Bytes != 7 || len(before.DatabaseSHA256) != 64 {
		t.Fatal(before, err)
	}
	for _, broken := range [][]byte{[]byte("bad\ntwo"), []byte("one"), []byte("one\ntwo!"), nil} {
		mu.Lock()
		body = broken
		mu.Unlock()
		if r, err := store.VerifyRecovery(t.Context(), cfg); err == nil || r.Invalid != 1 {
			t.Fatal(r, err)
		}
	}
	mu.Lock()
	body = []byte("one\ntwo")
	mu.Unlock()
	if after, err := store.VerifyRecovery(t.Context(), cfg); err != nil || after != before {
		t.Fatal(after, err)
	}
}

// TestRecoveryDrillFixture is invoked twice by script/rehearse-workbench-recovery.py.
func TestRecoveryDrillFixture(t *testing.T) {
	phase := os.Getenv("LOGAN_DRILL_PHASE")
	if phase == "" {
		t.Skip("only run through isolated rehearsal")
	}
	if phase != "seed" && phase != "restore" {
		t.Fatal("invalid phase")
	}
	dir := os.Getenv("WORKBENCH_DATA_DIR")
	if dir == "" || os.Getenv("WORKBENCH_NAMESPACE") != "rehearsal" {
		t.Fatal("missing rehearsal configuration")
	}
	db, err := gorm.Open(mysql.Open(os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store, err := NewMySQLStore(db, "rehearsal")
	if err != nil {
		t.Fatal(err)
	}
	cfg := queueConfig(t, dir)
	cfg.Store = store
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if phase == "seed" {
		aid := upload(t, s, "p", "restore.txt", "first\nsecond\nthird")
		waitParseStatus(t, s, enqueueTest(t, s, aid, "drill"), "succeeded")
	}
	s.mu.Lock()
	var rid string
	for k := range s.state.Objects["parseRuns"] {
		rid = k
	}
	runs := len(s.state.Objects["parseRuns"])
	s.mu.Unlock()
	if runs != 1 {
		t.Fatal(runs)
	}
	code, out := req(t, s, "GET", "/parse-runs/"+rid+"/events", "p", "", "", nil)
	events := sliceOf(data(t, out)["events"])
	if code != 200 || len(events) != 3 {
		t.Fatal(code, len(events))
	}
	for i, want := range []string{"first", "second", "third"} {
		if record(events[i])["content"] != want {
			t.Fatal("recovered content mismatch")
		}
	}
}
