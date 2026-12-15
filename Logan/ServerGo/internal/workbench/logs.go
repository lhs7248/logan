package workbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"logan/servergo/internal/workbench/connectors"
)

const demoContent = `{"time":"2026-10-21T10:00:00Z","level":"info","module":"network","content":"Synthetic request started","requestId":"demo-request"}
{"time":"2026-10-21T10:00:01Z","level":"error","module":"network","content":"Synthetic request timed out","requestId":"demo-request"}
{"level":"warn","content":"Synthetic UI state observation; build unknown"}
`

func (q *request) importFiles() (any, int, *apiError) {
	meta, files := q.batch.meta, q.batch.files
	if batchID := str(meta["clientBatchId"]); batchID != "" {
		for _, batch := range q.list("imports") {
			if batch["actor"] == q.actor.Actor && batch["clientBatchId"] == batchID {
				return nil, 0, fail(409, "BATCH_EXISTS", "This clientBatchId already has a durable import result")
			}
		}
	}
	if str(meta["origin"]) == "demo" && !q.isDemo() {
		return nil, 0, fail(403, "DEMO_PROJECT_REQUIRED", "Demo assets belong only in demo projects")
	}
	var linkedIssue, beforeLink Record
	if iid := str(meta["issueId"]); iid != "" {
		var e *apiError
		linkedIssue, e = q.get("issues", iid)
		if e != nil {
			return nil, 0, e
		}
		if e = confirmAssetContext(linkedIssue, meta, meta); e != nil {
			return nil, 0, e
		}
		if len(assetContextDifferences(linkedIssue, meta)) > 0 && fmt.Sprint(meta["issueRevision"]) != fmt.Sprint(linkedIssue["revision"]) {
			return nil, 0, fail(409, "REVISION_CONFLICT", "Issue changed; review the batch identity differences again")
		}
		beforeLink = clone(linkedIssue)
	}
	assets := []Record{}
	for _, f := range files {
		a, e := q.storeUpload(f, meta)
		if e != nil {
			return nil, 0, e
		}
		assets = append(assets, a)
	}
	if linkedIssue != nil {
		linkedIssue["updatedAt"] = now()
		reason := strings.TrimSpace(str(meta["reason"]))
		if reason == "" {
			reason = "导入日志并关联问题"
		}
		q.history(linkedIssue, beforeLink, "edited", reason)
	}
	batch := q.s.state.add("imports", q.project, Record{"assets": assets, "status": "completed", "actor": q.actor.Actor, "clientBatchId": str(meta["clientBatchId"]), "revision": 1})
	return batch, 201, nil
}
func (q *request) addAsset(name string, b []byte, meta Record) (Record, *apiError) {
	return q.storeUpload(uploadFile{name: name, size: int64(len(b)), hash: digest(b)}, meta)
}
func (q *request) storeUpload(f uploadFile, meta Record) (Record, *apiError) {
	if f.empty {
		return nil, fail(422, "EMPTY_FILE", "Empty files cannot be imported")
	}
	declared := str(meta["declaredFormat"])
	if detected := f.protocol; detected != "" {
		declared = detected
	}
	if declared == "native" && !q.s.cfg.Protocols.NativeReady() {
		return nil, fail(503, "CONNECTOR_UNCONFIGURED", "Native decoder key/IV are not configured")
	}
	if declared == "web" && !q.s.cfg.Protocols.WebReady() {
		return nil, fail(503, "CONNECTOR_UNCONFIGURED", "Web protocol decoder is not configured")
	}
	if declared != "native" && declared != "web" && f.binary {
		return nil, fail(422, "PROTOCOL_UNCONFIGURED", "Only UTF-8 JSON, JSONL and text are supported; native/encrypted/compressed protocol adapters are unconfigured")
	}
	if q.s.rawFull(q.project, f.size) {
		return nil, fail(507, "STORE_CAPACITY", "Raw storage capacity reached")
	}
	origin := str(meta["origin"])
	if origin == "" {
		origin = "import"
	}
	a := q.s.state.add("assets", q.project, Record{"name": f.name, "origin": origin, "declaredFormat": declared, "identitySource": "operator_declared", "platform": str(meta["platform"]), "device": str(meta["device"]), "version": str(meta["version"]), "build": str(meta["build"]), "app": str(meta["app"]), "environment": str(meta["environment"]), "rawHash": f.hash, "size": int(f.size), "expiresAt": time.Now().UTC().Add(q.s.logRetention(q.project)).Format(time.RFC3339Nano), "issueId": str(meta["issueId"]), "revision": 1})
	if f.key != "" {
		q.s.linkBlob(a, f)
	}
	if iid := str(meta["issueId"]); iid != "" {
		i, _ := q.get("issues", iid)
		i["assetIds"] = unique(append(stringsOf(i["assetIds"]), str(a["id"])))
		i["revision"] = num(i["revision"]) + 1
	}
	return a, nil
}
func (q *request) raw(a Record) ([]byte, *apiError) {
	if q.expired(a) {
		return nil, fail(410, "SOURCE_EXPIRED", "Original asset expired; upload a new file")
	}
	if q.s.state.Objects[blobRefs][str(a["id"])] != nil {
		open, e := q.parseSource(a)
		if e != nil {
			return nil, e
		}
		ctx, cancel := q.readContext()
		defer cancel()
		r, err := open(ctx)
		if err != nil {
			return nil, fail(503, "STORE_UNAVAILABLE", "Raw storage unavailable")
		}
		defer r.Close()
		b, err := io.ReadAll(io.LimitReader(r, int64(num(a["size"]))+1))
		if err != nil || digest(b) != a["rawHash"] {
			return nil, fail(503, "STORE_CORRUPT", "Original asset could not be read")
		}
		return b, nil
	}
	raw, problem := q.storedObject("raw", str(a["id"]))
	if problem != nil && problem.status != 404 {
		return nil, problem
	}
	if raw == nil || q.expired(a) {
		return nil, fail(410, "SOURCE_EXPIRED", "Original asset is unavailable")
	}
	b, err := base64.StdEncoding.DecodeString(str(raw["content"]))
	if err != nil {
		return nil, fail(503, "STORE_CORRUPT", "Original asset could not be read")
	}
	return b, nil
}
func (q *request) startParse(a, b Record) (any, int, *apiError) {
	_, err := q.parseSource(a)
	if err != nil {
		return nil, 0, err
	}
	format, mode := str(b["format"]), str(b["mode"])
	if format == "" {
		format = "auto"
	}
	if declared := str(a["declaredFormat"]); declared == "native" || declared == "web" {
		format = declared
	}
	if format == "native" && !q.s.cfg.Protocols.NativeReady() {
		return nil, 0, fail(503, "CONNECTOR_UNCONFIGURED", "Native protocol decoder is not configured")
	}
	if format == "web" && !q.s.cfg.Protocols.WebReady() {
		return nil, 0, fail(503, "CONNECTOR_UNCONFIGURED", "Web protocol decoder is not configured")
	}
	if mode == "" {
		mode = "strict"
	}
	if !contains([]string{"auto", "jsonl", "json", "text", "native", "web"}, format) || !contains([]string{"strict", "skip_invalid_records"}, mode) {
		return nil, 0, fail(422, "PARSER_INVALID", "Choose supported format and strict or skip_invalid_records mode")
	}
	waiting, local, limit := 0, 0, 0
	for _, project := range q.s.cfg.Projects {
		if project.ID == q.project {
			limit = project.MaxQueuedParses
			break
		}
	}
	for _, r := range q.s.state.bucket("parseRuns") {
		if r["status"] == "queued" {
			waiting++
			if r["projectId"] == q.project {
				local++
			}
		}
	}
	if waiting >= q.s.cfg.ParseQueueSize || (limit > 0 && local >= limit) {
		return nil, 0, fail(429, "PARSE_CAPACITY", "Parse queue is full; retry later")
	}
	run := q.s.state.add("parseRuns", q.project, Record{"assetId": a["id"], "status": "queued", "format": format, "mode": mode, "parserVersion": "workbench-1", "eventCount": 0, "errorCount": 0, "errors": []Record{}, "expiresAt": a["expiresAt"], "revision": 1})
	q.afterCommit = append(q.afterCommit, q.s.wakeParse)
	return run, 201, nil
}
func (s *Server) persistJob(fn func()) bool { return s.persistJobForRun("", fn) }
func (s *Server) persistJobForRun(target string, fn func()) bool {
	s.epoch++
	var before *State
	if s.state.cold == nil {
		before = clone(s.state)
	}
	fn()
	if s.overCapacity() {
		if stage := s.state.pending; stage != nil && stage.tx != nil {
			stage.tx.Rollback()
		}
		s.rollbackChange(before)
		if s.unhealthy != nil {
			return false
		}
		for _, kind := range []string{"parseRuns", "turns"} {
			for _, r := range s.state.bucket(kind) {
				if target != "" && (kind != "parseRuns" || r["id"] != target) {
					continue
				}
				if r["status"] == "running" || r["status"] == "queued" {
					if kind == "parseRuns" {
						clearParseLease(r)
						r["finishedAt"] = now()
						r["revision"] = num(r["revision"]) + 1
					}
					r["status"] = "failed"
					r["error"] = Record{"code": "STORE_CAPACITY", "message": "Cumulative state capacity reached; no partial output was published"}
					if c := s.cancels[str(r["id"])]; c != nil {
						c()
					}
				}
			}
		}
		if err := s.store.Save(s.state); err != nil {
			s.unhealthy = err
		}
		return false
	}
	if err := s.store.Save(s.state); err != nil {
		s.rollbackChange(before)
		s.unhealthy = err
		return false
	}
	return true
}

// executeParse enters with the writer lock held and returns unlocked.
func (s *Server) executeParse(r Record) {
	rid, project := str(r["id"]), str(r["projectId"])
	a := s.state.Objects["assets"][str(r["assetId"])]
	q := request{s: s, project: project}
	source, problem := q.parseSource(a)
	if problem != nil || recordExpired(r) || num(r["attempt"]) >= maxParseAttempts {
		reason := "SOURCE_EXPIRED"
		if problem != nil {
			reason = problem.code
		} else if !recordExpired(r) {
			reason = "RETRY_EXHAUSTED"
		}
		s.persistJobForRun(rid, func() { failParse(r, reason) })
		s.mu.Unlock()
		return
	}
	expected := str(a["rawHash"])
	format, mode, expiry := str(r["format"]), str(r["mode"]), r["expiresAt"]
	lease := id()
	deadline := time.Now().Add(s.cfg.ParseTimeout + publishTimeout)
	if !s.persistJobForRun(rid, func() {
		delete(r, "retryAt")
		r["status"] = "running"
		r["startedAt"] = now()
		r["attempt"] = num(r["attempt"]) + 1
		r["leaseId"] = lease
		r["leaseUntil"] = deadline.UTC().Format(time.RFC3339Nano)
		r["revision"] = num(r["revision"]) + 1
	}) {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, s.cfg.ParseTimeout)
	defer cancel()
	s.cancels[rid] = cancel
	cold := s.state.cold != nil
	s.mu.Unlock()
	var events []Record
	var stage *eventStage
	var err error
	if cold {
		stage, err = newEventStage(project, s.cfg.MaxEventBytes)
		if stage != nil {
			defer stage.file.Close()
		}
	}
	result := parseResult{bad: []Record{}}
	if err != nil {
		result.fatal = "STAGING_FAILED"
	} else {
		input, openErr := source(ctx)
		if openErr != nil {
			result.fatal = "SOURCE_READ_FAILED"
		} else {
			hash := sha256.New()
			tracked := &parseInput{read: input.Read}
			result = parseReader(ctx, io.TeeReader(tracked, hash), format, rid, project, s.cfg.MaxEvents, s.cfg.Protocols, func(ev Record) error {
				ev["expiresAt"] = expiry
				if stage != nil {
					return stage.add(ev)
				}
				events = append(events, ev)
				return nil
			})
			input.Close()
			if tracked.err != nil {
				result.fatal = "SOURCE_READ_FAILED"
			}
			if result.fatal == "" && hex.EncodeToString(hash.Sum(nil)) != expected {
				result.fatal = "SOURCE_CORRUPT"
			}
		}
	}
	fatal, diagnostics := result.fatal, result.bad
	s.lockWriter()
	defer s.mu.Unlock()
	delete(s.cancels, rid)
	r = s.state.bucket("parseRuns")[rid]
	if s.closed || s.unhealthy != nil || r["status"] != "running" || r["leaseId"] != lease {
		return
	}
	if ctx.Err() != nil {
		fatal = "PARSE_TIMEOUT"
	}
	if fatal == "" && result.count > 0 && (mode != "strict" || result.errors == 0) {
		var size int64
		if stage != nil {
			size = stage.size
		} else {
			for _, ev := range events {
				size += eventSize(ev)
			}
		}
		if s.eventsFull(project, size) {
			fatal = "STORE_CAPACITY"
		}
	}
	if stage != nil && fatal == "" && result.count > 0 && (mode != "strict" || result.errors == 0) && !recordExpired(r) {
		publishBy := time.Now().Add(publishTimeout)
		if deadline.Before(publishBy) {
			publishBy = deadline
		}
		txCtx, stop := context.WithDeadline(s.ctx, publishBy)
		defer stop()
		if err := s.loadStage(txCtx, stage); err != nil {
			fatal = "STAGING_FAILED"
		} else {
			defer stage.tx.Rollback()
		}
	}
	if s.closed || s.unhealthy != nil || r["status"] != "running" || r["leaseId"] != lease {
		return
	}
	if !time.Now().Before(deadline) {
		fatal = "PARSE_TIMEOUT"
	}
	expired := recordExpired(r) || recordExpired(s.state.Objects["assets"][str(r["assetId"])])
	if expired || fatal != "" {
		if stage != nil && stage.tx != nil {
			stage.tx.Rollback()
		}
	}
	s.persistJobForRun(rid, func() {
		clearParseLease(r)
		if expired {
			failParse(r, "SOURCE_EXPIRED")
			return
		}
		if fatal == "SOURCE_READ_FAILED" || fatal == "STAGING_FAILED" || fatal == "PARSE_TIMEOUT" {
			r["lastFailure"] = fatal
			if attempt := num(r["attempt"]); attempt < maxParseAttempts {
				r["retryAt"] = time.Now().Add(time.Second << (attempt - 1)).UTC().Format(time.RFC3339Nano)
				r["status"] = "queued"
				r["revision"] = num(r["revision"]) + 1
				return
			}
		}
		status := "succeeded"
		if fatal != "" || (result.errors > 0 && mode == "strict") || result.count == 0 {
			status = "failed"
			if fatal == "" && result.count == 0 {
				fatal = "EMPTY_RECORDS"
			}
			code := "PARSE_FAILED"
			if fatal == "STORE_CAPACITY" {
				code = fatal
			}
			r["error"] = Record{"code": code, "message": fatal}
		} else if result.errors > 0 {
			status = "partial"
		}
		if status == "succeeded" || status == "partial" {
			bucket := s.state.bucket("events")
			for _, ev := range events {
				bucket[str(ev["id"])] = ev
			}
			s.state.pending = stage
			r["eventCount"] = result.count
		}
		r["status"] = status
		r["errorCount"] = result.errors
		if result.errors > 100 {
			r["errorsTruncated"] = true
		}
		r["errors"] = diagnostics
		r["finishedAt"] = now()
		r["revision"] = num(r["revision"]) + 1
		s.state.add("notifications", project, Record{"kind": "parse", "targetId": rid, "message": "Parsing " + status, "read": false, "revision": 1})
	})
}

type parseResult struct {
	count, errors int
	bad           []Record
	fatal         string
}

func (p *parseResult) reject(line int, msg string) {
	p.errors++
	if len(p.bad) < 100 {
		p.bad = append(p.bad, Record{"line": line, "message": msg})
	}
}
func parseReader(ctx context.Context, src io.Reader, format, rid, project string, max int, protocols *connectors.Protocols, emit func(Record) error) parseResult {
	p := parseResult{bad: []Record{}}
	fail := func(reason string) parseResult { p.fatal = reason; return p }
	reader := bufio.NewReader(src)
	if format != "native" && format != "web" {
		if prefix, _ := reader.Peek(3); bytes.Equal(prefix, []byte{0xef, 0xbb, 0xbf}) {
			reader.Discard(3)
		}
	}
	leadingLines := 0
	if format == "auto" {
		format = "text"
		// Only the current line needs replay. Blank lines still count for JSONL/text.
		longLine := false
		var prefix bytes.Buffer
		for {
			r, _, err := reader.ReadRune()
			if err == io.EOF {
				break
			}
			if err != nil {
				return fail("SOURCE_READ_FAILED")
			}
			if !unicode.IsSpace(r) {
				reader.UnreadRune()
				if r == '[' {
					format = "json"
				} else if r == '{' {
					format = "jsonl"
				}
				break
			}
			if r == '\n' {
				leadingLines++
				prefix.Reset()
				continue
			}
			if prefix.Len() < 1<<20 {
				prefix.WriteRune(r)
			}
			if prefix.Len() >= 1<<20 {
				longLine = true
			}
		}
		if format != "json" {
			if longLine {
				return fail("LINE_LIMIT_EXCEEDED")
			}
			if leadingLines > max {
				return fail("EVENT_LIMIT_EXCEEDED")
			}
			reader = bufio.NewReader(io.MultiReader(&prefix, reader))
		}
	}
	add := func(line int, value any) {
		m := record(value)
		if len(m) == 0 {
			p.reject(line, "Record must be a nonempty object")
			return
		}
		content := str(m["content"])
		if content == "" {
			content = str(m["message"])
		}
		if content == "" {
			b, _ := json.Marshal(m)
			content = string(b)
		}
		timestamp := str(m["time"])
		if timestamp == "" {
			timestamp = str(m["timestamp"])
		}
		normalized := ""
		if parsed, err := time.Parse(time.RFC3339Nano, timestamp); err == nil {
			normalized = parsed.UTC().Format(time.RFC3339Nano)
		}
		ev := Record{"id": rid + "-" + strconv.Itoa(line), "projectId": project, "runId": rid, "line": line, "time": normalized, "rawTime": timestamp, "level": strings.ToLower(str(m["level"])), "module": str(m["module"]), "content": content, "fields": m, "requestId": str(m["requestId"]), "file": str(m["file"]), "sourceLine": num(m["sourceLine"]), "type": m["type"], "logType": m["logType"]}
		normalizePageDiagnostic(ev)

		if err := emit(ev); err != nil {
			p.fatal = "STAGING_FAILED"
			if err == stageFull {
				p.fatal = "STORE_CAPACITY"
			}
			return
		}
		p.count++
	}
	if format == "native" || format == "web" {
		err := protocols.StreamReader(ctx, format, reader, func(v connectors.ProtocolEvent) error {
			if v.Line > max {
				p.fatal = "EVENT_LIMIT_EXCEEDED"
				return connectors.ErrLimitExceeded
			}
			timestamp := ""
			if v.LogTime > 0 {
				t := time.Unix(v.LogTime, 0)
				if v.LogTime > 100000000000 {
					t = time.UnixMilli(v.LogTime)
				}
				timestamp = t.UTC().Format(time.RFC3339Nano)
			}
			add(v.Line, Record{"content": v.Content, "logType": float64(v.LogType), "type": float64(v.LogType), "time": timestamp, "envelopeTime": float64(v.LogTime), "originalLine": float64(v.Line)})
			if p.fatal != "" {
				return connectors.ErrUnavailable
			}
			return nil
		})
		if err != nil && p.fatal == "" {
			return fail("PROTOCOL_DECODE_FAILED")
		}
		return p
	}
	if format == "json" {
		dec := json.NewDecoder(reader)
		token, err := dec.Token()
		if err != nil || token != json.Delim('[') {
			return fail("INVALID_JSON_ARRAY")
		}
		for line := 1; dec.More(); line++ {
			if ctx.Err() != nil {
				return fail("CANCELED")
			}
			if line > max {
				return fail("EVENT_LIMIT_EXCEEDED")
			}
			var v any
			if dec.Decode(&v) != nil {
				return fail("INVALID_JSON_ARRAY")
			}
			add(line, v)
			if p.fatal != "" {
				return p
			}
		}
		if token, err = dec.Token(); err != nil || token != json.Delim(']') || !jsonEnd(dec) {
			return fail("INVALID_JSON_ARRAY")
		}
	} else {
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		line := leadingLines
		for scanner.Scan() {
			line++
			if ctx.Err() != nil {
				return fail("CANCELED")
			}
			if line > max {
				return fail("EVENT_LIMIT_EXCEEDED")
			}
			txt := scanner.Text()
			if strings.TrimSpace(txt) == "" {
				continue
			}
			if format == "text" {
				add(line, Record{"content": txt})
			} else {
				var m map[string]any
				if err := json.Unmarshal([]byte(txt), &m); err != nil || m == nil {
					p.reject(line, "Invalid JSON object")
				} else {
					add(line, m)
				}
			}
			if p.fatal != "" {
				return p
			}
		}
		if scanner.Err() != nil {
			if scanner.Err() != bufio.ErrTooLong {
				return fail("SOURCE_READ_FAILED")
			}
			return fail("LINE_LIMIT_EXCEEDED")
		}
	}
	return p
}
func (q *request) eventFilter(run Record, values url.Values) (eventFilter, *apiError) {
	if q.expired(run) {
		return eventFilter{}, fail(410, "SOURCE_EXPIRED", "Parsed events expired")
	}
	normalized := url.Values{}
	for _, key := range []string{"query", "level", "module", "type", "unknownTime", "start", "end", "pageAttemptId"} {
		if v := values.Get(key); v != "" {
			normalized.Set(key, v)
		}
	}
	filterHash := digest([]byte(str(run["id"]) + "?" + normalized.Encode()))
	var start, end time.Time
	var err error
	if v := values.Get("start"); v != "" {
		start, err = time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return eventFilter{}, fail(422, "TIME_INVALID", "Start must be ISO timestamp")
		}
	}
	if v := values.Get("end"); v != "" {
		end, err = time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return eventFilter{}, fail(422, "TIME_INVALID", "End must be ISO timestamp")
		}
	}
	return eventFilter{
		project: q.project, run: str(run["id"]), values: normalized, hash: filterHash,
		start: start, end: end, eventCount: num(run["eventCount"]),
		published: run["status"] == "succeeded" || run["status"] == "partial",
	}, nil
}

func (q *request) filtered(run Record, values url.Values) ([]Record, string, *apiError) {
	f, e := q.eventFilter(run, values)
	if e != nil {
		return nil, "", e
	}

	if m, ok := q.s.store.(*MySQLStore); ok {
		ctx, cancel := q.readContext()
		defer cancel()
		where, args := f.condition(m.namespace)
		events, err := m.queryEvents(ctx, "SELECT payload FROM wb_event FORCE INDEX (event_page) WHERE "+where+" ORDER BY page_key", args...)
		if err != nil {
			return nil, "", fail(503, "STORE_UNAVAILABLE", "Event query unavailable")
		}
		if q.expired(run) {
			return nil, "", fail(410, "SOURCE_EXPIRED", "Parsed events expired")
		}
		return events, f.hash, nil
	}
	return f.selectEvents(q.s.state.bucket("events")), f.hash, nil
}

func (f eventFilter) selectEvents(events map[string]Record) []Record {
	out := f.orderedRefs(events)
	for i, e := range out {
		out[i] = clone(e)
	}
	return out
}
func (f eventFilter) orderedRefs(events map[string]Record) []Record {
	values, start, end := f.values, f.start, f.end
	out := []Record{}
	for _, ev := range events {
		if ev["projectId"] != f.project || ev["runId"] != f.run {
			continue
		}
		if v := values.Get("pageAttemptId"); v != "" && (str(ev["pageAttemptId"]) != v || str(ev["schema"]) != "xlb.page-diagnostic") {
			continue
		}
		if v := values.Get("query"); v != "" && !strings.Contains(strings.ToLower(str(ev["content"])), strings.ToLower(v)) {
			continue
		}
		if v := values.Get("level"); v != "" && !strings.EqualFold(v, str(ev["level"])) {
			continue
		}
		if v := values.Get("module"); v != "" && v != str(ev["module"]) {
			continue
		}
		if v := values.Get("type"); v != "" && v != fmt.Sprint(ev["type"]) && v != fmt.Sprint(ev["logType"]) {
			continue
		}
		if values.Get("unknownTime") == "only" && str(ev["time"]) != "" {
			continue
		}
		if values.Get("unknownTime") == "exclude" && str(ev["time"]) == "" {
			continue
		}
		t, te := time.Parse(time.RFC3339Nano, str(ev["time"]))
		if (!start.IsZero() || !end.IsZero()) && (te != nil || (!start.IsZero() && t.Before(start)) || (!end.IsZero() && t.After(end))) {
			continue
		}
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := str(out[i]["time"]), str(out[j]["time"])
		if a == b {
			if left, right := num(out[i]["line"]), num(out[j]["line"]); left != right {
				return left < right
			}
			return str(out[i]["id"]) < str(out[j]["id"])
		}
		if a == "" {
			return false
		}
		if b == "" {
			return true
		}
		ta, ea := time.Parse(time.RFC3339Nano, a)
		tb, eb := time.Parse(time.RFC3339Nano, b)
		if ea == nil && eb == nil {
			return ta.Before(tb)
		}
		return a < b
	})
	return out
}

// MySQL owns a snapshot. File reads use the shared maps under the server lock.
func (q *request) readRepository(f eventFilter, read func(context.Context, eventRepository) error) *apiError {
	ctx, cancel := q.readContext()
	defer cancel()
	var err error
	if repo, ok := q.s.store.(eventRepository); ok {
		q.s.mu.Unlock()
		func() {
			defer q.s.mu.Lock()
			err = read(ctx, repo)
		}()
		if q.s.closed || q.s.unhealthy != nil {
			return fail(503, "STORE_UNAVAILABLE", "Storage unavailable")
		}
		current, problem := q.get("parseRuns", f.run)
		if problem != nil {
			return problem
		}
		if q.expired(current) {
			return fail(410, "SOURCE_EXPIRED", "Parsed events expired")
		}
	} else {
		err = read(ctx, memoryEvents{events: q.s.state.bucket("events")})
	}
	if err == badCursor {
		return fail(422, "CURSOR_INVALID", "Cursor does not match this result")
	}
	if err != nil {
		return fail(503, "STORE_UNAVAILABLE", "Event query unavailable")
	}
	return nil
}

func (q *request) eventPage(run Record, values url.Values) (any, int, *apiError) {
	f, e := q.eventFilter(run, values)
	if e != nil {
		return nil, 0, e
	}
	limit, _ := strconv.Atoi(values.Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	var page eventPage
	e = q.readRepository(f, func(ctx context.Context, repo eventRepository) error {
		var err error
		page, err = repo.page(ctx, f, values.Get("cursor"), limit)
		return err
	})
	if e != nil {
		return nil, 0, e
	}
	return Record{"events": page.events, "total": page.total, "nextCursor": page.next, "filterHash": f.hash, "runId": f.run, "truncated": page.next != ""}, 200, nil
}
func (q *request) readEvents(run Record, mode string) (any, int, *apiError) {
	values := q.r.URL.Query()
	if mode == "page-attempts" {
		values.Del("pageAttemptId")
	}
	if mode == "events" {
		return q.eventPage(run, values)
	}
	if m, ok := q.s.store.(*MySQLStore); ok && (mode == "histogram" || mode == "page-attempts") {
		f, e := q.eventFilter(run, values)
		if e != nil {
			return nil, 0, e
		}
		var result Record
		e = q.readRepository(f, func(ctx context.Context, _ eventRepository) error {
			var err error
			result, err = m.statistics(ctx, f, mode == "page-attempts", values.Get("bins") == "24")
			return err
		})
		if e != nil {
			return nil, 0, e
		}
		return result, 200, nil
	}
	events, hash, e := q.filtered(run, values)
	if e != nil {
		return nil, 0, e
	}
	if mode == "page-attempts" {
		// Filters affect matches, never the complete attempt outcome.
		complete, _, err := q.filtered(run, url.Values{})
		if err != nil {
			return nil, 0, err
		}
		matches := map[string]int{}
		for _, event := range events {
			matches[str(event["pageAttemptId"])]++
		}
		attempts := attemptSummaries(complete)
		for _, attempt := range attempts {
			attempt["matchingEventCount"] = matches[str(attempt["pageAttemptId"])]
		}
		return Record{"attempts": attempts, "summaryScope": "entire_run", "filterHash": hash, "runId": run["id"], "total": len(events)}, 200, nil
	}
	if mode == "histogram" {
		if q.r.URL.Query().Get("bins") == "24" {
			return q.adaptiveHistogram(run, events, hash), 200, nil
		}
		counts := map[string]int{}
		unknown := 0
		for _, ev := range events {
			if str(ev["time"]) == "" {
				unknown++
				continue
			}
			t, _ := time.Parse(time.RFC3339Nano, str(ev["time"]))
			counts[t.Truncate(time.Minute).Format(time.RFC3339)]++
		}
		keys := []string{}
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buckets := []Record{}
		for _, k := range keys {
			buckets = append(buckets, Record{"time": k, "count": counts[k]})
		}
		return Record{"buckets": buckets, "unknownTime": unknown, "total": len(events), "filterHash": hash, "runId": run["id"]}, 200, nil
	}
	return nil, 0, fail(404, "NOT_FOUND", "Unknown event view")
}
func (q *request) contextEvents(event Record) (any, int, *apiError) {
	run, err := q.get("parseRuns", str(event["runId"]))
	if err != nil {
		return nil, 0, err
	}
	f, e := q.eventFilter(run, url.Values{})
	if e != nil {
		return nil, 0, e
	}
	line, eventID := num(event["line"]), str(event["id"])
	var result []Record
	e = q.readRepository(f, func(ctx context.Context, repo eventRepository) error {
		var err error
		result, err = repo.near(ctx, f, line)
		return err
	})
	if e != nil {
		return nil, 0, e
	}
	return Record{"events": result, "eventId": eventID, "radius": contextRadius}, 200, nil
}
func (q *request) related(event Record) (any, int, *apiError) {
	if q.expired(event) {
		return nil, 0, fail(410, "SOURCE_EXPIRED", "Event expired")
	}
	result := []Record{}
	requestID := str(event["requestId"])
	if m, ok := q.s.store.(*MySQLStore); ok && requestID != "" {
		ctx, cancel := q.readContext()
		defer cancel()
		var err error
		result, err = m.queryEvents(ctx, `SELECT payload FROM wb_event FORCE INDEX (event_page)
 WHERE namespace=? AND project_id=? AND run_id=? AND object_key<>?
 AND CAST(JSON_UNQUOTE(JSON_EXTRACT(CONVERT(payload USING utf8mb4), '$.requestId')) AS BINARY)=?
 ORDER BY page_key LIMIT 100`, m.namespace, q.project, event["runId"], event["id"], requestID)
		if err != nil {
			return nil, 0, fail(503, "STORE_UNAVAILABLE", "Event query unavailable")
		}
		if q.expired(event) {
			return nil, 0, fail(410, "SOURCE_EXPIRED", "Event expired")
		}
	} else if requestID != "" {
		for _, ev := range q.s.state.bucket("events") {
			if ev["projectId"] == q.project && ev["runId"] == event["runId"] && ev["requestId"] == requestID && ev["id"] != event["id"] {
				result = append(result, clone(ev))
				if len(result) >= 100 {
					break
				}
			}
		}
	}
	return Record{"events": result, "identityGaps": []string{"Request ID is a candidate correlation; application, environment, device/session, build and time boundaries require verification"}, "candidateOnly": true, "truncated": len(result) >= 100}, 200, nil
}
func (q *request) export(b Record) (any, int, *apiError) {
	if e := q.permission("export"); e != nil {
		return nil, 0, e
	}
	if str(b["kind"]) == "raw" {
		if e := q.permission("raw"); e != nil {
			return nil, 0, e
		}
		asset, e := q.get("assets", str(b["assetId"]))
		if e != nil {
			return nil, 0, e
		}
		if _, e = q.parseSource(asset); e != nil {
			return nil, 0, e
		}
		exp := q.s.state.add("exports", q.project, Record{"kind": "raw", "assetId": asset["id"], "expiresAt": asset["expiresAt"], "filename": asset["name"]})
		return Record{"id": exp["id"], "expiresAt": exp["expiresAt"]}, 201, nil
	}
	var out any
	expiry := time.Now().UTC().Add(q.s.cfg.Retention).Format(time.RFC3339Nano)
	if str(b["kind"]) == "events" {
		run, e := q.get("parseRuns", str(b["runId"]))
		if e != nil {
			return nil, 0, e
		}
		v := url.Values{}
		for _, k := range []string{"query", "level", "module", "type", "unknownTime", "start", "end", "pageAttemptId"} {
			v.Set(k, str(b[k]))
		}
		return q.createEventExport(run, v)
	} else if str(b["kind"]) == "investigation" || str(b["kind"]) == "issue" {
		issue, e := q.get("issues", str(b["issueId"]))
		if e != nil {
			return nil, 0, e
		}
		out = Record{"issue": issue, "evidence": q.forIssue("evidence", str(issue["id"])), "turns": q.forIssue("turns", str(issue["id"])), "verifications": q.forIssue("verifications", str(issue["id"])), "updates": q.forIssue("updates", str(issue["id"]))}
	} else {
		return nil, 0, fail(422, "EXPORT_KIND", "Choose raw, events or investigation")
	}
	_ = q.redact(out)
	exp := q.s.state.add("exports", q.project, Record{"payload": out, "expiresAt": expiry, "kind": b["kind"]})
	return Record{"id": exp["id"], "expiresAt": expiry}, 201, nil
}

func jsonEnd(dec *json.Decoder) bool { _, err := dec.Token(); return err == io.EOF }
