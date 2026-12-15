package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// RecoveryReport never includes object keys, log text, credentials or DSNs.
type RecoveryReport struct {
	Revision                                    int64
	Events, Verified, Expired, Pending, Invalid int
	Bytes                                       int64
	DatabaseSHA256                              string
}

// VerifyRecovery requires an exclusive offline lease. Do not Open the server:
// startup would recover jobs, advance the revision and delete expired objects.
func (m *MySQLStore) VerifyRecovery(ctx context.Context, cfg Config) (RecoveryReport, error) {
	var report RecoveryReport
	st, err := m.LoadRuntime()
	if err != nil || m.revision == 0 {
		return report, errors.New("missing or inconsistent namespace")
	}
	if cfg.Blobs == nil {
		if cfg.Dir == "" {
			return report, errors.New("missing local data directory")
		}
		path := filepath.Join(cfg.Dir, "raw-objects")
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return report, errors.New("private raw directory required")
		}
		cfg.Blobs = localBlobs{path}
		cfg.BlobID = "local"
	}
	s := &Server{state: st, store: m, cfg: cfg}
	report.Revision = m.revision
	report.Events = st.cold.eventCount
	report.Pending = len(st.Objects[blobPending])
	seen := map[string]bool{}
	for aid, ref := range st.Objects[blobRefs] {
		a := st.Objects["assets"][aid]
		key := str(ref["key"])
		_, inline := st.cold.raw[aid]
		if a == nil || seen[key] || inline || !validBlobKey.MatchString(key) || ref["backend"] != cfg.BlobID || ref["projectId"] != a["projectId"] || num(ref["size"]) != num(a["size"]) {
			report.Invalid++
		}
		seen[key] = true
	}
	for aid := range st.cold.raw {
		if st.Objects["assets"][aid] == nil {
			report.Invalid++
		}
	}
	for aid, a := range st.Objects["assets"] {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if recordExpired(a) {
			report.Expired++
			continue
		}
		project := str(a["projectId"])
		q := request{s: s, project: project}
		source, e := q.parseSource(a)
		if e != nil || aid != str(a["id"]) || project == "" {
			report.Invalid++
			continue
		}
		r, err := source(ctx)
		if err != nil {
			report.Invalid++
			continue
		}
		h := sha256.New()
		size := int64(num(a["size"]))
		n, readErr := io.Copy(h, io.LimitReader(r, size+1))
		closeErr := r.Close()
		if readErr != nil || closeErr != nil || n != size || hex.EncodeToString(h.Sum(nil)) != str(a["rawHash"]) {
			report.Invalid++
			continue
		}
		report.Verified++
		report.Bytes += n
	}
	if report.Invalid != 0 || report.Pending != 0 {
		return report, errors.New("invalid references or outstanding uploads")
	}
	sum, err := m.databaseDigest(ctx)
	if err != nil {
		return report, errors.New("database fingerprint unavailable")
	}
	report.DatabaseSHA256 = sum
	return report, nil
}

// Hash ordered row digests, including the stored search projections. Only
// bounded hashes cross the database connection regardless of payload size.
func (m *MySQLStore) databaseDigest(ctx context.Context) (string, error) {
	h := sha256.New()
	for _, table := range append([]string{"workbench_state"}, tables...) {
		cols := "kind,key_hash,object_key,project_id,payload"
		order := "kind,key_hash"
		if table == "workbench_state" {
			cols = "revision,payload"
			order = "namespace"
		}
		if table == "wb_event" {
			cols += ",page_key,search_text,event_level,event_module,event_type,log_type,attempt_id"
		}
		var expr []string
		for _, col := range strings.Split(cols, ",") {
			expr = append(expr, "COALESCE(SHA2("+col+",256),'NULL')")
		}
		rows, err := m.lease.QueryContext(ctx, "SELECT SHA2(CONCAT_WS('|',"+strings.Join(expr, ",")+"),256) FROM "+table+" WHERE namespace=? ORDER BY "+order, m.namespace)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(h, table)
		for rows.Next() {
			var digest string
			if err := rows.Scan(&digest); err != nil {
				rows.Close()
				return "", err
			}
			fmt.Fprintln(h, digest)
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	var held int
	if err := m.lease.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)=CONNECTION_ID()", m.lockName).Scan(&held); err != nil || held != 1 {
		return "", errors.New("lost namespace lease")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
