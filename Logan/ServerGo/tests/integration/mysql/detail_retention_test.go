//go:build integration

package mysql

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"logan/servergo/internal/native"
	"logan/servergo/internal/protocol"
	"logan/servergo/internal/repository"
	"logan/servergo/internal/weblog"
)

type retainedNativeObject struct {
	name  string
	data  []byte
	reads atomic.Int32
}

func (s *retainedNativeObject) Get(_ context.Context, name string) (io.ReadCloser, error) {
	if name != s.name {
		return nil, fmt.Errorf("unexpected object name")
	}
	s.reads.Add(1)
	return io.NopCloser(bytes.NewReader(s.data)), nil
}

// Use a dedicated isolated database and simulated timestamps, not actual sleep.
func TestSplitRetentionRebuildsNativeAndWebDetails(t *testing.T) {
	db := dbFor(t)
	ctx := context.Background()
	r := repository.NewMaintenance(db, "native-it")
	must(t, r.Validate(ctx))
	now := time.Now()
	rawCutoff := now.Add(-30 * 24 * time.Hour).UnixMilli()
	detailCutoff := now.Add(-15 * 24 * time.Hour).UnixMilli()
	old := now.Add(-20 * 24 * time.Hour).UnixMilli()
	name := fmt.Sprintf("split-cache-%d", now.UnixNano())
	t.Cleanup(func() {
		// Leave no pending object for the other tests sharing the disposable DB.
		must(t, db.Exec("DELETE FROM logan_managed_object WHERE scope=? AND name=?", "native-it", name).Error)
	})
	nativeTask := repository.NativeTask{Platform: 1, LogFileName: &name, AddTime: old, Status: 1}
	must(t, r.BeginObject(ctx, "native-it", name))
	must(t, repository.NewTrackedNativeTasks(db, "native-it").Create(ctx, &nativeTask))
	webSource := fmt.Sprintf(`["{\"t\":1,\"c\":\"web+before\",\"d\":%d}"]`, old)
	webTask := repository.WebTask{DeviceID: name, PageNum: 1, Content: webSource, AddTime: old, LogDate: old, Status: 1}
	must(t, db.Create(&webTask).Error)
	for _, table := range []struct {
		name string
		id   int64
	}{{"logan_task", nativeTask.ID}, {"web_task", webTask.ID}} {
		must(t, db.Exec("UPDATE "+table.name+" SET update_time=FROM_UNIXTIME(? / 1000) WHERE id=?", old, table.id).Error)
	}
	must(t, db.Create(&repository.NativeDetail{TaskID: nativeTask.ID, LogType: 1, Content: "native before", LogTime: old}).Error)
	must(t, db.Create(&repository.WebDetail{TaskID: webTask.ID, LogType: 1, Content: "web before", AddTime: old, LogTime: old}).Error)
	l := lease(t, r, "split-detail-retention", "owner", 30*time.Second)
	_, err := r.PruneDetails(ctx, l, rawCutoff, detailCutoff, 100, "native-it")
	must(t, err)
	for _, p := range []struct {
		kind, task, detail string
		id                 int64
	}{{"native", "logan_task", "logan_log_detail", nativeTask.ID}, {"web", "web_task", "web_detail", webTask.ID}} {
		if count(t, db, p.task, "id=? AND status=0", p.id) != 1 || count(t, db, p.detail, "task_id=?", p.id) != 0 || count(t, db, "logan_processing_job", "kind=? AND task_id=?", p.kind, p.id) != 0 {
			t.Fatalf("%s source/cache state incorrect after eviction", p.kind)
		}
	}
	if count(t, db, "logan_managed_object", "scope=? AND name=? AND state='referenced'", "native-it", name) != 1 || count(t, db, "web_task", "id=? AND content=?", webTask.ID, webSource) != 1 {
		t.Fatal("original sources lost during cache eviction")
	}
	n := repository.NewNativeQueries(db, 1<<20)
	w := repository.NewWebRepository(db, 1<<20)
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, err = fmt.Fprintf(gz, "{\"f\":1,\"c\":\"native before\",\"l\":%d}\n", old)
	must(t, err)
	must(t, gz.Close())
	store := &retainedNativeObject{name: name, data: compressed.Bytes()}
	nativeQuery, err := native.NewQueryService(native.QueryConfig{MaxCompressed: 1 << 20, MaxPlain: 1 << 20, MaxStaged: 1 << 20, MaxLine: 4096, MaxRecords: 100, MaxIDs: 100, Workers: 2, Timeout: 10 * time.Second, Wait: 10 * time.Second, TempDir: t.TempDir()}, store, n)
	must(t, err)
	nativeQuery.Start(ctx)
	defer nativeQuery.Close()
	webQuery, err := weblog.NewService(weblog.Config{MaxBytes: 1 << 20, MaxTasks: 100, Workers: 1, Timeout: 10 * time.Second, Wait: 10 * time.Second, Timezone: "Asia/Shanghai"}, protocol.NewWebDecoder(nil, 1<<20), w)
	must(t, err)
	webQuery.Start(ctx)
	defer webQuery.Close()
	// Concurrent first queries coalesce into one persistent processing job.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pages, err := nativeQuery.Brief(ctx, nativeTask.ID, nil, nil)
			if err == nil && (len(pages) != 1 || len(pages[0]) != 1) {
				err = fmt.Errorf("native index failed to reconstruct")
			}
			if err == nil {
				detail, detailErr := nativeQuery.Detail(ctx, pages[0][0].ID)
				err = detailErr
				if err == nil && (detail == nil || detail.Content == nil || *detail.Content != "native before") {
					err = fmt.Errorf("native detail failed to reconstruct")
				}
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	if store.reads.Load() != 1 || count(t, db, "logan_processing_job", "kind='native' AND task_id=? AND state='done'", nativeTask.ID) != 1 {
		t.Fatal("native reconstruction was not coalesced")
	}
	webPages, err := webQuery.Index(ctx, []int64{webTask.ID}, nil, "", 0, 1440)
	must(t, err)
	if len(webPages) != 1 || len(webPages[0]) != 1 {
		t.Fatal("web index failed to reconstruct")
	}
	webDetail, err := webQuery.Detail(ctx, webPages[0][0].ID)
	must(t, err)
	if webDetail == nil || webDetail.Content == nil || *webDetail.Content != "web before" {
		t.Fatal("web detail failed to reconstruct")
	}
	for _, p := range []struct {
		kind, task, detail string
		id                 int64
		content            string
	}{{"native", "logan_task", "logan_log_detail", nativeTask.ID, "native before"}, {"web", "web_task", "web_detail", webTask.ID, "web before"}} {
		if count(t, db, p.task, "id=? AND status=1", p.id) != 1 || count(t, db, p.detail, "task_id=? AND content=?", p.id, p.content) != 1 || count(t, db, "logan_processing_job", "kind=? AND task_id=? AND state='done'", p.kind, p.id) != 1 {
			t.Fatalf("%s reconstructed data incorrect", p.kind)
		}
	}
	// Newly parsed details must not be immediately evicted despite old raw age.
	_, err = r.PruneDetails(ctx, l, rawCutoff, detailCutoff, 100, "native-it")
	must(t, err)
	if count(t, db, "logan_log_detail", "task_id=?", nativeTask.ID) != 1 || count(t, db, "web_detail", "task_id=?", webTask.ID) != 1 {
		t.Fatal("recently reconstructed details were immediately evicted")
	}
	// The 30-day source expiry still removes the index and reconstructed detail.
	_, err = r.Prune(ctx, l, old+1, 100, "native-it")
	must(t, err)
	if count(t, db, "logan_task", "id=?", nativeTask.ID) != 0 || count(t, db, "web_task", "id=?", webTask.ID) != 0 {
		t.Fatal("source retention did not remove expired indexes")
	}
	if count(t, db, "logan_managed_object", "scope=? AND name=? AND state='pending'", "native-it", name) != 1 {
		t.Fatal("expired native object was not scheduled for reclamation")
	}
}
