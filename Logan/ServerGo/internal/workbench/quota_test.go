package workbench

import (
	"context"
	"testing"
)

func TestProjectStorage(t *testing.T) {
	cfg := queueConfig(t, t.TempDir())
	cfg.Projects[0].MaxEventBytes = 1
	cfg.Projects[0].MaxRawBytes = 3
	cfg.Projects = append(cfg.Projects, Project{ID: "other"})
	cfg.Tokens[0].Projects["other"] = "reviewer"
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	aid := upload(t, s, "p", "a.txt", "abc")
	if done, e := s.stageBlobs(context.Background(), "p", []uploadFile{{size: 1}}, func() bool { return false }); e == nil || done != nil {
		t.Fatal("over-limit PUT accepted")
	}
	run := waitParseStatus(t, s, enqueueTest(t, s, aid, "quota"), "failed")
	if record(run["error"])["code"] != "STORE_CAPACITY" {
		t.Fatal(run)
	}
	other := upload(t, s, "other", "b.txt", "abcd")
	code, out := req(t, s, "POST", "/assets/"+other+"/parse-runs", "other", "second", "", Record{"format": "text"})
	if code != 201 {
		t.Fatal(code, out)
	}
	waitParseStatus(t, s, str(data(t, out)["id"]), "succeeded")
	read := func(project string) Record {
		code, out := req(t, s, "GET", "/storage-usage", project, "", "", nil)
		if code != 200 {
			t.Fatal(code, out)
		}
		return data(t, out)
	}
	if p := read("p"); num(p["eventBytes"]) != 0 || num(p["rawBytes"]) != 3 || num(p["maxEventBytes"]) != 1 {
		t.Fatal(p)
	}
	if q := read("other"); num(q["eventBytes"]) <= 1 || num(q["rawBytes"]) != 4 {
		t.Fatal(q)
	}
	if code, _ := req(t, s, "GET", "/storage-usage", "unknown", "", "", nil); code != 403 {
		t.Fatal(code)
	}
}

func TestStorageBudgets(t *testing.T) {
	cfg := queueConfig(t, t.TempDir())
	cfg.MaxRawBytes = -1
	if s, err := Open(cfg); err == nil {
		s.Close()
		t.Fatal("accepted negative budget")
	}
	cfg.MaxRawBytes = 4
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rawFull("p", 4) || !s.rawFull("p", 5) {
		t.Fatal("raw boundary")
	}
	s.state.bucket("events")["a"] = Record{"id": "a", "projectId": "p", "content": "abc"}
	used := s.state.eventUsage("p").total
	s.cfg.MaxEventBytes = used + 1
	if s.eventsFull("p", 1) || !s.eventsFull("other", 2) {
		t.Fatal("shared event boundary")
	}
	s.cfg.MaxMetadataBytes = 1
	if !s.overCapacity() {
		t.Fatal("metadata limit ignored")
	}
}
