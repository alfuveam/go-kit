// Package idempotency implements the X-Idempotency-Key HTTP middleware for payment and
// purchase routes.
//
// The client generates a UUID per purchase and reuses it on retries (timeout, network error,
// double click). The first request claims the key and stores the response; subsequent retries
// receive the same response with Idempotent-Replayed: true without reprocessing or charging twice.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

const (
	Header         = "X-Idempotency-Key"
	ReplayedHeader = "Idempotent-Replayed"

	DefaultRetention  = 24 * time.Hour
	DefaultStaleAfter = 5 * time.Minute
	DefaultMaxBody    = 1 << 20
)

// ErrNotFound is returned by Store.Get when a key does not exist.
var ErrNotFound = errors.New("idempotency key not found")

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var skipHeaders = map[string]bool{
	"Set-Cookie":                       true,
	"Access-Control-Allow-Origin":      true,
	"Access-Control-Allow-Credentials": true,
	"Access-Control-Allow-Methods":     true,
	"Access-Control-Allow-Headers":     true,
	"Access-Control-Expose-Headers":    true,
	"Vary":                             true,
}

type ctxKey struct{}

// Record represents a persisted idempotency entry.
type Record struct {
	UserID          string
	Key             string
	Method          string
	Path            string
	RequestHash     string
	Status          string // "processing" or "done"
	ResponseStatus  int
	HasResponse     bool
	ResponseHeaders []byte
	ResponseBody    []byte
	LockedAt        time.Time
}

// Store is the persistence seam for idempotency keys.
type Store interface {
	Claim(ctx context.Context, userID, key, method, path, requestHash string, retention, staleAfter time.Duration) (bool, error)
	Get(ctx context.Context, userID, key string) (*Record, error)
	Complete(ctx context.Context, userID, key string, status int, headersJSON, body []byte) error
	DeleteProcessing(ctx context.Context, userID, key string) error
	Cleanup(ctx context.Context, retention time.Duration) error
}

// Config configures an idempotency Middleware.
type Config struct {
	Store         Store
	UserID        func(ctx context.Context) (string, bool)
	GatewayPrefix string
	Retention     time.Duration
	StaleAfter    time.Duration
	MaxBody       int64
}

// Middleware wraps HTTP handlers with X-Idempotency-Key protection.
type Middleware struct {
	store         Store
	userID        func(ctx context.Context) (string, bool)
	gatewayPrefix string
	retention     time.Duration
	staleAfter    time.Duration
	maxBody       int64
}

// New creates a new idempotency Middleware.
func New(cfg Config) *Middleware {
	if cfg.Retention <= 0 {
		cfg.Retention = DefaultRetention
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = DefaultStaleAfter
	}
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = DefaultMaxBody
	}
	return &Middleware{
		store:         cfg.Store,
		userID:        cfg.UserID,
		gatewayPrefix: cfg.GatewayPrefix,
		retention:     cfg.Retention,
		staleAfter:    cfg.StaleAfter,
		maxBody:       cfg.MaxBody,
	}
}

// KeyFromContext returns the client's X-Idempotency-Key from context (empty if absent).
func KeyFromContext(ctx context.Context) string {
	k, _ := ctx.Value(ctxKey{}).(string)
	return k
}

// WithKey attaches an idempotency key to a context (useful in tests).
func WithKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, ctxKey{}, key)
}

// DeriveGatewayKey builds a deterministic per-user gateway key so two users submitting
// the same client UUID never collide at an external payment gateway.
func DeriveGatewayKey(prefix, userID, key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(userID + ":" + key))
	return prefix + hex.EncodeToString(sum[:20])
}

// GatewayKey returns the per-user gateway idempotency key for the current request context.
func (m *Middleware) GatewayKey(ctx context.Context) string {
	key := KeyFromContext(ctx)
	if key == "" {
		return ""
	}
	var uid string
	if m.userID != nil {
		uid, _ = m.userID(ctx)
	}
	return DeriveGatewayKey(m.gatewayPrefix, uid, key)
}

// Wrap wraps an http.HandlerFunc with idempotency protection.
func (m *Middleware) Wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m.handle(next, w, r)
	}
}

// Handler wraps an http.Handler with idempotency protection (compatible with chi/net/http routers).
func (m *Middleware) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.handle(next.ServeHTTP, w, r)
	})
}

func (m *Middleware) handle(next http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get(Header)
	if key == "" {
		next(w, r)
		return
	}
	if !uuidPattern.MatchString(key) {
		writeError(w, http.StatusBadRequest, Header+" must be a valid UUID")
		return
	}
	if m.userID == nil {
		writeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	uid, ok := m.userID(r.Context())
	if !ok || uid == "" {
		writeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, m.maxBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "Request body too large")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	hash := requestHash(r.Method, r.URL.Path, body)

	ctx := context.WithoutCancel(r.Context())

	claimed, err := m.store.Claim(ctx, uid, key, r.Method, r.URL.Path, hash, m.retention, m.staleAfter)
	if err != nil {
		slog.Error("idempotency: claim failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "Try again")
		return
	}
	if !claimed {
		m.replayOrReject(ctx, w, uid, key, hash)
		return
	}

	rec := newRecorder()
	completed := false
	defer func() {
		if completed {
			return
		}
		if err := m.store.DeleteProcessing(ctx, uid, key); err != nil {
			slog.Error("idempotency: release key after panic failed", "error", err)
		}
	}()

	next(rec, r.WithContext(WithKey(r.Context(), key)))
	completed = true

	if err := m.save(ctx, uid, key, rec); err != nil {
		slog.Error("idempotency: store response failed", "error", err)
	}
	rec.copyTo(w, false)
}

func (m *Middleware) replayOrReject(ctx context.Context, w http.ResponseWriter, userID, key, hash string) {
	row, err := m.store.Get(ctx, userID, key)
	if errors.Is(err, ErrNotFound) {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusConflict, "Request with this "+Header+" is being processed")
		return
	}
	if err != nil {
		slog.Error("idempotency: get key failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "Try again")
		return
	}

	if row.RequestHash != hash {
		writeError(w, http.StatusUnprocessableEntity,
			Header+" already used in another request ("+row.Method+" "+row.Path+"); generate a new key")
		return
	}
	if row.Status != "done" || !row.HasResponse {
		retry := int(time.Until(row.LockedAt.Add(m.staleAfter)).Seconds())
		w.Header().Set("Retry-After", strconv.Itoa(max(1, min(retry, 5))))
		writeError(w, http.StatusConflict, "Request with this "+Header+" is being processed")
		return
	}

	rec := newRecorder()
	rec.status = row.ResponseStatus
	if len(row.ResponseHeaders) > 0 {
		if err := json.Unmarshal(row.ResponseHeaders, &rec.header); err != nil {
			slog.Warn("idempotency: unmarshal stored headers failed", "error", err)
		}
	}
	rec.body.Write(row.ResponseBody)
	rec.copyTo(w, true)
}

func (m *Middleware) save(ctx context.Context, userID, key string, rec *recorder) error {
	headers := http.Header{}
	for k, v := range rec.header {
		if !skipHeaders[http.CanonicalHeaderKey(k)] {
			headers[k] = v
		}
	}
	headersJSON, err := json.Marshal(headers)
	if err != nil {
		return err
	}
	return m.store.Complete(ctx, userID, key, rec.statusCode(), headersJSON, rec.body.Bytes())
}

// StartCleanup deletes keys older than Retention every hour until ctx is cancelled.
func (m *Middleware) StartCleanup(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if err := m.store.Cleanup(ctx, m.retention); err != nil && ctx.Err() == nil {
				slog.Error("idempotency: cleanup failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func requestHash(method, path string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{'\n'})
	h.Write([]byte(path))
	h.Write([]byte{'\n'})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newRecorder() *recorder { return &recorder{header: http.Header{}} }

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(b)
}

func (r *recorder) statusCode() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}

func (r *recorder) copyTo(w http.ResponseWriter, replayed bool) {
	for k, v := range r.header {
		w.Header()[k] = v
	}
	if replayed {
		w.Header().Set(ReplayedHeader, "true")
	}
	w.WriteHeader(r.statusCode())
	_, _ = w.Write(r.body.Bytes())
}
