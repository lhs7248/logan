package workbench

import (
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func TestEventCleanup(t *testing.T) {
	for _, mode := range []string{"file", "mysql"} {
		t.Run(mode, func(t *testing.T) {
			cfg := queueConfig(t, t.TempDir())
			cfg.Projects[0].RetentionDays = 2
			namespace := id()
			var db *gorm.DB
			if mode == "mysql" {
				dsn := os.Getenv("LOGAN_TEST_WORKBENCH_MYSQL_DSN")
				if dsn == "" {
					t.Skip("requires isolated mysql")
				}
				var err error
				db, err = gorm.Open(mysql.Open(dsn), &gorm.Config{})
				if err != nil {
					t.Fatal(err)
				}
				pool, err := db.DB()
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
			}
			open := func() *Server {
				if db != nil {
					store, err := NewMySQLStore(db, namespace)
					if err != nil {
						t.Fatal(err)
					}
					cfg.Store = store
				}
				s, err := Open(cfg)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			s := open()
			defer func() { s.Close() }()
			live := upload(t, s, "p", "live.txt", "live")
			good := enqueueTest(t, s, live, "live")
			waitParseStatus(t, s, good, "succeeded")
			usage := func() int {
				code, out := req(t, s, "GET", "/storage-usage", "p", "", "", nil)
				if code != 200 {
					t.Fatal(code, out)
				}
				return num(data(t, out)["eventBytes"])
			}
			base := usage()
			total := cleanupBatch*4 + 1
			if db != nil && os.Getenv("LOGAN_SCALE_100K") == "1" {
				total = 100000
			}
			old := upload(t, s, "p", "old.txt", strings.Repeat("expired\n", total))
			rid := enqueueTest(t, s, old, "old")
			run := waitParseStatus(t, s, rid, "succeeded")
			until, err := time.Parse(time.RFC3339Nano, str(run["expiresAt"]))
			if err != nil || time.Until(until) < 47*time.Hour || time.Until(until) > 48*time.Hour {
				t.Fatal(run["expiresAt"])
			}
			s.lockWriter()
			ok := s.persistJob(func() {
				s.state.Objects["parseRuns"][rid]["expiresAt"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
				s.purgeExpired()
			})
			s.mu.Unlock()
			if !ok {
				t.Fatal("cannot expire run")
			}
			if db != nil {
				pool, _ := db.DB()
				tx, err := pool.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				var key []byte
				if err = tx.QueryRow("SELECT key_hash FROM wb_event WHERE namespace=? AND project_id='p' AND run_id=? ORDER BY line_no LIMIT 1 FOR UPDATE", namespace, rid).Scan(&key); err != nil {
					t.Fatal(err)
				}
				before := usage()
				if _, err = s.cleanupEvents(); err == nil || usage() != before {
					t.Fatal("locked batch advanced")
				}
				if err = tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				if more, err := s.cleanupEvents(); err != nil || !more {
					t.Fatal(more, err)
				}
				var remaining int
				if err = pool.QueryRow("SELECT COUNT(*) FROM wb_event WHERE namespace=? AND run_id=?", namespace, rid).Scan(&remaining); err != nil || remaining != total-cleanupBatch {
					t.Fatal(remaining, err)
				}
			} else if _, err = s.cleanupEvents(); err != nil {
				t.Fatal(err)
			}
			s.Close()
			started := time.Now()
			s = open()
			upload(t, s, "p", "concurrent.txt", "concurrent")
			uploaded := time.Since(started)
			reads := 0
			deadline := time.Now().Add(time.Minute)
			for usage() != base {
				if time.Now().After(deadline) {
					t.Fatal("restart did not drain expired events", usage(), base)
				}
				if code, _ := req(t, s, "GET", "/parse-runs/"+good+"/events", "p", "", "", nil); code != 200 {
					t.Fatal(code)
				}
				reads++
				time.Sleep(10 * time.Millisecond)
			}
			t.Logf("expired=%d restart+upload=%v reads=%d drained=%v", total, uploaded, reads, time.Since(started))
			if code, _ := req(t, s, "GET", "/parse-runs/"+rid+"/events", "p", "", "", nil); code != 410 {
				t.Fatal(code)
			}
			if db != nil {
				pool, _ := db.DB()
				var count int
				if err = pool.QueryRow("SELECT COUNT(*) FROM wb_event WHERE namespace=?", namespace).Scan(&count); err != nil || count != 1 {
					t.Fatal(count, err)
				}
			}
		})
	}
}
