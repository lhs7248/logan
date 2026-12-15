package workbench

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

type slowSink struct {
	*httptest.ResponseRecorder
	first, release chan struct{}
	max            int
}

func (w *slowSink) Write(p []byte) (int, error) {
	if w.max == 0 {
		close(w.first)
		<-w.release
	}
	w.max = max(w.max, len(p))
	return w.ResponseRecorder.Write(p)
}
func TestSlowDownloadDoesNotBlockReads(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	content := strings.Repeat("日志", 40000)
	id := upload(t, s, "p", "large.txt", content)
	r := httptest.NewRequest("GET", Base+"/assets/"+id+"/raw", nil)
	r.Header.Set("Authorization", "Bearer secret")
	r.Header.Set("X-Project-ID", "p")
	w := &slowSink{httptest.NewRecorder(), make(chan struct{}), make(chan struct{}), 0}
	done := make(chan struct{})
	go func() { defer close(done); s.ServeHTTP(w, r) }()
	select {
	case <-w.first:
	case <-time.After(time.Second):
		close(w.release)
		t.Fatal("no response")
	}
	unlocked := s.mu.TryLock()
	if unlocked {
		s.mu.Unlock()
	}
	close(w.release)
	<-done
	if !unlocked || w.max > 64<<10 || w.Body.String() != content || w.Code != 200 {
		t.Fatal(unlocked, w.max, w.Code)
	}
}
func TestUploadStreamLimits(t *testing.T) {
	if _, err := readUpload(strings.NewReader("1234"), 3); err == nil {
		t.Fatal("oversize accepted")
	}
	for _, v := range []string{"中文", "abc", "1234"} {
		f, err := readUpload(strings.NewReader(v), int64(len(v)))
		if err != nil || f.hash != digest([]byte(v)) {
			t.Fatal(err)
		}
		got, err := io.ReadAll(f.reader())
		f.file.Close()
		if err != nil || string(got) != v {
			t.Fatal(err)
		}
	}
}

// Opt in on an isolated, disposable MySQL database only.
func TestHTTPTransferLoad(t *testing.T) {
	dsn := os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN")
	if dsn == "" || os.Getenv("LOGAN_HTTP_LOAD") != "1" {
		t.Skip("requires opt-in load run")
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
	var tokens []Token
	for _, actor := range []string{"secret", "reader", "user0", "user1", "user2", "user3"} {
		tokens = append(tokens, Token{Token: actor, Actor: actor, Projects: map[string]string{"p": "reviewer"}, Permissions: []string{"raw"}})
	}
	s, err := Open(Config{Dir: t.TempDir(), Store: store, Projects: []Project{{ID: "p"}}, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	asset := upload(t, s, "p", "tiny.txt", "test")
	_, out := req(t, s, "POST", "/assets/"+asset+"/parse-runs", "p", "parse", "", Record{"format": "text"})
	rid := str(data(t, out)["id"])
	if awaitRun(t, s, rid)["status"] != "succeeded" {
		t.Fatal("seed failed")
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	client := ts.Client()
	client.Timeout = 45 * time.Second
	request := func(method, path string, body io.Reader) *http.Request {
		r, _ := http.NewRequest(method, ts.URL+Base+path, body)
		r.Header.Set("Authorization", "Bearer secret")
		r.Header.Set("X-Project-ID", "p")
		return r
	}
	const size = 8 << 20
	block := bytes.Repeat([]byte("synthetic log 1\n"), 4096)
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	_, err = mw.CreateFormFile("files", "load.txt")
	if err != nil {
		t.Fatal(err)
	}
	prefix := head.Len()
	mw.Close()
	h := sha256.New()
	parts := []io.Reader{bytes.NewReader(head.Bytes()[:prefix])}
	for n := 0; n < size; n += len(block) {
		parts = append(parts, bytes.NewReader(block))
		h.Write(block)
	}
	parts = append(parts, bytes.NewReader(head.Bytes()[prefix:]))
	expected := hex.EncodeToString(h.Sum(nil))
	r := request("POST", "/imports", io.MultiReader(parts...))
	r.Header.Set("Idempotency-Key", keyFor("load"))
	r.Header.Set("Content-Type", mw.FormDataContentType())
	measure := func() func() float64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		base := stats.HeapAlloc
		stop := make(chan struct{})
		peak := make(chan uint64, 1)
		go func() {
			high := base
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-stop:
					peak <- high
					return
				case <-tick.C:
					runtime.ReadMemStats(&stats)
					high = max(high, stats.HeapAlloc)
				}
			}
		}()
		return func() float64 { close(stop); return float64(<-peak-base) / (1 << 20) }
	}
	finish := measure()
	start := time.Now()
	response, err := client.Do(r)
	if err != nil {
		finish()
		t.Fatal(err)
	}
	var uploaded map[string]any
	err = json.NewDecoder(response.Body).Decode(&uploaded)
	response.Body.Close()
	elapsed := time.Since(start)
	memory := finish()
	if err != nil || response.StatusCode != 201 {
		t.Fatal(err, response.StatusCode, uploaded)
	}
	aid := str(record(sliceOf(data(t, uploaded)["assets"])[0])["id"])
	t.Logf("upload 8MiB %v %.2f MiB/s sampled heap delta %.2f MiB", elapsed, 8/elapsed.Seconds(), memory)
	const repetitions = 256
	for _, workers := range []int{1, 4} {
		finish = measure()
		start = time.Now()
		var wg sync.WaitGroup
		results := make(chan error, workers)
		for user := range workers {
			wg.Go(func() {
				for range repetitions {
					download := request("GET", "/assets/"+aid+"/raw", nil)
					download.Header.Set("Authorization", fmt.Sprintf("Bearer user%d", user))
					res, err := client.Do(download)
					if err != nil {
						results <- err
						return
					}

					hash := sha256.New()
					n, err := io.Copy(hash, res.Body)
					res.Body.Close()
					if err != nil || res.StatusCode != 200 || n != size || hex.EncodeToString(hash.Sum(nil)) != expected {
						results <- fmt.Errorf("download %d %d %v", res.StatusCode, n, err)
						return
					}
				}
			})
		}
		finished := make(chan time.Duration, 1)
		go func() { wg.Wait(); finished <- time.Since(start); close(results) }()
		var times []time.Duration
	loop:
		for {
			begin := time.Now()
			query := request("GET", "/parse-runs/"+rid+"/events?limit=1", nil)
			query.Header.Set("Authorization", "Bearer reader")
			res, err := client.Do(query)
			if err != nil {
				t.Error(err)
				break
			}
			_, err = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 200 {
				t.Error(err, res.StatusCode)
				break
			}
			times = append(times, time.Since(begin))
			select {
			case elapsed = <-finished:
				break loop
			case <-time.After(10 * time.Millisecond):
			}
		}
		for err := range results {
			t.Error(err)
		}
		memory = finish()
		if len(times) == 0 {
			t.Fatal("no samples")
		}
		sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
		t.Logf("%d workers x %d downloads %v %.2f MiB/s sampled heap delta %.2f MiB queries=%d p95=%v max=%v", workers, repetitions, elapsed, float64(8*workers*repetitions)/elapsed.Seconds(), memory, len(times), times[(95*len(times)-1)/100], times[len(times)-1])
	}
}

func TestTransferCorruption(t *testing.T) {
	for _, size := range []int{100, 128 << 10} {
		q := request{r: httptest.NewRequest("GET", "/", nil), stream: strings.NewReader(strings.Repeat("a", size)), length: size, checksum: "bad"}
		w := httptest.NewRecorder()
		q.sendDownload(w, 200)
		if size < 64<<10 && w.Code != 503 || size > 64<<10 && w.Body.Len() != 64<<10 {
			t.Fatal(w.Code, w.Body.Len())
		}
	}
}

func TestTemporaryUploadFailure(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir()+"/missing")
	_, err := readUpload(strings.NewReader("small"), 100)
	if err == nil || uploadFailure(err).status != 503 {
		t.Fatal(err)
	}
}

func TestSlowJSONReadReleasesLock(t *testing.T) {
	s := openTest(t, t.TempDir())
	defer s.Close()
	r := httptest.NewRequest("GET", Base+"/workspace", nil)
	r.Header.Set("Authorization", "Bearer secret")
	r.Header.Set("X-Project-ID", "p")
	w := &slowSink{httptest.NewRecorder(), make(chan struct{}), make(chan struct{}), 0}
	done := make(chan struct{})
	go func() { defer close(done); s.ServeHTTP(w, r) }()
	defer func() {
		close(w.release)
		<-done
		if w.Code != 200 {
			t.Error(w.Code)
		}
	}()
	select {
	case <-w.first:
	case <-time.After(3 * time.Second):
		t.Fatal("no response")
	}
	ready := make(chan struct{})
	go func() { s.mu.Lock(); s.mu.Unlock(); close(ready) }()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("response held state lock")
	}
}
func TestMaskFastPaths(t *testing.T) {
	for _, s := range []string{"plain", "Bearer\txyz", "Bearer\fabc", "Password:abcd", "token=abcdef", "a@example.org", "13812345678", "Bearer xyz token=xyz 13812345678 a@example.org"} {
		want := bearerSecret.ReplaceAllString(s, "Bearer [REDACTED]")
		want = namedSecret.ReplaceAllString(want, "${1}[REDACTED]")
		want = emailSecret.ReplaceAllString(want, "[REDACTED_EMAIL]")
		want = phoneSecret.ReplaceAllString(want, "[REDACTED_PHONE]")
		if maskText(s) != want {
			t.Errorf("masking mismatch %q", s)
		}
	}
}
