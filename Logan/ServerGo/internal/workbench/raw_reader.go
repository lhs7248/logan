package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"strings"
)

// walkRecords serializes the raw record with encoding/json (sorted keys).
// Base64 has no escaped bytes. Slice the binary payload, not JSON_EXTRACT,
// so the database need not parse the entire document for every chunk.
const rawPrefix = `{"content":"`
const rawChunkSize = 256 << 10

type rawChunks struct {
	ctx          context.Context
	store        *MySQLStore
	id, project  string
	offset, left int
	buf          []byte
}

func (c *rawChunks) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	if len(c.buf) == 0 {
		if c.left == 0 {
			return 0, io.EOF
		}
		n := min(rawChunkSize, c.left)
		hash := sha256.Sum256([]byte(c.id))
		err := c.store.reader.QueryRowContext(c.ctx, `SELECT SUBSTRING(payload,?,?) FROM wb_raw
 WHERE namespace=? AND kind='raw' AND key_hash=? AND project_id=? AND object_key=? AND LEFT(payload,?)=?`,
			len(rawPrefix)+1+c.offset, n+1, c.store.namespace, hash[:], c.project, c.id, len(rawPrefix), rawPrefix).Scan(&c.buf)
		if err != nil {
			return 0, err
		}
		if len(c.buf) != n+1 || c.left == n && c.buf[n] != '"' {
			return 0, errors.New("invalid raw payload length")
		}
		c.buf = c.buf[:n]
		c.left -= n
		c.offset += n
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

type openRaw func(context.Context) (io.ReadCloser, error)

func (q *request) parseSource(a Record) (openRaw, *apiError) {
	id, project, size := str(a["id"]), q.project, num(a["size"])
	missing := fail(410, "SOURCE_EXPIRED", "Original asset is unavailable")
	if q.expired(a) || a["projectId"] != project || size <= 0 {
		return nil, missing
	}
	if ref := q.s.state.Objects[blobRefs][id]; ref != nil {
		key := str(ref["key"])
		store := q.s.cfg.Blobs
		if ref["projectId"] != project || !validBlobKey.MatchString(key) || store == nil || ref["backend"] != q.s.cfg.BlobID {
			return nil, missing
		}
		return func(ctx context.Context) (io.ReadCloser, error) { return store.Get(ctx, key) }, nil
	}
	if a["origin"] == "demo" && a["rawHash"] == digest([]byte(demoContent)) {
		return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(demoContent)), nil }, nil
	}
	if m, ok := q.s.store.(*MySQLStore); ok && q.s.state.cold != nil {
		if _, ok := q.s.state.cold.raw[id]; !ok && q.s.state.Objects["raw"][id] == nil {
			return nil, missing
		}
		return func(ctx context.Context) (io.ReadCloser, error) {
			return io.NopCloser(base64.NewDecoder(base64.StdEncoding, &rawChunks{ctx: ctx, store: m, id: id, project: project, left: base64.StdEncoding.EncodedLen(size)})), nil
		}, nil
	}
	raw, e := q.storedObject("raw", id)
	if e != nil {
		return nil, e
	}
	encoded := str(raw["content"])
	return func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded))), nil
	}, nil
}
