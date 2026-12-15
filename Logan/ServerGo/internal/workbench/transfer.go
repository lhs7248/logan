package workbench

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type uploadFile struct {
	name, key, hash, protocol string
	file                      *os.File
	size                      int64
	empty, binary             bool
}
type importBatch struct {
	meta       Record
	files      []uploadFile
	normalized []byte
}

func (b *importBatch) close() {
	for _, f := range b.files {
		f.file.Close()
	}
}

var errUploadLimit = errors.New("upload exceeds configured limit")

func uploadFailure(err error) *apiError {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) || errors.Is(err, io.ErrShortWrite) {
		return fail(503, "STAGING_FAILED", "Temporary upload storage unavailable")
	}
	return fail(400, "UPLOAD_INCOMPLETE", "Could not read complete upload")
}
func readUpload(src io.Reader, limit int64) (uploadFile, error) {
	f, err := os.CreateTemp("", "logan-upload-*")
	if err != nil {
		return uploadFile{}, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return uploadFile{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(src, limit+1))
	if err != nil || n > limit {
		f.Close()
		if err == nil {
			err = errUploadLimit
		}
		return uploadFile{}, err
	}
	return uploadFile{file: f, hash: hex.EncodeToString(h.Sum(nil)), size: n}, nil
}
func (f uploadFile) reader() io.Reader { return io.NewSectionReader(f.file, 0, f.size) }
func (f *uploadFile) inspect() {
	r := bufio.NewReader(f.reader())
	prefix, _ := r.Peek(4)

	if len(prefix) > 0 && prefix[0] == 1 {
		f.protocol = "native"
		return
	}
	f.binary = bytes.HasPrefix(prefix, []byte("PK\x03\x04")) || bytes.HasPrefix(prefix, []byte{0x1f, 0x8b})
	f.empty = true
	for {
		ch, n, err := r.ReadRune()
		if err != nil {
			break
		}
		if !unicode.IsSpace(ch) {
			f.empty = false
		}
		if ch == 0 || ch == utf8.RuneError && n == 1 {
			f.binary = true
		}
	}
	if f.empty {
		return
	}
	if webUpload(f.reader()) {
		f.protocol = "web"
		return
	}
	scanner := bufio.NewScanner(f.reader())
	scanner.Buffer(make([]byte, 4096), int(f.size)+1)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if line[0] == '{' && webUpload(bytes.NewReader(line)) {
			f.protocol = "web"
			return
		}
		first, _, _ := bytes.Cut(line, []byte(","))
		if len(first) > 0 && (first[0] == '%' || first[0] == '{') && bytes.IndexByte(first, '%') >= 0 {
			if decoded, err := url.QueryUnescape(string(first)); err == nil && webUpload(strings.NewReader(decoded)) {
				f.protocol = "web"
				return
			}
		}
	}
}
func webUpload(r io.Reader) bool {
	d := json.NewDecoder(r)
	token, err := d.Token()
	if err != nil {
		return false
	}
	switch token {
	case json.Delim('['):
		for d.More() {
			var row map[string]json.RawMessage
			if d.Decode(&row) != nil {
				return false
			}
			if row["logArray"] != nil || row["v"] != nil && row["l"] != nil && string(row["v"]) != "null" && string(row["l"]) != "null" {
				return true
			}
		}
	case json.Delim('{'):
		var v, l bool
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return false
			}
			if key == "logArray" {
				return true
			}
			var value json.RawMessage
			if d.Decode(&value) != nil {
				return false
			}
			if string(value) != "null" {
				v = v || key == "v"
				l = l || key == "l"
			}
			if v && l {
				return true
			}
		}
	}
	return false
}
func (s *Server) readImport(r *http.Request) (*importBatch, *apiError) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" || r.Body == nil {
		return nil, fail(400, "MULTIPART_REQUIRED", "Upload metadata and repeated files parts")
	}
	if r.ContentLength > 32<<20 {
		return nil, fail(413, "BODY_TOO_LARGE", "Request exceeds 32 MiB")
	}
	src := &io.LimitedReader{R: r.Body, N: 32<<20 + 1}
	mr := multipart.NewReader(src, params["boundary"])
	batch := &importBatch{meta: Record{}}
	keep := false
	defer func() {
		if !keep {
			batch.close()
		}
	}()
	var total int64
	var parts []Record
	for {
		part, err := mr.NextPart()
		if src.N == 0 {
			return nil, fail(413, "BODY_TOO_LARGE", "Request exceeds 32 MiB")
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fail(400, "MULTIPART_INVALID", "Malformed upload")
		}
		var hash string
		switch part.FormName() {
		case "metadata":
			b, err := io.ReadAll(io.LimitReader(part, 65537))
			if err != nil || len(b) > 65536 || json.Unmarshal(b, &batch.meta) != nil {
				return nil, fail(400, "METADATA_INVALID", "Metadata must be a bounded JSON object")
			}
			hash = digest(normalizedBody("application/json", b))
		case "files":
			if len(batch.files) >= 10 {
				return nil, fail(413, "TOO_MANY_FILES", "Maximum 10 files")
			}
			f, err := readUpload(part, s.cfg.MaxFileBytes)
			if err != nil && !errors.Is(err, errUploadLimit) {
				return nil, uploadFailure(err)
			}
			if err != nil {
				return nil, fail(413, "FILE_TOO_LARGE", "File exceeds configured limit")
			}
			total += f.size
			if total > s.cfg.MaxBatchBytes {
				f.file.Close()
				return nil, fail(413, "BATCH_TOO_LARGE", "Batch exceeds configured limit")
			}
			f.name = filepath.Base(part.FileName())
			f.inspect()
			batch.files = append(batch.files, f)
			hash = f.hash
		default:
			h := sha256.New()
			if _, err := io.Copy(h, part); err != nil {
				return nil, fail(400, "MULTIPART_INVALID", "Malformed upload")
			}
			hash = hex.EncodeToString(h.Sum(nil))
		}
		parts = append(parts, Record{"field": part.FormName(), "filename": part.FileName(), "hash": hash})
	}
	if _, err := io.Copy(io.Discard, src); err != nil || src.N == 0 {
		return nil, fail(413, "BODY_TOO_LARGE", "Request exceeds 32 MiB")
	}
	if len(batch.files) == 0 {
		return nil, fail(422, "FILES_REQUIRED", "Select at least one file")
	}
	batch.normalized, _ = json.Marshal(parts)
	keep = true
	return batch, nil
}

func (q *request) rawDownload(a Record) (any, int, *apiError) {
	open, e := q.parseSource(a)
	if e != nil {
		return nil, 0, e
	}
	q.open = open
	q.filename = str(a["name"])
	q.length = num(a["size"])
	q.checksum = str(a["rawHash"])
	q.contentType = "application/octet-stream"
	return nil, 200, nil
}

// Hold back the last block until length and digest match. A later failure
// deliberately leaves a short Content-Length response, never a JSON suffix.
func (q *request) sendDownload(w http.ResponseWriter, status int) {
	if q.open != nil {
		r, err := q.open(q.r.Context())
		if err != nil {
			writeError(w, q.trace, fail(503, "STORE_UNAVAILABLE", "Raw storage unavailable"))
			return
		}
		defer r.Close()
		q.stream = r
	}
	if q.stream == nil {
		q.stream = bytes.NewReader(q.download)
		q.length = len(q.download)
	}
	h := sha256.New()
	buf := make([]byte, 64<<10)
	left := q.length
	started := false
	for {
		if q.r.Context().Err() != nil {
			return
		}
		block := buf[:min(len(buf), left)]
		_, err := io.ReadFull(q.stream, block)
		left -= len(block)
		if q.checksum != "" {
			h.Write(block)
		}
		if err == nil && left == 0 {
			var extra [1]byte
			if n, end := q.stream.Read(extra[:]); n != 0 || end != io.EOF || q.checksum != "" && hex.EncodeToString(h.Sum(nil)) != q.checksum {
				err = io.ErrUnexpectedEOF
			}
		}
		if err != nil {
			if !started {
				writeError(w, q.trace, fail(503, "STORE_CORRUPT", "Original asset could not be read"))
			}
			return
		}
		if !started {
			w.Header().Set("Content-Type", q.contentType)
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", q.filename))
			w.Header().Set("Content-Length", strconv.Itoa(q.length))
			w.WriteHeader(status)
			started = true
		}
		if _, err = w.Write(block); err != nil || left == 0 {
			return
		}
	}
}
