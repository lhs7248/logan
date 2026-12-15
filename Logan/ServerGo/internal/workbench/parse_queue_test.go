package workbench

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func waitParseStatus(t *testing.T, s *Server, rid, status string) Record {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var r Record
	for time.Now().Before(deadline) {
		s.mu.Lock()
		r = clone(s.state.Objects["parseRuns"][rid])
		s.mu.Unlock()
		if r["status"] == status {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("wanted %s, got %v", status, r)
	return nil
}

type queueBlobs struct {
	BlobStore
	get func(context.Context, string) (io.ReadCloser, error)
}

func (b queueBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return b.get(ctx, key)
}
func queueConfig(t *testing.T, dir string) Config {
	t.Helper()
	blobs, err := newLocalBlobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	return Config{Dir: dir, Blobs: blobs, BlobID: "local", Projects: []Project{{ID: "p"}}, Tokens: []Token{{Token: "secret", Actor: "alice", Projects: map[string]string{"p": "reviewer"}}}}
}
func enqueueTest(t *testing.T, s *Server, aid, key string) string {
	t.Helper()
	code, out := req(t, s, "POST", "/assets/"+aid+"/parse-runs", "p", key, "", Record{"format": "text"})
	if code != 201 {
		t.Fatal(code, out)
	}
	return str(data(t, out)["id"])
}

func TestParseQueueCapacityAndCancellation(t *testing.T) {
	cfg := queueConfig(t, t.TempDir())
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	store := cfg.Blobs
	cfg.Blobs = queueBlobs{store, func(ctx context.Context, key string) (io.ReadCloser, error) {
		entered <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return store.Get(ctx, key)
		}
	}}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	aid := upload(t, s, "p", "a.txt", "one\ntwo")
	first := enqueueTest(t, s, aid, "a")
	second := enqueueTest(t, s, aid, "b")
	for range 2 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("workers did not start")
		}
	}
	third := enqueueTest(t, s, aid, "c")
	fourth := enqueueTest(t, s, aid, "d")
	if code, _ := req(t, s, "POST", "/assets/"+aid+"/parse-runs", "p", "overflow", "", Record{}); code != 429 {
		t.Fatal(code)
	}
	for _, rid := range []string{third, first} {
		if code, _ := req(t, s, "POST", "/parse-runs/"+rid+"/cancel", "p", "cancel-"+rid, "", Record{}); code != 200 {
			t.Fatal(code)
		}
	}
	close(release)
	for _, rid := range []string{second, fourth} {
		waitParseStatus(t, s, rid, "succeeded")
	}
	for _, rid := range []string{first, third} {
		r := waitParseStatus(t, s, rid, "canceled")
		if num(r["eventCount"]) != 0 || r["leaseId"] != nil {
			t.Fatal(r)
		}
	}
	if len(entered) != 1 {
		t.Fatal("canceled task executed or extra worker")
	}
}

func TestParseRetry(t *testing.T) {
	cfg := queueConfig(t, t.TempDir())
	store := cfg.Blobs
	var calls atomic.Int32
	cfg.Blobs = queueBlobs{store, func(ctx context.Context, key string) (io.ReadCloser, error) {
		if calls.Add(1) == 2 {
			return store.Get(ctx, key)
		}
		return nil, errors.New("temporary failure")
	}}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	aid := upload(t, s, "p", "a.txt", "test")
	r := waitParseStatus(t, s, enqueueTest(t, s, aid, "transient"), "succeeded")
	if num(r["attempt"]) != 2 || r["leaseId"] != nil || num(r["eventCount"]) != 1 {
		t.Fatal(r)
	}
	r = waitParseStatus(t, s, enqueueTest(t, s, aid, "exhausted"), "failed")
	if num(r["attempt"]) != 3 || calls.Load() != 5 || r["retryAt"] != nil {
		t.Fatal(r)
	}
}

// Exit the child after a durable claim but before reading the first byte.
// Reopen twice to check that the committed event set is not published twice.
func TestParseProcessRecovery(t *testing.T) {
	dir := os.Getenv("LOGAN_QUEUE_CHILD_DIR")
	child := dir != ""
	if !child {
		dir = t.TempDir()
	}
	namespace := "queue-" + digest([]byte(dir))[:20]
	open := func() *Server {
		cfg := queueConfig(t, dir)
		if dsn := os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN"); dsn != "" {
			db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			pool, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { pool.Close() })
			cfg.Store, err = NewMySQLStore(db, namespace)
			if err != nil {
				t.Fatal(err)
			}
		}
		if child {
			cfg.Blobs = queueBlobs{cfg.Blobs, func(context.Context, string) (io.ReadCloser, error) { os.Exit(23); return nil, nil }}
		}
		s, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if child {
		s := open()
		enqueueTest(t, s, upload(t, s, "p", "input.txt", "one\ntwo"), "job")
		time.Sleep(5 * time.Second)
		t.Fatal("no claim")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestParseProcessRecovery$")
	cmd.Env = append(os.Environ(), "LOGAN_QUEUE_CHILD_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 23 {
		t.Fatalf("child: %v %s", err, out)
	}
	for range 2 {
		s := open()
		s.mu.Lock()
		var rid string
		for id := range s.state.Objects["parseRuns"] {
			rid = id
		}
		s.mu.Unlock()
		r := waitParseStatus(t, s, rid, "succeeded")
		if num(r["attempt"]) != 2 || num(r["eventCount"]) != 2 || r["leaseId"] != nil {
			t.Fatal(r)
		}
		code, out := req(t, s, "GET", "/parse-runs/"+rid+"/events", "p", "", "", nil)
		if code != 200 || len(sliceOf(data(t, out)["events"])) != 2 {
			t.Fatal(code, out)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestParseTimeoutRecovery(t *testing.T) {
	dir := t.TempDir()
	cfg := queueConfig(t, dir)
	entered := make(chan struct{}, 3)
	cfg.ParseTimeout = 100 * time.Millisecond
	cfg.Blobs = queueBlobs{cfg.Blobs, func(ctx context.Context, key string) (io.ReadCloser, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rid := enqueueTest(t, s, upload(t, s, "p", "timeout.txt", "first\nsecond"), "timeout")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no claim")
	}
	r := waitParseStatus(t, s, rid, "queued")
	due, err := time.Parse(time.RFC3339Nano, str(r["retryAt"]))
	if err != nil || r["lastFailure"] != "PARSE_TIMEOUT" || r["leaseId"] != nil {
		t.Fatal(r)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	restored := openTest(t, dir)
	defer restored.Close()
	r = waitParseStatus(t, restored, rid, "succeeded")
	started, err := time.Parse(time.RFC3339Nano, str(r["startedAt"]))
	if err != nil || started.Before(due) || num(r["attempt"]) != 2 || num(r["eventCount"]) != 2 {
		t.Fatal(r)
	}
}

func TestProjectQueueAdmission(t *testing.T) {
	cfg := queueConfig(t, t.TempDir())
	cfg.Projects[0].MaxQueuedParses = -1
	if s, err := Open(cfg); err == nil {
		s.Close()
		t.Fatal("negative cap accepted")
	}
	cfg.Projects[0].MaxQueuedParses = 1
	cfg.Projects = append(cfg.Projects, Project{ID: "q"})
	cfg.Tokens[0].Projects["q"] = "reviewer"
	busy := make(chan struct{}, 2)
	unblock := make(chan struct{})
	store := cfg.Blobs
	cfg.Blobs = queueBlobs{store, func(ctx context.Context, key string) (io.ReadCloser, error) {
		select {
		case busy <- struct{}{}:
		default:
		}
		select {
		case <-unblock:
			return store.Get(ctx, key)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer close(unblock)
	a := upload(t, s, "p", "a.txt", "text")
	b := upload(t, s, "q", "b.txt", "other")
	for _, key := range []string{"one", "two"} {
		enqueueTest(t, s, a, key)
		select {
		case <-busy:
		case <-time.After(3 * time.Second):
			t.Fatal("worker did not start")
		}
	}
	enqueueTest(t, s, a, "three")
	if code, _ := req(t, s, "POST", "/assets/"+a+"/parse-runs", "p", "four", "", Record{}); code != 429 {
		t.Fatal(code)
	}
	if code, _ := req(t, s, "POST", "/assets/"+b+"/parse-runs", "q", "five", "", Record{}); code != 201 {
		t.Fatal(code)
	}
}
