package dbsplit

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsRead(t *testing.T) {
	cases := map[string]bool{
		"SELECT 1": true,
		"-- name: ListServers :many\nSELECT id, updated_at, deleted FROM servers":           true,
		"WITH x AS (SELECT 1) SELECT * FROM x":                                              true,
		"  (SELECT 1) UNION (SELECT 2)":                                                     true,
		"SELECT * FROM game_ranking_metrics_live WHERE server_id = ANY($1)":                 true,
		"-- name: AddImpression :exec\nUPDATE advertises SET impressions = impressions + 1": false,
		"INSERT INTO offer_daily_stats (offer_id) VALUES ($1) RETURNING offer_id":           false,
		"WITH moved AS (DELETE FROM a RETURNING *) SELECT * FROM moved":                     false,
		"SELECT * FROM accounts WHERE id = $1 FOR UPDATE":                                   false,
		"SELECT * FROM accounts FOR NO KEY UPDATE":                                          false,
		"SELECT nextval('seq')":                                                             false,
		"SELECT pg_try_advisory_xact_lock(1)":                                               false,
		"REFRESH MATERIALIZED VIEW CONCURRENTLY x":                                          false,
		"/* SELECT */ UPDATE x SET y = 1":                                                   false,
		"SET LOCAL statement_timeout = 1":                                                   false,
	}
	for sql, want := range cases {
		if got := IsRead(sql); got != want {
			t.Errorf("IsRead(%q) = %v, want %v", sql, got, want)
		}
	}
}

// fake records which side ran each statement.
type fake struct {
	name string
	log  *[]string
	err  error
}

func (f fake) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	*f.log = append(*f.log, f.name+":exec")
	return pgconn.CommandTag{}, f.err
}
func (f fake) Query(context.Context, string, ...any) (pgx.Rows, error) {
	*f.log = append(*f.log, f.name+":query")
	return nil, f.err
}
func (f fake) QueryRow(context.Context, string, ...any) pgx.Row {
	*f.log = append(*f.log, f.name+":row")
	return errRow{f.err}
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

func TestRouting(t *testing.T) {
	ctx := context.Background()
	var log []string
	primary := fake{name: "primary", log: &log}
	d := New(primary, fake{name: "replica", log: &log})
	d.Exec(ctx, "SELECT 1")
	d.Query(ctx, "SELECT 1")
	d.Query(ctx, "UPDATE x SET y = 1 RETURNING y")
	d.QueryRow(ctx, "SELECT 1").Scan()
	d.QueryRow(ctx, "INSERT INTO x VALUES (1) RETURNING id").Scan()
	want := []string{"primary:exec", "replica:query", "primary:query", "replica:row", "primary:row"}
	if len(log) != len(want) {
		t.Fatalf("got %v, want %v", log, want)
	}
	for i := range want {
		if log[i] != want[i] {
			t.Fatalf("got %v, want %v", log, want)
		}
	}

	// Unhealthy replica (Watch): everything on the primary.
	log = nil
	d.healthy.Store(false)
	d.Query(ctx, "SELECT 1")
	if log[0] != "primary:query" {
		t.Fatalf("unhealthy replica still used: %v", log)
	}

	// No replica at all.
	log = nil
	New(primary, nil).Query(ctx, "SELECT 1")
	if log[0] != "primary:query" {
		t.Fatalf("nil replica: %v", log)
	}
}

func TestFallback(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		err   error
		retry bool
	}{
		{errors.New("dial tcp: connection refused"), true},
		{&pgconn.PgError{Code: "40001"}, true},  // recovery conflict
		{&pgconn.PgError{Code: "42P01"}, false}, // undefined table: a real answer
		{pgx.ErrNoRows, false},
	} {
		var log []string
		d := New(fake{name: "primary", log: &log}, fake{name: "replica", log: &log, err: c.err})
		d.Query(ctx, "SELECT 1")
		d.QueryRow(ctx, "SELECT 1").Scan()
		retried := len(log) == 4
		if retried != c.retry {
			t.Errorf("%v: retried=%v, log %v", c.err, retried, log)
		}
	}
}

func TestReadURL(t *testing.T) {
	got, err := ReadURL("postgres://user:p%40ss@db.example:5493/shop?sslmode=require", "pg-shop-replica", "", "")
	if err != nil || got != "postgres://user:p%40ss@pg-shop-replica:5432/shop?sslmode=disable" {
		t.Fatalf("%q %v", got, err)
	}
	if got, _ := ReadURL("postgres://u@h/d", " ", "", ""); got != "" {
		t.Fatalf("empty host: %q", got)
	}
}
