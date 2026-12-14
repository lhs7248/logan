package workbench

import (
	"crypto/sha256"
	"errors"
	"net/url"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestStoredObjectReadThrough(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := emptyState()
	q := request{s: &Server{store: &MySQLStore{reader: db, namespace: "ns"}, state: s}, project: "p"}
	asset := Record{"id": "a"}
	s.bucket("raw")["a"] = Record{"projectId": "p", "content": "QQ=="}
	if b, e := q.raw(asset); e != nil || string(b) != "A" {
		t.Fatalf("pending: %q %v", b, e)
	}
	delete(s.bucket("raw"), "a")
	hash := sha256.Sum256([]byte("a"))
	lookup := func() *sqlmock.ExpectedQuery {
		return mock.ExpectQuery("SELECT payload FROM wb_raw WHERE namespace=.* AND kind=.* AND key_hash=.* AND project_id=.* AND object_key=").WithArgs("ns", "raw", hash[:], "p", "a")
	}
	lookup().WillReturnRows(sqlmock.NewRows([]string{"payload"}).AddRow(`{"projectId":"p","content":"Qg=="}`))
	if b, e := q.raw(asset); e != nil || string(b) != "B" {
		t.Fatalf("persisted: %q %v", b, e)
	}
	lookup().WillReturnRows(sqlmock.NewRows([]string{"payload"}))
	if _, e := q.raw(asset); e == nil || e.status != 410 {
		t.Fatalf("missing: %v", e)
	}
	lookup().WillReturnError(errors.New("offline"))
	if _, e := q.raw(asset); e == nil || e.status != 503 {
		t.Fatalf("database error: %v", e)
	}
	asset["expiresAt"] = "2000-01-01T00:00:00Z"
	if _, e := q.raw(asset); e == nil || e.status != 410 {
		t.Fatalf("expired: %v", e)
	}
	mock.ExpectQuery("SELECT payload FROM wb_event WHERE").WithArgs("ns", "events", hash[:], "p", "a").WillReturnRows(sqlmock.NewRows([]string{"payload"}).AddRow(`{"projectId":"other"}`))
	if _, e := q.storedObject("events", "a"); e == nil || e.status != 404 {
		t.Fatalf("other project: %v", e)
	}
	if len(s.bucket("raw"))+len(s.bucket("events")) != 0 {
		t.Fatal("read populated pending state")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStoredEventQueries(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q := request{s: &Server{store: &MySQLStore{reader: db, namespace: "ns"}, state: emptyState()}, project: "p"}
	run := Record{"id": "r", "projectId": "p"}
	mock.ExpectQuery("SELECT payload FROM wb_event .*namespace=.* AND project_id=.* AND run_id=.* AND event_module=.* ORDER BY page_key").WithArgs("ns", "p", "r", "net").WillReturnRows(sqlmock.NewRows([]string{"payload"}).AddRow(`{"id":"a","runId":"r","projectId":"p","requestId":"req"}`))
	events, hash, e := q.filtered(run, url.Values{"module": {"net"}})
	if e != nil || hash == "" || len(events) != 1 || events[0]["id"] != "a" {
		t.Fatalf("filtered: %v %v", events, e)
	}
	mock.ExpectQuery("SELECT payload FROM wb_event .*object_key<>.*requestId.*LIMIT 100").WithArgs("ns", "p", "r", "a", "req").WillReturnRows(sqlmock.NewRows([]string{"payload"}).AddRow(`{"id":"b","runId":"r","projectId":"p","requestId":"req"}`))
	out, _, e := q.related(events[0])
	if e != nil || len(out.(Record)["events"].([]Record)) != 1 {
		t.Fatalf("related: %v %v", out, e)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
