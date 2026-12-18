package captcha

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

const (
	chars   = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	codeLen = 5
	ttl     = 5 * time.Minute
)

type entry struct {
	code   string
	expiry time.Time
}

// Store holds captcha codes by token.
type Store struct {
	mu    sync.Mutex
	byTok map[string]entry
}

// NewStore creates a new captcha store.
func NewStore() *Store {
	s := &Store{byTok: make(map[string]entry)}
	go s.cleanup()
	return s
}

func (s *Store) cleanup() {
	tick := time.NewTicker(2 * time.Minute)
	for range tick.C {
		s.mu.Lock()
		now := time.Now()
		for tok, e := range s.byTok {
			if now.After(e.expiry) {
				delete(s.byTok, tok)
			}
		}
		s.mu.Unlock()
	}
}

// Create generates a new captcha, stores the code, returns token and PNG image as bytes.
func (s *Store) Create() (token string, imgBytes []byte, err error) {
	code := make([]byte, codeLen)
	for i := 0; i < codeLen; i++ {
		b := make([]byte, 1)
		if _, err := rand.Read(b); err != nil {
			return "", nil, err
		}
		code[i] = chars[int(b[0])%len(chars)]
	}
	codeStr := string(code)
	tokBytes := make([]byte, 12)
	if _, err := rand.Read(tokBytes); err != nil {
		return "", nil, err
	}
	token = hex.EncodeToString(tokBytes)
	imgBytes, err = generateImage(codeStr)
	if err != nil {
		return "", nil, err
	}
	s.mu.Lock()
	s.byTok[token] = entry{code: codeStr, expiry: time.Now().Add(ttl)}
	s.mu.Unlock()
	return token, imgBytes, nil
}

// GetImage returns PNG image bytes for the token if it exists and is not expired. Does not consume the captcha.
func (s *Store) GetImage(token string) ([]byte, bool) {
	s.mu.Lock()
	e, ok := s.byTok[token]
	s.mu.Unlock()
	if !ok || time.Now().After(e.expiry) {
		return nil, false
	}
	imgBytes, err := generateImage(e.code)
	if err != nil {
		return nil, false
	}
	return imgBytes, true
}

// Verify checks the token and value, then consumes the captcha (one-time use).
func (s *Store) Verify(token, value string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byTok[token]
	if !ok || time.Now().After(e.expiry) {
		return false
	}
	// case-insensitive
	val := stringsTrimUpper(value)
	code := stringsTrimUpper(e.code)
	if val != code {
		return false
	}
	delete(s.byTok, token)
	return true
}

func stringsTrimUpper(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			b = append(b, c)
		}
	}
	return string(b)
}

func randInt(max int) int {
	var b [4]byte
	rand.Read(b[:])
	v := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if v < 0 {
		v = -v
	}
	return v % max
}
