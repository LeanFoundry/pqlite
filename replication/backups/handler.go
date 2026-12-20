package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

// Operations of a backup route, as parsed from the request.
const (
	OpStart   = "start"
	OpGet     = "get"
	OpDelete  = "delete"
	OpCatalog = "catalog"
	OpJobs    = "jobs"
	OpStatus  = "status"
)

// RetryAfter is the Retry-After value, in seconds, of a call that failed before
// it could have changed anything.
const RetryAfter = "1"

// maxBody limits the request body of POST /backups.
const maxBody = 64 << 10

// Call is a parsed backup request: the operation, the job ID of the routes
// that name one, and the idempotency key of a start.
type Call struct{ Op, ID, Key string }

// Reply is the answer to a Call: the HTTP status, the JSON body and the
// Retry-After value, empty when the client should not retry.
type Reply struct {
	Status     int
	Body       []byte
	RetryAfter string
}

// errBadRequest marks input errors, which the handler answers with 400.
type errBadRequest struct{ msg string }

func (e errBadRequest) Error() string { return e.msg }

// ErrorStatus is the HTTP status of an error of the backup routes: 404 for an
// unknown job, 409 for an idempotency, conflict or publication error, 429 for
// a full queue, 413 for a request over the size limit, 400 for a bad request,
// no target or a disabled policy, 503 for a node that is not ready or closed,
// else 500.
func ErrorStatus(err error) int {
	var bad errBadRequest
	switch {
	case errors.Is(err, nodeutil.ErrNotReady), errors.Is(err, nodeutil.ErrClosed):
		return http.StatusServiceUnavailable
	case errors.Is(err, ErrBackupNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrBackupIdempotency), errors.Is(err, ErrBackupConflict), errors.Is(err, ErrBackupPublication):
		return http.StatusConflict
	case errors.Is(err, ErrBackupQueueFull):
		return http.StatusTooManyRequests
	case errors.Is(err, ErrBackupTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.As(err, &bad), errors.Is(err, ErrNoBackupTarget), errors.Is(err, ErrBackupDisabled):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// Forward serves c elsewhere, such as on the leader of a cluster. It returns
// false to have the handler serve c on its own Backups.
type Forward func(ctx context.Context, c Call) (Reply, bool)

type handler struct {
	b       Backups
	forward Forward
	status  func(error) int
	mux     *http.ServeMux
}

// NewHandler serves the backup routes of b:
//
//	POST   /backups              enqueue a durable backup job; answers 202 with the job
//	GET    /backups              list completed, published backup manifests
//	GET    /backups/jobs         list every retained job, newest first, without manifests
//	GET    /backups/status       BackupStatus as JSON
//	GET    /backups/{id}         read a durable backup job
//	DELETE /backups/{id}         cancel an active job; delete an ended one, files then record
//
// The paths are relative; the application mounts the handler under a prefix
// with http.StripPrefix. Errors are JSON of the form {"error": "..."} with the
// status that status gives (ErrorStatus when nil).
//
// A nil forward serves every call on b and keeps the 421 of a backend that is
// not the leader. Otherwise the handler offers each call to forward first and
// serves it on b when forward declines; it then turns that 421 into a 503 with
// Retry-After, so that a client tries again.
//
// The handler has NO authentication or authorization. Backup jobs expose
// every database, so the application must mount it behind its own checks.
func NewHandler(b Backups, forward Forward, status func(error) int) http.Handler {
	if status == nil {
		status = ErrorStatus
	}
	h := &handler{b: b, forward: forward, status: status, mux: http.NewServeMux()}
	h.mux.HandleFunc("POST /backups", h.start)
	h.mux.HandleFunc("GET /backups", h.route(OpCatalog))
	h.mux.HandleFunc("GET /backups/jobs", h.route(OpJobs))
	h.mux.HandleFunc("GET /backups/status", h.route(OpStatus))
	h.mux.HandleFunc("GET /backups/{id}", h.route(OpGet))
	h.mux.HandleFunc("DELETE /backups/{id}", h.route(OpDelete))
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

// route answers a request that carries no body, with the job ID from the path.
func (h *handler) route(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.reply(w, r, Call{Op: op, ID: r.PathValue("id")})
	}
}

// start validates the idempotency key before anything touches the backend.
func (h *handler) start(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := decodeBody(r, &req); err != nil {
		WriteReply(w, ErrorReply(err, h.status))
		return
	}
	if key := r.Header.Get("Idempotency-Key"); key != "" {
		if req.IdempotencyKey != "" && req.IdempotencyKey != key {
			WriteReply(w, ErrorReply(errBadRequest{"conflicting idempotency keys in header and body"}, h.status))
			return
		}
		req.IdempotencyKey = key
	}
	if len(req.IdempotencyKey) == 0 || len(req.IdempotencyKey) > 256 {
		WriteReply(w, ErrorReply(errBadRequest{"require a 1..256 byte Idempotency-Key header or idempotency_key field"}, h.status))
		return
	}
	h.reply(w, r, Call{Op: OpStart, Key: req.IdempotencyKey})
}

// reply serves c on h.b, or on whatever forward chooses.
func (h *handler) reply(w http.ResponseWriter, r *http.Request, c Call) {
	if h.forward != nil {
		if reply, ok := h.forward(r.Context(), c); ok {
			WriteReply(w, reply)
			return
		}
	}
	reply := Serve(r.Context(), h.b, c, h.status)
	if h.forward != nil {
		reply = RetryNotLeader(reply)
	}
	WriteReply(w, reply)
}

// Serve runs c against b and renders the answer. A DELETE answers 200 when the
// record is gone and 202 when the job was cancelled or its files are still
// being deleted.
func Serve(ctx context.Context, b Backups, c Call, status func(error) int) Reply {
	switch c.Op {
	case OpStart:
		job, err := b.StartBackup(ctx, c.Key)
		if err != nil {
			return ErrorReply(err, status)
		}
		return jsonReply(http.StatusAccepted, job, status)
	case OpGet:
		job, err := b.BackupJob(ctx, c.ID)
		if err != nil {
			return ErrorReply(err, status)
		}
		return jsonReply(http.StatusOK, job, status)
	case OpDelete:
		out, err := b.DeleteBackup(ctx, c.ID)
		if err != nil {
			return ErrorReply(err, status)
		}
		code := http.StatusOK
		if !out.Removed {
			code = http.StatusAccepted
		}
		return jsonReply(code, out, status)
	case OpCatalog:
		ms, err := b.BackupCatalog(ctx)
		if err != nil {
			return ErrorReply(err, status)
		}
		if ms == nil {
			ms = []Manifest{}
		}
		return jsonReply(http.StatusOK, ms, status)
	case OpJobs:
		jobs, err := b.BackupJobs(ctx)
		if err != nil {
			return ErrorReply(err, status)
		}
		return jsonReply(http.StatusOK, jobs, status)
	case OpStatus:
		return jsonReply(http.StatusOK, b.BackupStatus(), status)
	}
	return ErrorReply(errBadRequest{"unknown backup operation " + c.Op}, status)
}

func jsonReply(status int, v any, errStatus func(error) int) Reply {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		return ErrorReply(err, errStatus)
	}
	return Reply{Status: status, Body: buf.Bytes()}
}

// ErrorReply renders err as {"error": "..."} with the status that status gives
// (ErrorStatus when nil).
func ErrorReply(err error, status func(error) int) Reply {
	if status == nil {
		status = ErrorStatus
	}
	var buf bytes.Buffer
	json.NewEncoder(&buf).Encode(map[string]string{"error": err.Error()})
	return Reply{Status: status(err), Body: buf.Bytes()}
}

// RetryNotLeader turns the 421 of a backend that lost leadership into the 503
// with Retry-After that tells a client to try again.
func RetryNotLeader(r Reply) Reply {
	if r.Status == http.StatusMisdirectedRequest {
		r.Status, r.RetryAfter = http.StatusServiceUnavailable, RetryAfter
	}
	return r
}

// WriteReply sends r.
func WriteReply(w http.ResponseWriter, r Reply) {
	w.Header().Set("Content-Type", "application/json")
	if r.RetryAfter != "" {
		w.Header().Set("Retry-After", r.RetryAfter)
	}
	w.WriteHeader(r.Status)
	w.Write(r.Body)
}

// decodeBody reads an optional JSON body into v. An empty body leaves v
// untouched.
func decodeBody(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return errBadRequest{"cannot read request body: " + err.Error()}
	}
	if len(b) > maxBody {
		return errBadRequest{"request body too large"}
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errBadRequest{"invalid JSON body: " + err.Error()}
	}
	return nil
}
