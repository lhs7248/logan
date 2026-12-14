package workbench

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
)

// Only MySQL runtime jobs need a staging file. Unlink before writing any
// plaintext. Readers see the new run and its rows in one existing transaction.
type eventStage struct {
	tx          *sql.Tx
	file        *os.File
	writer      *bufio.Writer
	project     string
	count       int
	size, limit int64
}

func newEventStage(project string, limit int64) (*eventStage, error) {
	f, err := os.CreateTemp("", "logan-events-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, err
	}
	return &eventStage{file: f, writer: bufio.NewWriterSize(f, 64<<10), project: project, limit: limit}, nil
}

var stageFull = errors.New("event capacity exceeded")

func (s *eventStage) add(ev Record) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	id := str(ev["id"])
	key, _ := json.Marshal(id)
	s.size += int64(len(key) + len(body) + 2)
	if s.size > s.limit {
		return stageFull
	}
	// Generated run IDs and numeric line numbers cannot contain tabs or newlines.
	if _, err = s.writer.WriteString(id + "\t"); err != nil {
		return err
	}
	if _, err = s.writer.Write(body); err != nil {
		return err
	}
	if err = s.writer.WriteByte('\n'); err != nil {
		return err
	}
	s.count++
	return nil
}
func (s *eventStage) replay(visit func(rowData) error) error {
	if err := s.writer.Flush(); err != nil {
		return err
	}
	if _, err := s.file.Seek(0, 0); err != nil {
		return err
	}
	r := bufio.NewReader(s.file)
	for i := 0; i < s.count; i++ {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return err
		}
		id, body, ok := bytes.Cut(line[:len(line)-1], []byte{'\t'})
		if !ok {
			return errors.New("invalid staged event")
		}
		if err := visit(rowData{recordKey{"events", string(id)}, s.project, body}); err != nil {
			return err
		}
	}
	return nil
}

// Called with the state mutex held. Keep the lease transaction open until
// Save commits the run status, quota accounting and manifest with its rows.
func (s *Server) loadStage(ctx context.Context, stage *eventStage) error {
	m := s.store.(*MySQLStore)
	s.publishing = make(chan struct{})
	s.mu.Unlock()
	defer func() { s.mu.Lock(); close(s.publishing); s.publishing = nil }()
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.beginWrite(ctx)
	if err != nil {
		return err
	}
	scratch := &State{cold: newColdState()}
	if err = m.writeBatches(ctx, tx, scratch, nil, stage); err != nil {
		tx.Rollback()
		return err
	}
	stage.tx = tx
	return nil
}
