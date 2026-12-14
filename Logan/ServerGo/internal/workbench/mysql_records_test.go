package workbench

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// Run only against a disposable schema with 001, 002 and 003 already applied.
func TestRecordsMySQLRoundTrip(t *testing.T) {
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
	ns := "test-" + id()
	open := func() *MySQLStore {
		store, err := NewMySQLStore(db, ns)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		return store
	}
	state := emptyState()
	state.bucket("empty")
	state.bucket("events")["event"] = Record{"projectId": "p", "runId": "run", "line": float64(7), "content": "中文🌏"}
	state.bucket("parseRuns")["run"] = Record{"projectId": "p", "status": "succeeded"}
	state.bucket("raw")["asset"] = Record{"projectId": "p", "content": "AA=="}
	state.bucket("audit")["a"] = Record{"projectId": "p"}
	state.bucket("issues")["i"] = Record{"projectId": "p2", "note": "before"}
	state.Idempotency["p\x00actor\x00key"] = Receipt{Status: 200, Body: json.RawMessage(`{"ok":true}`)}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec("INSERT INTO workbench_state(namespace,revision,payload) VALUES(?,1,?)", ns, data).Error; err != nil {
		t.Fatal(err)
	}
	store := open()
	if _, err = store.Load(); err == nil {
		t.Fatal("snapshot opened without conversion")
	}
	if err = store.Convert(false); err != nil {
		t.Fatal(err)
	}
	check := func() {
		loaded, err := store.Load()
		if err != nil || !reflect.DeepEqual(state, loaded) {
			t.Fatalf("reload mismatch: %v", err)
		}
	}
	check()
	state.Objects["issues"]["i"]["note"] = "after"
	delete(state.Objects["raw"], "asset")
	if err = store.Save(state); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store = open()
	check()
	broken := clone(state)
	broken.bucket("issues")["bad"] = Record{"invalid": make(chan int)}
	if err = store.Save(broken); err == nil {
		t.Fatal("accepted unsupported value")
	}
	check()
	if err = store.Convert(true); err != nil {
		t.Fatal(err)
	}
	var restored []byte
	if err = pool.QueryRow("SELECT payload FROM workbench_state WHERE namespace=?", ns).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	var snapshot State
	if err = json.Unmarshal(restored, &snapshot); err != nil || !reflect.DeepEqual(state, &snapshot) {
		t.Fatal("rollback lost updates")
	}
	if err = store.Convert(false); err != nil {
		t.Fatal(err)
	}
	check()
}
