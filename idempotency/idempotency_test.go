package idempotency

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type userCtxKey struct{}

func withUser(r *http.Request, uid string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), userCtxKey{}, uid))
}

func newTestMiddleware(store Store) *Middleware {
	return New(Config{
		Store: store,
		UserID: func(ctx context.Context) (string, bool) {
			u, ok := ctx.Value(userCtxKey{}).(string)
			return u, ok && u != ""
		},
		GatewayPrefix: "test-",
	})
}

func TestMiddlewareBehavior(t *testing.T) {
	t.Parallel()
	const validUUID = "11111111-2222-3333-4444-555555555555"

	t.Run("no header passes through", func(t *testing.T) {
		mw := newTestMiddleware(NewMemoryStore())
		var calls atomic.Int32
		h := mw.Wrap(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		for range 2 {
			rr := httptest.NewRecorder()
			h(rr, httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{"a":1}`)))
			if rr.Code != http.StatusCreated {
				t.Fatalf("got %d", rr.Code)
			}
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 calls, got %d", calls.Load())
		}
	})

	t.Run("invalid UUID rejected with 400", func(t *testing.T) {
		mw := newTestMiddleware(NewMemoryStore())
		h := mw.Wrap(func(w http.ResponseWriter, r *http.Request) { t.Fatal("should not run") })
		req := withUser(httptest.NewRequest(http.MethodPost, "/pay", nil), "u1")
		req.Header.Set(Header, "not-a-uuid")
		rr := httptest.NewRecorder()
		h(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400", rr.Code)
		}
	})

	t.Run("missing user rejected with 401", func(t *testing.T) {
		mw := newTestMiddleware(NewMemoryStore())
		h := mw.Wrap(func(w http.ResponseWriter, r *http.Request) { t.Fatal("should not run") })
		req := httptest.NewRequest(http.MethodPost, "/pay", nil)
		req.Header.Set(Header, validUUID)
		rr := httptest.NewRecorder()
		h(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("got %d, want 401", rr.Code)
		}
	})

	t.Run("replays cached response and isolates per user", func(t *testing.T) {
		mw := newTestMiddleware(NewMemoryStore())
		var calls atomic.Int32
		var gotGatewayKey string
		h := mw.Wrap(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			gotGatewayKey = mw.GatewayKey(r.Context())
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Set-Cookie", "secret=1")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"order":"abc"}`))
		})

		req1 := withUser(httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{"amt":10}`)), "u1")
		req1.Header.Set(Header, validUUID)
		rr1 := httptest.NewRecorder()
		h(rr1, req1)
		if rr1.Code != http.StatusCreated || rr1.Header().Get(ReplayedHeader) != "" {
			t.Fatalf("first call failed: code=%d replay=%q", rr1.Code, rr1.Header().Get(ReplayedHeader))
		}
		if !strings.HasPrefix(gotGatewayKey, "test-") {
			t.Fatalf("unexpected gateway key %q", gotGatewayKey)
		}

		// Replay for same user
		req2 := withUser(httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{"amt":10}`)), "u1")
		req2.Header.Set(Header, validUUID)
		rr2 := httptest.NewRecorder()
		h(rr2, req2)
		if rr2.Code != http.StatusCreated || rr2.Header().Get(ReplayedHeader) != "true" || rr2.Body.String() != `{"order":"abc"}` {
			t.Fatalf("replay mismatch: code=%d replay=%q body=%q", rr2.Code, rr2.Header().Get(ReplayedHeader), rr2.Body.String())
		}
		if rr2.Header().Get("Set-Cookie") != "" {
			t.Fatalf("Set-Cookie must not be replayed")
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 execution, got %d", calls.Load())
		}

		// Different body with same key -> 422
		req3 := withUser(httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{"amt":99}`)), "u1")
		req3.Header.Set(Header, validUUID)
		rr3 := httptest.NewRecorder()
		h(rr3, req3)
		if rr3.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422, got %d", rr3.Code)
		}

		// Same UUID for a different user executes independently
		req4 := withUser(httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{"amt":10}`)), "u2")
		req4.Header.Set(Header, validUUID)
		rr4 := httptest.NewRecorder()
		h(rr4, req4)
		if rr4.Code != http.StatusCreated || calls.Load() != 2 {
			t.Fatalf("expected independent call for u2: code=%d calls=%d", rr4.Code, calls.Load())
		}
	})

	t.Run("in-flight returns 409 with Retry-After and panic releases key", func(t *testing.T) {
		store := NewMemoryStore()
		mw := newTestMiddleware(store)

		// Simulate in-flight
		_, _ = store.Claim(context.Background(), "u1", validUUID, http.MethodPost, "/pay", requestHash(http.MethodPost, "/pay", []byte(`{}`)), DefaultRetention, DefaultStaleAfter)
		req := withUser(httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{}`)), "u1")
		req.Header.Set(Header, validUUID)
		rr := httptest.NewRecorder()
		mw.Wrap(func(w http.ResponseWriter, r *http.Request) { t.Fatal("should not run") })(rr, req)
		if rr.Code != http.StatusConflict || rr.Header().Get("Retry-After") == "" {
			t.Fatalf("expected 409 with Retry-After, got %d %q", rr.Code, rr.Header().Get("Retry-After"))
		}

		// Panic releases key
		store2 := NewMemoryStore()
		mw2 := newTestMiddleware(store2)
		func() {
			defer func() { _ = recover() }()
			reqP := withUser(httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{}`)), "u1")
			reqP.Header.Set(Header, validUUID)
			mw2.Wrap(func(w http.ResponseWriter, r *http.Request) { panic("boom") })(httptest.NewRecorder(), reqP)
		}()
		if _, err := store2.Get(context.Background(), "u1", validUUID); err != ErrNotFound {
			t.Fatalf("expected key released after panic, got err=%v", err)
		}
	})

	t.Run("cleanup removes expired entries", func(t *testing.T) {
		store := NewMemoryStore()
		now := time.Now()
		store.now = func() time.Time { return now }
		_, _ = store.Claim(context.Background(), "u1", validUUID, http.MethodPost, "/pay", "h", time.Hour, time.Minute)
		store.now = func() time.Time { return now.Add(2 * time.Hour) }
		_ = store.Cleanup(context.Background(), time.Hour)
		if _, err := store.Get(context.Background(), "u1", validUUID); err != ErrNotFound {
			t.Fatalf("expected expired key cleaned up, got err=%v", err)
		}
	})
}
