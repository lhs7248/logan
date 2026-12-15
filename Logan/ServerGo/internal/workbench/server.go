package workbench

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"logan/servergo/internal/workbench/connectors"
)

const Base = "/logan-web/api/workbench/v1"

type Project struct {
	MaxQueuedParses int   `json:"maxQueuedParses,omitempty"`
	RetentionDays   int   `json:"retentionDays,omitempty"`
	MaxRawBytes     int64 `json:"maxRawBytes,omitempty"`
	MaxEventBytes   int64 `json:"maxEventBytes,omitempty"`

	ID           string `json:"id"`
	Name         string `json:"name"`
	Demo         bool   `json:"demo"`
	ModelEnabled bool   `json:"modelEnabled"`
}
type Token struct {
	Token       string            `json:"token"`
	Actor       string            `json:"actor"`
	Projects    map[string]string `json:"projects"`
	Permissions []string          `json:"permissions"`
}
type Config struct {
	MaxRawBytes      int64 `json:"maxRawBytes,omitempty"`
	MaxEventBytes    int64 `json:"maxEventBytes,omitempty"`
	MaxMetadataBytes int64 `json:"maxMetadataBytes"`

	ParseTimeout   time.Duration `json:"-"`
	ParseQueueSize int           `json:"parseQueueSize"`
	Blobs          BlobStore     `json:"-"`
	BlobID         string        `json:"-"`
	SDKClients     []SDKClient   `json:"sdkClients"`
	MaxSDKBytes    int64         `json:"maxSDKBytes"`
	Dir            string
	Store          Persistence
	Projects       []Project `json:"projects"`
	Tokens         []Token   `json:"tokens"`
	Push           *connectors.Push
	Source         *connectors.Source
	Model          *connectors.Model
	Protocols      *connectors.Protocols
	Legacy         *connectors.Legacy
	MaxFileBytes   int64
	MaxBatchBytes  int64
	MaxEvents      int
	MaxStateBytes  int64
	Retention      time.Duration
}
type Server struct {
	parseWake   chan struct{}
	activeBlobs map[string]bool
	reapMu      sync.Mutex
	publishing  chan struct{}
	mu          sync.Mutex
	cfg         Config
	state       *State
	store       Persistence
	ctx         context.Context
	cancel      context.CancelFunc
	jobs        sync.WaitGroup
	cancels     map[string]context.CancelFunc
	uploadSlots chan struct{}
	pushSlots   chan struct{}
	closed      bool
	unhealthy   error
	epoch       uint64
}
type apiError struct {
	code, message string
	status        int
}

func fail(status int, code, message string) *apiError { return &apiError{code, message, status} }
func Open(cfg Config) (*Server, error) {
	if err := ValidateSDKConfig(cfg); err != nil {
		return nil, err
	}
	if cfg.ParseTimeout <= 0 {
		cfg.ParseTimeout = 30 * time.Second
	}
	if cfg.ParseQueueSize <= 0 {
		cfg.ParseQueueSize = 2
	}
	if cfg.MaxSDKBytes == 0 {
		cfg.MaxSDKBytes = 32 << 20
	}
	if cfg.MaxFileBytes == 0 {
		cfg.MaxFileBytes = 8 << 20
	}
	if cfg.MaxBatchBytes == 0 {
		cfg.MaxBatchBytes = 16 << 20
	}
	if cfg.MaxEvents == 0 {
		cfg.MaxEvents = 100000
	}
	if min(cfg.MaxStateBytes, cfg.MaxRawBytes, cfg.MaxEventBytes, cfg.MaxMetadataBytes) < 0 {
		return nil, errors.New("negative storage limit")
	}
	for _, p := range cfg.Projects {
		if p.MaxQueuedParses < 0 {
			return nil, errors.New("invalid project maxQueuedParses")
		}
		if p.RetentionDays < 0 || p.RetentionDays > int((1<<63-1)/(24*time.Hour)) {
			return nil, errors.New("invalid project retentionDays")
		}
		if min(p.MaxRawBytes, p.MaxEventBytes) < 0 {
			return nil, errors.New("negative project storage limit")
		}
	}
	if cfg.MaxRawBytes == 0 {
		cfg.MaxRawBytes = 256 << 20
	}
	if cfg.MaxEventBytes == 0 {
		cfg.MaxEventBytes = 128 << 20
	}
	if cfg.MaxMetadataBytes == 0 {
		cfg.MaxMetadataBytes = 128 << 20
	}
	if cfg.Retention == 0 {
		cfg.Retention = 7 * 24 * time.Hour
	}
	var err error
	if cfg.Store == nil {
		cfg.Store, err = NewFileStore(cfg.Dir)
		if err != nil {
			return nil, err
		}
	}
	if cfg.Blobs == nil && cfg.Dir != "" {
		cfg.Blobs, err = newLocalBlobs(cfg.Dir)
		if err != nil {
			cfg.Store.Close()
			return nil, err
		}
		cfg.BlobID = "local"
	}
	if cfg.Blobs != nil && cfg.BlobID == "" {
		cfg.Store.Close()
		return nil, errors.New("raw backend identity required")
	}
	var state *State
	if store, ok := cfg.Store.(*MySQLStore); ok {
		state, err = store.LoadRuntime()
	} else {
		state, err = cfg.Store.Load()
	}
	if err != nil {
		cfg.Store.Close()
		return nil, err
	}
	for _, kind := range []string{blobRefs, blobPending} {
		for _, ref := range state.Objects[kind] {
			if cfg.Blobs == nil || ref["backend"] != cfg.BlobID {
				cfg.Store.Close()
				return nil, errors.New("raw storage backend mismatch")
			}
		}
	}
	if cfg.Source == nil {
		cfg.Source, err = connectors.NewSource(connectors.SourceConfig{})
		if err != nil {
			return nil, err
		}
	}
	if cfg.Model == nil {
		cfg.Model, err = connectors.NewModel(connectors.ModelConfig{})
		if err != nil {
			return nil, err
		}
	}
	if cfg.Protocols == nil {
		cfg.Protocols, err = connectors.NewProtocols(connectors.ProtocolConfig{})
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{activeBlobs: map[string]bool{}, cfg: cfg, state: state, store: cfg.Store, ctx: ctx, cancel: cancel, cancels: map[string]context.CancelFunc{}, uploadSlots: make(chan struct{}, 2), pushSlots: make(chan struct{}, 2)}
	s.recoverParses()
	// Model calls can have external side effects. Never replay them automatically.
	for _, r := range s.state.bucket("turns") {
		if r["status"] == "queued" || r["status"] == "running" {
			r["status"] = "interrupted"
			r["error"] = Record{"code": "PROCESS_INTERRUPTED", "message": "Server stopped before this attempt completed"}
		}
	}
	s.recoverPush()
	s.purgeExpired()
	if len(state.Objects) > 0 {
		if err = s.store.Save(s.state); err != nil {
			cancel()
			cfg.Store.Close()
			return nil, err
		}
	}
	s.reapBlobs()
	s.startParseQueue()
	s.startReaper()
	s.startEventCleanup()
	s.startPushSweeper()
	return s, nil
}
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	s.jobs.Wait()
	if c, ok := s.cfg.Blobs.(interface{ Close() }); ok {
		c.Close()
	}
	return s.store.Close()
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	trace := id()
	w.Header().Set("X-Trace-ID", trace)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.Path == connectors.PushCallbackPath {
		s.servePushEvent(w, r, trace)
		return
	}
	if r.URL.Path == SDKNativePath || r.URL.Path == SDKWebPath {
		s.serveSDK(w, r, trace)
		return
	}
	var principal *Token
	supplied := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if supplied != "" && supplied != r.Header.Get("Authorization") {
		for i := range s.cfg.Tokens {
			if subtle.ConstantTimeCompare([]byte(supplied), []byte(s.cfg.Tokens[i].Token)) == 1 {
				principal = &s.cfg.Tokens[i]
				break
			}
		}
	}
	if principal == nil {
		writeError(w, trace, fail(401, "UNAUTHENTICATED", "A configured API token is required"))
		return
	}
	project := r.Header.Get("X-Project-ID")
	if project == "" && r.URL.Path == Base+"/session" {
		for _, p := range s.cfg.Projects {
			if principal.Projects[p.ID] != "" {
				project = p.ID
				break
			}
		}
	}
	role := principal.Projects[project]
	if role == "" {
		writeError(w, trace, fail(403, "PROJECT_FORBIDDEN", "Project access denied"))
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" && role == "viewer" {
		writeError(w, trace, fail(403, "ROLE_FORBIDDEN", "Investigator role is required"))
		return
	}
	if r.Method == "POST" && r.URL.Path == Base+"/imports" {
		select {
		case s.uploadSlots <- struct{}{}:
			defer func() { <-s.uploadSlots }()
		default:
			writeError(w, trace, fail(429, "IMPORT_CAPACITY", "Two imports are active; retry after one completes"))
			return
		}
	}
	var batch *importBatch
	var body []byte
	var err error
	if r.Method == "POST" && r.URL.Path == Base+"/imports" {
		var problem *apiError
		batch, problem = s.readImport(r)
		if problem != nil {
			writeError(w, trace, problem)
			return
		}
		defer batch.close()
	} else if r.Body != nil {
		body, err = io.ReadAll(io.LimitReader(r.Body, 32<<20+1))
		if err != nil || len(body) > 32<<20 {
			writeError(w, trace, fail(413, "BODY_TOO_LARGE", "Request exceeds 32 MiB"))
			return
		}
	}
	if !strings.HasPrefix(r.URL.Path, Base+"/") {
		writeError(w, trace, fail(404, "NOT_FOUND", "Unknown workbench route"))
		return
	}
	mutation := r.Method != "GET" && r.Method != "HEAD"
	key := strings.ToLower(r.Header.Get("Idempotency-Key"))
	if mutation {
		if problem := keyProblem(key); problem != nil {
			writeError(w, trace, problem)
			return
		}
	}
	receiptKey := project + "\x00" + principal.Actor + "\x00" + r.Method + "\x00" + r.URL.Path + "\x00" + key
	if batch != nil {
		finish, problem := s.stageBlobs(r.Context(), project, batch.files, func() bool { _, ok := s.state.Idempotency[receiptKey]; return ok })
		if problem != nil {
			writeError(w, trace, problem)
			return
		}
		defer finish()
	}
	if mutation {
		s.lockWriter()
	} else {
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	if s.closed || s.unhealthy != nil {
		writeError(w, trace, fail(503, "STORE_UNAVAILABLE", "Persistent store is unavailable"))
		return
	}
	var normalized []byte
	if batch != nil {
		normalized = batch.normalized
	} else {
		normalized = normalizedBody(r.Header.Get("Content-Type"), body)
	}
	hash := digest(append([]byte(r.Header.Get("If-Match")+"\x00"), normalized...))
	q := request{batch: batch, s: s, r: r, project: project, role: role, actor: principal, body: body, trace: trace}
	if mutation {
		if prev, ok := s.state.Idempotency[receiptKey]; ok {
			if prev.Hash != hash {
				writeError(w, trace, fail(409, "IDEMPOTENCY_CONFLICT", "This key was used with different input"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(prev.Status)
			var replay Record
			_ = json.Unmarshal(prev.Body, &replay)
			replay["data"] = q.redact(replay["data"])
			replayBody, _ := json.Marshal(replay)
			_, _ = w.Write(replayBody)
			return
		}
	}
	if batch != nil && batch.files[0].key == "" {
		writeError(w, trace, fail(409, "RETRY_REQUIRED", "Receipt changed during retry"))
		return
	}
	before := s.state
	if mutation {
		before = s.beginChange()
		s.purgeExpired()
	}
	value, status, ae := q.route()
	if ae != nil {
		if mutation && !q.staleExternal {
			s.rollbackChange(before)
		}
		writeError(w, trace, ae)
		return
	}
	if q.eventExport != nil {
		s.mu.Unlock()
		defer s.mu.Lock()
		q.sendEventExport(w)
		return
	}
	if q.download != nil || q.open != nil || q.stream != nil {
		s.mu.Unlock()
		defer s.mu.Lock()
		q.sendDownload(w, status)
		return
	}
	operationID := ""
	if mutation {
		op := s.state.add("operations", project, Record{"actor": principal.Actor, "key": key, "operation": r.Method + " " + r.URL.Path, "status": "completed", "resourceId": record(value)["id"], "result": clone(value), "expiresAt": time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)})
		operationID = str(op["id"])
	}
	data := q.redact(value)
	if !mutation {
		// Redaction has detached the response from state. Slow readers must not block writers.
		s.mu.Unlock()
		defer s.mu.Lock()
	}
	response, _ := json.Marshal(Record{"data": data, "meta": Record{"traceId": trace, "operationId": operationID}})
	if mutation {
		s.epoch++
		s.state.Idempotency[receiptKey] = Receipt{hash, status, response}
		s.state.add("audit", project, Record{"actor": principal.Actor, "action": r.Method + " " + r.URL.Path, "traceId": trace, "result": "success"})
		if s.overCapacity() {
			s.rollbackChange(before)
			writeError(w, trace, fail(507, "STORE_CAPACITY", "Cumulative workbench state capacity reached; no changes were committed"))
			return
		}
		if err = s.store.Save(s.state); err != nil {
			s.rollbackChange(before)
			s.unhealthy = err
			writeError(w, trace, fail(503, "STORE_UNAVAILABLE", "Commit failed; service stopped accepting operations"))
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(response)
	for _, start := range q.afterCommit {
		start()
	}
}
func writeError(w http.ResponseWriter, trace string, e *apiError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	_ = json.NewEncoder(w).Encode(Record{"error": Record{"code": e.code, "message": e.message}, "meta": Record{"traceId": trace}})
}
func digest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

type request struct {
	eventExport           *eventFilter
	open                  openRaw
	batch                 *importBatch
	stream                io.Reader
	length                int
	checksum              string
	s                     *Server
	r                     *http.Request
	project, role, trace  string
	actor                 *Token
	body                  []byte
	afterCommit           []func()
	download              []byte
	filename, contentType string
	staleExternal         bool
}

func (q *request) input() (Record, *apiError) {
	r := Record{}
	if len(q.body) == 0 {
		return r, nil
	}
	if err := json.Unmarshal(q.body, &r); err != nil || r == nil {
		return nil, fail(400, "INVALID_JSON", "Expected a JSON object")
	}
	return r, nil
}
func (q *request) get(kind, id string) (Record, *apiError) {
	if kind == "events" || kind == "raw" {
		return q.storedObject(kind, id)
	}
	r := q.s.state.bucket(kind)[id]
	if r == nil || r["projectId"] != q.project {
		return nil, fail(404, "NOT_FOUND", "Object not found in this project")
	}
	return r, nil
}
func (q *request) list(kind string) []Record {
	out := []Record{}
	for _, r := range q.s.state.bucket(kind) {
		if r["projectId"] == q.project {
			if kind == "sdkUploads" {
				out = append(out, publicSDKReceipt(r))
			} else {
				copy := clone(r)
				if kind == "pushEvents" {
					delete(copy, "bodyHash")
				}
				out = append(out, copy)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := str(out[i]["createdAt"]), str(out[j]["createdAt"])
		if a == b {
			return str(out[i]["id"]) < str(out[j]["id"])
		}
		return afterTimestamp(b, a)
	})
	return out
}
func (q *request) permission(p string) *apiError {
	for _, v := range q.actor.Permissions {
		if p == v {
			return nil
		}
	}
	return fail(403, "PERMISSION_FORBIDDEN", "Separate "+p+" permission is required")
}
func (q *request) match(r Record, field string) *apiError {
	v := strings.Trim(q.r.Header.Get("If-Match"), `"`)
	if v == "" {
		return fail(428, "REVISION_REQUIRED", "If-Match is required")
	}
	if v != fmt.Sprint(num(r[field])) {
		return fail(409, "REVISION_CONFLICT", "Object changed; reload before saving")
	}
	return nil
}
func (q *request) notify(target, kind, message string) {
	q.s.state.add("notifications", q.project, Record{"targetId": target, "kind": kind, "message": message, "read": false, "revision": 1})
}
func (q *request) capabilities() Record {
	webUpload := false
	platforms := []string{}
	for _, client := range q.s.cfg.SDKClients {
		if client.ProjectID != q.project {
			continue
		}
		for _, platform := range client.Platforms {
			if platform == "web" {
				webUpload = true
				continue
			}
			if !contains(platforms, platform) {
				platforms = append(platforms, platform)
			}
		}
	}
	sort.Strings(platforms)
	return Record{"webSDKReceiver": Record{"configured": webUpload && q.s.cfg.Protocols.WebEncryptedReady(), "path": SDKWebPath}, "sdkReceiver": Record{"configured": len(platforms) > 0 && q.s.cfg.Protocols.NativeReady(), "path": SDKNativePath, "maxBytes": q.s.cfg.MaxSDKBytes, "platforms": platforms}, "storage": "durable", "uploads": true, "parsing": true, "protocols": Record{"native": Record{"configured": q.s.cfg.Protocols.NativeReady()}, "web": Record{"configured": q.s.cfg.Protocols.WebReady(), "encryptedConfigured": q.s.cfg.Protocols.WebEncryptedReady()}}, "source": Record{"configured": q.s.cfg.Source.Ready()}, "model": Record{"configured": q.modelReady(), "reason": "Model endpoint and per-project modelEnabled consent must both be configured"}, "collections": Record{"configured": q.s.cfg.Push.Ready(q.project), "code": "INTERNAL_PUSH_V1", "reason": "Push confirmation does not prove device delivery or log receipt"}, "limits": Record{"fileBytes": q.s.cfg.MaxFileBytes, "batchBytes": q.s.cfg.MaxBatchBytes, "files": 10, "events": q.s.cfg.MaxEvents}, "legacy": Record{"available": q.s.cfg.Legacy != nil && q.s.cfg.Legacy.Ready(q.project), "reason": "Project mapping and read-only legacy adapter are not configured"}}
}
func connectorError(err error) *apiError {
	if errors.Is(err, connectors.ErrUnconfigured) {
		return fail(503, "CONNECTOR_UNCONFIGURED", "Connector is not configured")
	}
	if errors.Is(err, connectors.ErrInvalidRequest) {
		return fail(422, "SOURCE_INVALID", "Source identity or path is invalid")
	}
	if errors.Is(err, connectors.ErrLimitExceeded) {
		return fail(413, "CONNECTOR_LIMIT", "Connector resource limit exceeded")
	}
	return fail(502, "CONNECTOR_UNAVAILABLE", "Configured connector could not provide validated output")
}

// lockWriter serializes state changes while the lease connection is loading
// an unpublished batch. GET requests continue to use the last committed state.
func (s *Server) lockWriter() {
	s.mu.Lock()
	for s.publishing != nil {
		done := s.publishing
		s.mu.Unlock()
		<-done
		s.mu.Lock()
	}
}
