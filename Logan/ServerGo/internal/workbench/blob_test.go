package workbench

import (
	"context"
	"errors"
	"io"
	"logan/servergo/internal/config"
	"logan/servergo/internal/storage"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRawObjectOSS(t *testing.T) {
	var mu sync.Mutex
	var body []byte
	puts, deletes := 0, 0
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.URL.Path, "/test-bucket/workbench/raw/raw-") {
			t.Errorf("bad path %q", r.URL.Path)
		}
		switch r.Method {
		case "PUT":
			puts++
			body, _ = io.ReadAll(r.Body)
			w.Header().Set("ETag", `"test"`)
		case "GET":
			w.Write(body)
		case "DELETE":
			deletes++
			body = nil
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	defer endpoint.Close()
	store, err := storage.NewOSS(config.OSS{Endpoint: endpoint.URL, Region: "cn-hangzhou", Bucket: "test-bucket", Prefix: "workbench/raw/", AccessKeyID: "test-only", AccessKeySecret: "test-only", Timeout: time.Second, PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Config{Dir: t.TempDir(), Blobs: store, BlobID: "test", Projects: []Project{{ID: "p"}}, Tokens: []Token{{Token: "secret", Actor: "a", Projects: map[string]string{"p": "reviewer"}, Permissions: []string{"raw"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	aid := upload(t, s, "p", "sample.txt", "one\ntwo")
	if upload(t, s, "p", "sample.txt", "one\ntwo") != aid {
		t.Fatal("duplicate asset")
	}
	_, result := req(t, s, "POST", "/assets/"+aid+"/parse-runs", "p", "object-parse", "", Record{"format": "text"})
	if run := awaitRun(t, s, str(data(t, result)["id"])); num(run["eventCount"]) != 2 {
		t.Fatal(run)
	}
	s.mu.Lock()
	if len(s.state.Objects["raw"]) != 0 || len(s.state.Objects[blobPending]) != 0 {
		t.Error("unexpected inline body or pending intent")
	}
	s.state.Objects["assets"][aid]["expiresAt"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	err = s.store.Save(s.state)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	s.reapBlobs()
	s.reapBlobs()
	mu.Lock()
	defer mu.Unlock()
	if puts != 1 || deletes != 1 || body != nil {
		t.Fatal(puts, deletes)
	}
}

type faultBlob struct{ BlobStore }

func (f faultBlob) Put(ctx context.Context, key string, b io.ReadSeeker, n int64) error {
	if err := f.BlobStore.Put(ctx, key, b, n); err != nil {
		return err
	}
	return errors.New("lost upload acknowledgment")
}
func (f faultBlob) Delete(context.Context, string) error { return errors.New("temporary failure") }

func TestBlobRestartCleanup(t *testing.T) {
	dir := t.TempDir()
	local, err := newLocalBlobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Config{Dir: dir, Blobs: faultBlob{local}, BlobID: "local"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := readUpload(strings.NewReader("hello"), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer f.file.Close()
	files := []uploadFile{f}
	if _, problem := s.stageBlobs(t.Context(), "p", files, func() bool { return false }); problem == nil {
		t.Fatal("write accepted")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "raw-objects", files[0].key)
	if _, err = os.Stat(name); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir)
	defer s.Close()
	if _, err = os.Stat(name); !os.IsNotExist(err) {
		t.Fatal("orphan not removed", err)
	}
	if len(s.state.Objects[blobPending]) != 0 {
		t.Fatal("stale intent")
	}
}
