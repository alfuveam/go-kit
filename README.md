# go-kit

Shared Go infrastructure packages used across `alfuveam` services:

- `resilience` — `net/http` load shedding, deadlines, public response caching, and health checks.
- `dbsplit` — PostgreSQL primary/replica pool routing over `pgxpool`.
- `httpx` — client IP extraction (`RealIP`) behind trusted proxies.
- `turnstile` — fail-closed Cloudflare Turnstile verification with hostname/action validation.
- `captcha` — self-hosted image CAPTCHA generator and in-memory store.
- `idempotency` — `X-Idempotency-Key` HTTP middleware with `PostgresStore`, `MemoryStore`, replay protection, and per-user gateway key derivation.
