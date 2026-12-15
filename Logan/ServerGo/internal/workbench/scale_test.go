package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

// TestScale100K uses the real HTTP paths and an explicitly disposable MySQL
// namespace. It never changes application limits or creates database tables.
func TestScale100K(t *testing.T) {
	if os.Getenv("LOGAN_SCALE_100K") != "1" {
		t.Skip("opt in with a disposable MySQL database")
	}
	if os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN") == "" {
		t.Fatal("missing isolated DSN")
	}
	const rows = 100000
	open := exportDB(t)
	s := open()
	defer s.Close()
	ts := httptest.NewUnstartedServer(s)
	ts.Config.ReadTimeout = 45 * time.Second
	ts.Config.WriteTimeout = 45 * time.Second
	ts.Start()
	defer ts.Close()
	client := ts.Client()
	client.Timeout = 45 * time.Second
	send := func(path, key, ct string, body io.Reader) (*http.Response, error) {
		method := "GET"
		if key != "" {
			method = "POST"
		}
		r, err := http.NewRequestWithContext(t.Context(), method, ts.URL+Base+path, body)
		if err != nil {
			return nil, err
		}
		r.Header.Set("Authorization", "Bearer secret")
		r.Header.Set("X-Project-ID", "p")
		if key != "" {
			r.Header.Set("Idempotency-Key", keyFor(key))
			r.Header.Set("Content-Type", ct)
		}
		return client.Do(r)
	}
	call := func(path, key string, b Record) Record {
		t.Helper()
		var body io.Reader
		if b != nil {
			data, _ := json.Marshal(b)
			body = bytes.NewReader(data)
		}
		res, err := send(path, key, "application/json", body)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out Record
		if err = json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode/100 != 2 {
			t.Fatalf("%s HTTP %d %v %v", path, res.StatusCode, err, out["error"])
		}
		return record(out["data"])
	}
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	part, err := writer.CreateFormFile("files", "scale.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	startAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 1; i <= rows; i++ {
		level := "info"
		if i%10 == 0 {
			level = "error"
		}
		fmt.Fprintf(part, "{\"time\":%q,\"level\":%q,\"content\":\"row-%06d\"}\n", startAt.Add(time.Duration(i-1)*time.Second).Format(time.RFC3339), level, i)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("multipart bytes=%d", upload.Len())
	var aid string
	t.Run("upload", func(t *testing.T) {
		defer scaleMeasure(t, "upload")()
		response, err := send("/imports", "scale-upload", writer.FormDataContentType(), &upload)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var out Record
		if err = json.NewDecoder(response.Body).Decode(&out); err != nil || response.StatusCode != 201 {
			t.Fatal(err, response.StatusCode, out)
		}
		aid = str(record(sliceOf(record(out["data"])["assets"])[0])["id"])
	})
	if aid == "" {
		t.Fatal("upload failed")
	}
	parse := func(key string, expectCapacity bool) string {
		t.Helper()
		defer scaleMeasure(t, "parse "+key)()
		rid := str(call("/assets/"+aid+"/parse-runs", key, Record{"format": "jsonl", "mode": "strict"})["id"])
		until := time.Now().Add(150 * time.Second)
		for time.Now().Before(until) {
			r := call("/parse-runs/"+rid, "", nil)
			switch r["status"] {
			case "running", "queued":
				time.Sleep(100 * time.Millisecond)
			case "failed":
				if expectCapacity && record(r["error"])["code"] == "STORE_CAPACITY" && num(r["eventCount"]) == 0 {
					return rid
				}
				t.Fatal(r)
			case "succeeded":
				if expectCapacity {
					t.Fatal("expected fixture to exceed default state capacity")
				}
				if num(r["eventCount"]) != rows || num(r["attempt"]) != 1 {
					t.Fatal(r)
				}
				return rid
			default:
				t.Fatalf("%s failed: %v", key, r)
			}
		}
		t.Fatal("parse timeout")
		return ""
	}
	left := parse("first", false)
	base := "/parse-runs/" + left
	page := base + "/events"
	var deepCursor string
	func() {
		defer scaleMeasure(t, "pagination")()
		cursor := ""
		times := []time.Duration{}
		for offset := 0; offset < rows; offset += 1000 {
			if offset == rows-1000 {
				deepCursor = cursor
			}
			begin := time.Now()
			p := call(page+"?limit=1000&cursor="+url.QueryEscape(cursor), "", nil)
			times = append(times, time.Since(begin))
			batch := sliceOf(p["events"])
			if len(batch) != 1000 || num(p["total"]) != rows {
				t.Fatal(offset, len(batch), p["total"])
			}
			for i, ev := range batch {
				if num(record(ev)["line"]) != offset+i+1 {
					t.Fatal("page order", offset, i)
				}
			}
			cursor = str(p["nextCursor"])
			if (cursor == "") != (offset+1000 == rows) {
				t.Fatal("invalid cursor boundary", offset)
			}
		}
		t.Logf("page first=%v last=%v p95=%v", times[0], times[len(times)-1], scaleP95(times))
	}()
	if os.Getenv("LOGAN_SCALE_READERS") == "1" {
		path := page + "?limit=200&cursor=" + url.QueryEscape(deepCursor)
		var until time.Time
		if raw := os.Getenv("LOGAN_READER_SOAK"); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				t.Fatal("invalid LOGAN_READER_SOAK")
			}
			until = time.Now().Add(d)
		}
		for round := 1; ; round++ {
			for _, workers := range []int{1, 4, 8} {
				t.Run(fmt.Sprintf("deep-read-%d", workers), func(t *testing.T) {
					const requests = 96
					samples := make([]time.Duration, requests)
					start := make(chan struct{})
					var wg sync.WaitGroup
					for w := range workers {
						wg.Go(func() {
							<-start
							for j := w; j < requests; j += workers {
								begin := time.Now()
								res, err := send(path, "", "", nil)
								if err != nil {
									t.Error(err)
									return
								}
								var out Record
								err = json.NewDecoder(res.Body).Decode(&out)
								res.Body.Close()
								samples[j] = time.Since(begin)
								data := record(out["data"])
								events := sliceOf(data["events"])
								if err != nil || res.StatusCode != 200 || num(data["total"]) != rows || len(events) != 200 || str(data["nextCursor"]) == "" {
									t.Errorf("request %d: HTTP %d, decode %v, events %d", j, res.StatusCode, err, len(events))
									return
								}
								for i, event := range events {
									if num(record(event)["line"]) != rows-1000+i+1 {
										t.Errorf("request %d: wrong order at %d", j, i)
										return
									}
								}
							}
						})
					}
					begin := time.Now()
					close(start)
					wg.Wait()
					elapsed := time.Since(begin)
					if t.Failed() {
						return
					}
					slices.Sort(samples)
					t.Logf("workers=%d requests=%d req/s=%.2f p50=%v p95=%v max=%v", workers, requests, requests/elapsed.Seconds(), samples[requests/2-1], scaleP95(samples), samples[requests-1])
				})
			}
			if t.Failed() {
				t.FailNow()
			}
			if time.Now().After(until) {
				break
			}
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			t.Logf("round=%d heap=%d goroutines=%d", round, m.HeapAlloc, runtime.NumGoroutine())
		}
	}
	begin := time.Now()
	filtered := call(page+"?limit=100&level=ERROR&query=row-0", "", nil)
	if num(filtered["total"]) != 9999 || len(sliceOf(filtered["events"])) != 100 {
		t.Fatal(filtered["total"])
	}
	for i, e := range sliceOf(filtered["events"]) {
		if num(record(e)["line"]) != (i+1)*10 {
			t.Fatal("wrong match", i)
		}
	}
	t.Log("filter", time.Since(begin))
	begin = time.Now()
	hist := call(base+"/histogram?bins=24", "", nil)
	total, failures := 0, 0
	for _, v := range sliceOf(hist["buckets"]) {
		b := record(v)
		total += num(b["count"])
		failures += num(b["errors"])
	}
	if len(sliceOf(hist["buckets"])) != 24 || total != rows || failures != rows/10 {
		t.Fatal(total, failures)
	}
	t.Log("histogram", time.Since(begin))
	func() {
		defer scaleMeasure(t, "export")()
		exp := call("/exports", "scale-export", Record{"kind": "events", "runId": left})
		res, err := send("/exports/"+str(exp["id"])+"/content", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal(res.StatusCode)
		}
		// Check ordered output incrementally while a second connection reads.
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		results := make(chan []time.Duration, 1)
		go func() {
			var times []time.Duration
			defer func() { results <- times }()
			for ctx.Err() == nil {
				start := time.Now()
				resp, err := send(page+"?limit=20", "", "", nil)
				if err != nil {
					t.Error(err)
					return
				}
				var data Record
				err = json.NewDecoder(resp.Body).Decode(&data)
				resp.Body.Close()
				if err != nil || resp.StatusCode != 200 || num(record(data["data"])["total"]) != rows {
					t.Error("concurrent page", err, resp.StatusCode)
					return
				}
				times = append(times, time.Since(start))
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		}()
		defer func() {
			stop()
			times := <-results
			if len(times) == 0 {
				t.Error("no concurrent reads")
			} else {
				t.Logf("concurrent reads=%d p95=%v", len(times), scaleP95(times))
			}
		}()
		dec := json.NewDecoder(res.Body)
		token := func(want any) {
			got, err := dec.Token()
			if err != nil || got != want {
				t.Fatalf("want %v got %v: %v", want, got, err)
			}
		}
		token(json.Delim('{'))
		token("events")
		token(json.Delim('['))
		count := 0
		for dec.More() {
			var ev struct {
				Line    int
				Content string
			}
			if err := dec.Decode(&ev); err != nil {
				t.Fatal(err)
			}
			count++
			if ev.Line != count || ev.Content != fmt.Sprintf("row-%06d", count) {
				t.Fatal("bad export", count, ev)
			}
		}
		token(json.Delim(']'))
		tail := Record{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				t.Fatal(err)
			}
			var v any
			if err = dec.Decode(&v); err != nil {
				t.Fatal(err)
			}
			tail[k.(string)] = v
		}
		token(json.Delim('}'))
		if !jsonEnd(dec) || count != rows || num(tail["total"]) != rows || tail["truncated"] != false || tail["runId"] != left {
			t.Fatal(count, tail)
		}
		t.Logf("export bytes=%d", dec.InputOffset())
	}()
	right := parse("second", false)
	finish := scaleMeasure(t, "comparison")
	diff := call(base+"/comparison?otherRunId="+right, "", nil)
	if num(diff["unchangedCount"]) != rows || len(sliceOf(diff["differences"])) != 0 || diff["truncated"] != false {
		t.Fatal("comparison", diff["unchangedCount"])
	}
	finish()
	s.mu.Lock()
	t.Logf("event records=%d stored event accounting=%.2f MiB", s.state.cold.eventCount, float64(s.state.cold.eventBytes)/(1<<20))
	s.mu.Unlock()
	// The third copy exceeds the default serialized-state budget for this fixture.
	failed := parse("capacity", true)
	m := s.store.(*MySQLStore)
	var stored, leaked int
	if err := m.reader.QueryRowContext(t.Context(), "SELECT COUNT(*),SUM(run_id=?) FROM wb_event WHERE namespace=?", failed, m.namespace).Scan(&stored, &leaked); err != nil || stored != 2*rows || leaked != 0 {
		t.Fatal("rollback", stored, leaked, err)
	}
	for _, rid := range []string{left, right} {
		p := call("/parse-runs/"+rid+"/events?limit=1", "", nil)
		if num(p["total"]) != rows || len(sliceOf(p["events"])) != 1 {
			t.Fatal("publication lost", rid)
		}
	}
	t.Logf("after quota rejection: committed=%d leaked=%d", stored, leaked)
}

func scaleP95(times []time.Duration) time.Duration {
	sorted := slices.Sorted(slices.Values(times))
	return sorted[(len(sorted)*95-1)/100]
}
func scaleMeasure(t *testing.T, stage string) func() {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	base := m.HeapAlloc
	stop := make(chan struct{})
	done := make(chan uint64, 1)
	go func() {
		peak := base
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				done <- peak
				return
			case <-tick.C:
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc)
			}
		}
	}()
	start := time.Now()
	return func() {
		close(stop)
		t.Logf("%s elapsed=%v sampled heap delta=%.2f MiB", stage, time.Since(start), float64(<-done-base)/(1<<20))
	}
}

// TestScaleMillion builds ten independent runs, then reads all of them
// through the authenticated handler after reopening the namespace.
func TestScaleMillion(t *testing.T) {
	if os.Getenv("LOGAN_SCALE_MILLION") != "1" {
		t.Skip("requires disposable MySQL and explicit opt-in")
	}
	open := exportDBWithLimit(t, 640<<20)
	s := open()
	defer func() { s.Close() }()

	aid := upload(t, s, "p", "million.txt", string(bytes.Repeat([]byte("sample line\n"), 100000)))
	runs := make([]string, 10)
	start := time.Now()
	for i := range runs {
		rid := enqueueTest(t, s, aid, fmt.Sprintf("million-%d", i))
		runs[i] = rid
		deadline := time.Now().Add(90 * time.Second)
		for {
			code, out := req(t, s, "GET", "/parse-runs/"+rid, "p", "", "", nil)
			r := data(t, out)
			if code != 200 || time.Now().After(deadline) {
				t.Fatal(code, r)
			}
			if r["status"] == "succeeded" && num(r["eventCount"]) == 100000 {
				break
			}
			if r["status"] != "running" && r["status"] != "queued" {
				t.Fatal(r)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	t.Logf("publish=%v", time.Since(start))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	s = open()
	s.mu.Lock()

	count, size := s.state.cold.eventCount, s.state.cold.eventBytes
	s.mu.Unlock()
	if count != 1000000 {
		t.Fatal(count)
	}
	t.Logf("restart=%v rows=%d eventMiB=%.2f", time.Since(start), count, float64(size)/(1<<20))
	var extra, issue string
	if os.Getenv("LOGAN_SCALE_MIXED") == "1" {
		extra = enqueueTest(t, s, aid, "mixed-extra")
		waitParseStatus(t, s, extra, "running")
	}
	times := make(chan time.Duration, 200)
	t.Run("concurrent", func(t *testing.T) {
		if extra != "" {
			t.Run("save", func(t *testing.T) {
				t.Parallel()
				code, out := req(t, s, "POST", "/issues", "p", "mixed-save", "", Record{"title": "million mixed"})
				issue = str(data(t, out)["id"])
				if code != 201 || issue == "" {
					t.Fatal(code, issue)
				}
			})
			t.Run("search", func(t *testing.T) {
				t.Parallel()
				code, out := req(t, s, "GET", "/parse-runs/"+runs[0]+"/events?limit=50&query=sample", "p", "", "", nil)
				d := data(t, out)
				if code != 200 || num(d["total"]) != 100000 || len(sliceOf(d["events"])) != 50 {
					t.Fatal(code, d["total"])
				}
			})
		}
		for i, rid := range runs {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				cursor := ""
				for page := 0; page < 20; page++ {
					begin := time.Now()
					code, out := req(t, s, "GET", "/parse-runs/"+rid+"/events?limit=100&cursor="+url.QueryEscape(cursor), "p", "", "", nil)
					times <- time.Since(begin)
					d := data(t, out)
					rows := sliceOf(d["events"])
					if code != 200 || len(rows) != 100 || num(d["total"]) != 100000 {
						t.Fatal(code, len(rows), d["total"])
					}
					for j, raw := range rows {
						ev := record(raw)
						if ev["runId"] != rid || num(ev["line"]) != page*100+j+1 {
							t.Fatal("page mismatch")
						}
					}
					cursor = str(d["nextCursor"])
				}
			})
		}
	})
	close(times)
	var samples []time.Duration
	for d := range times {
		samples = append(samples, d)
	}
	if len(samples) != 200 {
		t.Fatal(len(samples))
	}
	t.Logf("pages=%d p95=%v", len(samples), scaleP95(samples))
	if extra != "" {
		deadline := time.Now().Add(90 * time.Second)
		for {
			code, out := req(t, s, "GET", "/parse-runs/"+extra, "p", "", "", nil)
			r := data(t, out)
			if code == 200 && r["status"] == "succeeded" && num(r["eventCount"]) == 100000 {
				break
			}
			if time.Now().After(deadline) || r["status"] != "running" && r["status"] != "queued" {
				t.Fatal(code, r["status"])
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = open()
		s.mu.Lock()
		count = s.state.cold.eventCount
		saved := s.state.Objects["issues"][issue]
		valid := saved != nil && saved["title"] == "million mixed"
		s.mu.Unlock()
		if count != 1100000 || !valid {
			t.Fatal(count, valid)
		}
		t.Logf("mixed restart rows=%d issue=%v", count, valid)
	}
}
