package idempotency

import (
	"context"
	"sync"
	"time"
)

type memEntry struct {
	rec       Record
	createdAt time.Time
}

// MemoryStore is a thread-safe in-memory Store intended for unit tests.
type MemoryStore struct {
	mu      sync.Mutex
	entries map[string]memEntry
	now     func() time.Time
}

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		entries: make(map[string]memEntry),
		now:     time.Now,
	}
}

func memKey(userID, key string) string { return userID + "\x00" + key }

func (s *MemoryStore) Claim(_ context.Context, userID, key, method, path, hash string, retention, staleAfter time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	k := memKey(userID, key)
	if existing, ok := s.entries[k]; ok {
		expired := now.Sub(existing.createdAt) > retention
		stale := existing.rec.Status == "processing" && now.Sub(existing.rec.LockedAt) > staleAfter
		if !expired && !stale {
			return false, nil
		}
	}
	s.entries[k] = memEntry{
		rec: Record{
			UserID:      userID,
			Key:         key,
			Method:      method,
			Path:        path,
			RequestHash: hash,
			Status:      "processing",
			LockedAt:    now,
		},
		createdAt: now,
	}
	return true, nil
}

func (s *MemoryStore) Get(_ context.Context, userID, key string) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[memKey(userID, key)]
	if !ok {
		return nil, ErrNotFound
	}
	cp := e.rec
	return &cp, nil
}

func (s *MemoryStore) Complete(_ context.Context, userID, key string, status int, headersJSON, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memKey(userID, key)
	e, ok := s.entries[k]
	if !ok {
		return nil
	}
	e.rec.Status = "done"
	e.rec.HasResponse = true
	e.rec.ResponseStatus = status
	e.rec.ResponseHeaders = append([]byte(nil), headersJSON...)
	e.rec.ResponseBody = append([]byte(nil), body...)
	s.entries[k] = e
	return nil
}

func (s *MemoryStore) DeleteProcessing(_ context.Context, userID, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memKey(userID, key)
	if e, ok := s.entries[k]; ok && e.rec.Status == "processing" {
		delete(s.entries, k)
	}
	return nil
}

func (s *MemoryStore) Cleanup(_ context.Context, retention time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, e := range s.entries {
		if now.Sub(e.createdAt) > retention {
			delete(s.entries, k)
		}
	}
	return nil
}
