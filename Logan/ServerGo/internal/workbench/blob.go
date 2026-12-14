package workbench

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// BlobStore implementations must support retrying Delete on absent objects.
type BlobStore interface {
	Put(context.Context, string, io.ReadSeeker, int64) error
	Get(context.Context, string) (io.ReadCloser, error)
	Delete(context.Context, string) error
}
type localBlobs struct{ dir string }

var validBlobKey = regexp.MustCompile("^raw-[0-9a-f]{32}$")

func newLocalBlobs(dir string) (BlobStore, error) {
	path := filepath.Join(dir, "raw-objects")
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("private raw object directory required")
	}
	return localBlobs{path}, nil
}
func (l localBlobs) Put(ctx context.Context, key string, r io.ReadSeeker, size int64) error {
	if !validBlobKey.MatchString(key) {
		return os.ErrInvalid
	}
	f, err := os.OpenFile(filepath.Join(l.dir, key), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	// A durable intent already owns this random key. Readers only see it after commit.
	_, err = io.CopyN(f, r, size)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	d, err := os.Open(l.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err = d.Sync(); err != nil {
		return err
	}
	return ctx.Err()
}
func (l localBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if !validBlobKey.MatchString(key) {
		return nil, os.ErrInvalid
	}
	return os.OpenInRoot(l.dir, key)
}
func (l localBlobs) Delete(ctx context.Context, key string) error {
	if !validBlobKey.MatchString(key) {
		return os.ErrInvalid
	}
	err := os.Remove(filepath.Join(l.dir, key))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

const blobRefs = "rawObjects"
const blobPending = "rawPending"

// Persist ownership before PUT. Linking the asset and removing the intent
// are part of the same metadata commit, including for SDK parse jobs.
func (s *Server) stageBlobs(ctx context.Context, project string, files []uploadFile, replayed func() bool) (func(), *apiError) {
	s.lockWriter()
	if s.closed || s.unhealthy != nil || s.cfg.Blobs == nil {
		s.mu.Unlock()
		return nil, fail(503, "STORE_UNAVAILABLE", "Raw storage unavailable")
	}
	if replayed() {
		s.mu.Unlock()
		return func() {}, nil
	}
	var incoming int64
	for _, f := range files {
		incoming += f.size
	}
	if s.rawFull(project, incoming) {
		s.mu.Unlock()
		return nil, fail(507, "STORE_CAPACITY", "Raw storage capacity reached")
	}
	before := s.beginChange()
	for i := range files {
		key := "raw-" + id()
		files[i].key = key
		s.state.bucket(blobPending)[key] = Record{"projectId": project, "backend": s.cfg.BlobID}
	}
	if s.overCapacity() {
		s.rollbackChange(before)
		s.mu.Unlock()
		return nil, fail(507, "STORE_CAPACITY", "Storage capacity reached")
	}
	if err := s.store.Save(s.state); err != nil {
		s.unhealthy = err
		s.mu.Unlock()
		return nil, fail(503, "STORE_UNAVAILABLE", "Cannot reserve raw storage")
	}
	s.epoch++
	for _, f := range files {
		s.activeBlobs[f.key] = true
	}
	s.mu.Unlock()
	finish := func() {
		s.mu.Lock()
		orphan := false
		for _, f := range files {
			delete(s.activeBlobs, f.key)
			orphan = orphan || s.state.Objects[blobPending][f.key] != nil
		}
		s.mu.Unlock()
		if orphan {
			s.reapBlobs()
		}
	}
	for _, f := range files {
		if err := s.cfg.Blobs.Put(ctx, f.key, io.NewSectionReader(f.file, 0, f.size), f.size); err != nil {
			finish()
			return nil, fail(503, "STORE_UNAVAILABLE", "Raw upload failed")
		}
	}
	return finish, nil
}
func (s *Server) linkBlob(a Record, f uploadFile) {
	delete(s.state.bucket(blobPending), f.key)
	s.state.bucket(blobRefs)[str(a["id"])] = Record{"projectId": a["projectId"], "key": f.key, "backend": s.cfg.BlobID, "size": int(f.size)}
}

// Retries failed deletes on the next sweep. Never compensate an ambiguous
// commit until restart has reloaded the authoritative metadata.
func (s *Server) reapBlobs() {
	s.reapMu.Lock()
	defer s.reapMu.Unlock()
	s.lockWriter()
	if s.closed || s.unhealthy != nil || s.cfg.Blobs == nil {
		s.mu.Unlock()
		return
	}
	pending := map[string]string{}
	for key := range s.state.Objects[blobPending] {
		if !s.activeBlobs[key] {
			pending[key] = ""
		}
	}
	for aid, ref := range s.state.Objects[blobRefs] {
		if recordExpired(s.state.Objects["assets"][aid]) {
			pending[str(ref["key"])] = aid
		}
	}
	s.mu.Unlock()
	deleted := map[string]string{}
	for key, aid := range pending {
		if s.ctx.Err() != nil {
			break
		}
		ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
		if validBlobKey.MatchString(key) && s.cfg.Blobs.Delete(ctx, key) == nil {
			deleted[key] = aid
		}
		cancel()
	}
	if len(deleted) == 0 {
		return
	}
	s.lockWriter()
	defer s.mu.Unlock()
	if s.closed || s.unhealthy != nil {
		return
	}
	s.persistJob(func() {
		for key, aid := range deleted {
			if aid == "" {
				delete(s.state.Objects[blobPending], key)
			} else {
				delete(s.state.Objects[blobRefs], aid)
			}
		}
	})
}
