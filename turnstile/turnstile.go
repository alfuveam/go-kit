package turnstile

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// TestAlwaysPassSecret is Cloudflare's official dummy secret key for local testing.
	TestAlwaysPassSecret = "1x0000000000000000000000000000000AA"
	// DefaultSiteverifyURL is Cloudflare's Turnstile siteverify endpoint.
	DefaultSiteverifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	maxTokenLength       = 2048
)

// Response represents the JSON body returned by Cloudflare Turnstile siteverify.
type Response struct {
	Success    bool     `json:"success"`
	Hostname   string   `json:"hostname"`
	Action     string   `json:"action"`
	ErrorCodes []string `json:"error-codes"`
}

// Config configures a Turnstile Verifier.
type Config struct {
	Secret           string
	AllowedHostnames []string
	// Env identifies the runtime environment (e.g. "dev", "development", "prod", "production").
	Env string
	// SiteverifyURL overrides DefaultSiteverifyURL (primarily for tests).
	SiteverifyURL string
	// HTTPClient overrides the default 10s-timeout HTTP client.
	HTTPClient *http.Client
}

// Verifier validates Cloudflare Turnstile tokens fail-closed.
type Verifier struct {
	cfg Config
}

// NewVerifier creates a new Turnstile Verifier.
func NewVerifier(cfg Config) *Verifier {
	if cfg.SiteverifyURL == "" {
		cfg.SiteverifyURL = DefaultSiteverifyURL
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Verifier{cfg: cfg}
}

// ParseHostnames splits a comma-separated hostname allowlist into trimmed, lowercased entries.
func ParseHostnames(raw string) []string {
	var out []string
	for _, h := range strings.Split(raw, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			out = append(out, h)
		}
	}
	return out
}

func isDevEnv(env string) bool {
	v := strings.ToLower(strings.TrimSpace(env))
	return v == "dev" || v == "development"
}

func isProdEnv(env string) bool {
	v := strings.ToLower(strings.TrimSpace(env))
	return v == "prod" || v == "production"
}

// Verify validates a Turnstile token with optional remoteIP and expectedAction.
func (v *Verifier) Verify(ctx context.Context, token, remoteIP, expectedAction string) bool {
	if len(token) == 0 || len(token) > maxTokenLength {
		slog.Warn("turnstile verification failed: invalid token length", "len", len(token))
		return false
	}

	secret := strings.TrimSpace(v.cfg.Secret)
	if secret == "" {
		if isDevEnv(v.cfg.Env) {
			slog.Info("turnstile: empty secret in dev mode, bypassing verification")
			return true
		}
		slog.Error("turnstile verification failed: secret not configured (fail-closed)")
		return false
	}
	if secret == TestAlwaysPassSecret {
		if !isProdEnv(v.cfg.Env) {
			slog.Info("turnstile: test secret detected in non-prod mode, bypassing verification")
			return true
		}
		slog.Error("turnstile verification failed: test secret is not allowed in production")
		return false
	}

	form := url.Values{
		"secret":   {secret},
		"response": {token},
	}
	if ip := strings.TrimSpace(remoteIP); ip != "" {
		form.Set("remoteip", ip)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.cfg.SiteverifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		slog.Error("turnstile: failed to build request", "error", err)
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := v.cfg.HTTPClient.Do(req)
	if err != nil {
		slog.Error("turnstile: siteverify request failed", "error", err)
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		slog.Warn("turnstile: non-200 status from siteverify", "status", resp.StatusCode)
		return false
	}

	var parsed Response
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		slog.Error("turnstile: failed to decode siteverify response", "error", err)
		return false
	}

	if !parsed.Success {
		slog.Warn("turnstile: validation failed", "error_codes", parsed.ErrorCodes)
		return false
	}

	if expectedAction != "" && parsed.Action != expectedAction {
		slog.Warn("turnstile: action mismatch", "expected", expectedAction, "got", parsed.Action)
		return false
	}

	if len(v.cfg.AllowedHostnames) > 0 {
		got := strings.ToLower(strings.TrimSpace(parsed.Hostname))
		matched := false
		for _, allowed := range v.cfg.AllowedHostnames {
			if got == strings.ToLower(strings.TrimSpace(allowed)) {
				matched = true
				break
			}
		}
		if !matched {
			slog.Warn("turnstile: hostname mismatch", "got", parsed.Hostname)
			return false
		}
	}

	return true
}

// EnvFromOS returns APP_ENV or ENV from process environment.
func EnvFromOS() string {
	if v := strings.TrimSpace(os.Getenv("APP_ENV")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("ENV"))
}
