// Package dbsplit sends the reads of the public routes to the read replica, next to the API,
// and everything else to the primary.
//
// DB satisfies the sqlc DBTX interface (Exec, Query, QueryRow). Exec always goes to the primary;
// Query and QueryRow go to the replica only when the SQL is a plain read (see IsRead), so a route
// that also records something (an impression, a counter) keeps writing to the primary. Reads fall
// back to the primary when the replica is unreachable, when a query is cancelled by a recovery
// conflict, or while the replica is not streaming from the primary (checked every 10 s), so a
// replica that stopped following the primary never serves stale data for long.
package dbsplit

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Conn is what a pool, a connection and a transaction have in common.
type Conn interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DB routes each statement to the primary or to the replica.
type DB struct {
	primary Conn
	replica Conn
	healthy atomic.Bool
}

// New routes the reads to replica. A nil replica sends everything to the primary.
func New(primary, replica Conn) *DB {
	d := &DB{primary: primary, replica: replica}
	d.healthy.Store(replica != nil)
	return d
}

// Replica reports whether reads are going to the replica now.
func (d *DB) Replica() bool { return d.healthy.Load() }

func (d *DB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return d.primary.Exec(ctx, sql, args...)
}

func (d *DB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if !d.useReplica(sql) {
		return d.primary.Query(ctx, sql, args...)
	}
	rows, err := d.replica.Query(ctx, sql, args...)
	if err != nil && retryOnPrimary(ctx, err) {
		return d.primary.Query(ctx, sql, args...)
	}
	return rows, err
}

func (d *DB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !d.useReplica(sql) {
		return d.primary.QueryRow(ctx, sql, args...)
	}
	return &row{d: d, ctx: ctx, sql: sql, args: args}
}

// row runs on the replica at Scan, where pgx reports the error, and repeats on the primary if needed.
type row struct {
	d    *DB
	ctx  context.Context
	sql  string
	args []any
}

func (r *row) Scan(dest ...any) error {
	err := r.d.replica.QueryRow(r.ctx, r.sql, r.args...).Scan(dest...)
	if err != nil && retryOnPrimary(r.ctx, err) {
		return r.d.primary.QueryRow(r.ctx, r.sql, r.args...).Scan(dest...)
	}
	return err
}

func (d *DB) useReplica(sql string) bool {
	return d.replica != nil && d.healthy.Load() && IsRead(sql)
}

// retryOnPrimary: the replica could not answer (connection) or cancelled the query because of a
// recovery conflict (SQLSTATE 40001). SQL errors and "no rows" are real answers.
func retryOnPrimary(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "40001"
	}
	return true
}

var (
	comments = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
	writes   = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|MERGE|TRUNCATE|REFRESH|NEXTVAL|SETVAL|LASTVAL|PG_ADVISORY\w*|PG_TRY_ADVISORY\w*|LOCK)\b|\bFOR\s+(NO\s+KEY\s+)?(UPDATE|SHARE|KEY\s+SHARE)\b`)
	reads    = regexp.MustCompile(`(?i)^\s*\(?\s*(SELECT|WITH|VALUES|TABLE)\b`)
)

// IsRead reports whether sql only reads: it starts with SELECT, WITH, VALUES or TABLE and has no
// write, lock or sequence keyword anywhere (a column named like one only sends it to the primary,
// which is always correct).
func IsRead(sql string) bool {
	s := comments.ReplaceAllString(sql, " ")
	return reads.MatchString(s) && !writes.MatchString(s)
}

// Watch checks every 10 s that the replica answers and is streaming from the primary; reads go to
// the primary while it is not. It returns when ctx ends.
func (d *DB) Watch(ctx context.Context, replica *pgxpool.Pool) {
	if replica == nil {
		return
	}
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		ok, why := streaming(ctx, replica)
		if ok != d.healthy.Swap(ok) {
			if ok {
				slog.Info("read replica back: public reads go to it")
			} else {
				slog.Warn("read replica unavailable: public reads go to the primary", "reason", why)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func streaming(ctx context.Context, replica *pgxpool.Pool) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var recovery, receiving bool
	err := replica.QueryRow(ctx, `SELECT pg_is_in_recovery(), EXISTS (SELECT 1 FROM pg_stat_wal_receiver WHERE status = 'streaming')`).Scan(&recovery, &receiving)
	switch {
	case err != nil:
		return false, err.Error()
	case !recovery:
		return false, "not a replica (pg_is_in_recovery is false)"
	case !receiving:
		return false, "not streaming from the primary"
	}
	return true, ""
}

// ReadURL is the primary's connection URL with the replica's host, port and sslmode
// (DATABASE_READ_HOST, DATABASE_READ_PORT, default 5432, DATABASE_READ_SSLMODE, default disable):
// the replica is a copy, so the user, password and database are the same. Empty host: "".
func ReadURL(primaryURL, host, port, sslmode string) (string, error) {
	if strings.TrimSpace(host) == "" {
		return "", nil
	}
	if port == "" {
		port = "5432"
	}
	if sslmode == "" {
		sslmode = "disable"
	}
	cfg, err := pgx.ParseConfig(primaryURL)
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "postgres", User: url.UserPassword(cfg.User, cfg.Password), Host: net.JoinHostPort(host, port),
		Path: "/" + cfg.Database, RawQuery: url.Values{"sslmode": {sslmode}}.Encode()}
	return u.String(), nil
}

// Open connects to the replica at url and checks it answers within 5 s. Empty url: nil, nil.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	if url == "" {
		return nil, nil
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 25
	cfg.MinConns = 2
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	ping, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(ping); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
