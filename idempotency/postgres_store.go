package idempotency

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// PostgresStore persists idempotency keys in a PostgreSQL `idempotency_keys` table.
type PostgresStore struct {
	db *sql.DB
}

// NewPostgresStore creates a PostgresStore backed by *sql.DB (or stdlib.OpenDBFromPool(pool)).
func NewPostgresStore(db *sql.DB) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) Claim(ctx context.Context, userID, key, method, path, hash string, retention, staleAfter time.Duration) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO idempotency_keys (user_id, key, method, path, request_hash, status)
		VALUES ($1, $2, $3, $4, $5, 'processing')
		ON CONFLICT (user_id, key) DO NOTHING
	`, userID, key, method, path, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 1 {
		return true, nil
	}

	res, err = s.db.ExecContext(ctx, `
		UPDATE idempotency_keys
		SET method = $3, path = $4, request_hash = $5,
		    status = 'processing', response_status = NULL, response_headers = NULL, response_body = NULL,
		    created_at = now(), locked_at = now(), completed_at = NULL
		WHERE user_id = $1 AND key = $2
		  AND (
		    created_at < now() - ($6 * interval '1 second')
		    OR (status = 'processing' AND locked_at < now() - ($7 * interval '1 second'))
		  )
	`, userID, key, method, path, hash, retention.Seconds(), staleAfter.Seconds())
	if err != nil {
		return false, err
	}
	n, err = res.RowsAffected()
	return n == 1, err
}

func (s *PostgresStore) Get(ctx context.Context, userID, key string) (*Record, error) {
	var (
		rec    Record
		status sql.NullInt32
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT user_id, key::text, method, path, request_hash, status,
		       response_status, response_headers, response_body, locked_at
		FROM idempotency_keys
		WHERE user_id = $1 AND key = $2
	`, userID, key).Scan(
		&rec.UserID, &rec.Key, &rec.Method, &rec.Path, &rec.RequestHash, &rec.Status,
		&status, &rec.ResponseHeaders, &rec.ResponseBody, &rec.LockedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rec.HasResponse = status.Valid
	rec.ResponseStatus = int(status.Int32)
	return &rec, nil
}

func (s *PostgresStore) Complete(ctx context.Context, userID, key string, status int, headersJSON, body []byte) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE idempotency_keys
		SET status = 'done', response_status = $3, response_headers = $4, response_body = $5, completed_at = now()
		WHERE user_id = $1 AND key = $2
	`, userID, key, status, headersJSON, body)
	return err
}

func (s *PostgresStore) DeleteProcessing(ctx context.Context, userID, key string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM idempotency_keys
		WHERE user_id = $1 AND key = $2 AND status = 'processing'
	`, userID, key)
	return err
}

func (s *PostgresStore) Cleanup(ctx context.Context, retention time.Duration) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM idempotency_keys
		WHERE created_at < now() - ($1 * interval '1 second')
	`, retention.Seconds())
	return err
}
