// Package db opens Hollr's database. SQLite (embedded, pure Go) is the default,
// so a fresh install is one file and one binary. Pass a postgres:// URL to use
// Postgres instead; every query in Hollr is written to run on both.
package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

type DB struct {
	*sql.DB
	Driver string // "sqlite" or "postgres"
}

// Open connects to dsn. Anything that is not a postgres URL is treated as a
// SQLite file path.
func Open(dsn string) (*DB, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		sdb, err := sql.Open("pgx", dsn)
		if err != nil {
			return nil, err
		}
		sdb.SetMaxOpenConns(20)
		sdb.SetConnMaxIdleTime(5 * time.Minute)
		if err := sdb.Ping(); err != nil {
			return nil, fmt.Errorf("postgres: %w", err)
		}
		return &DB{DB: sdb, Driver: "postgres"}, nil
	}

	path := strings.TrimPrefix(dsn, "sqlite://")
	if path == "" {
		path = "hollr.db"
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, err
		}
	}
	conn := "file:" + path + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	sdb, err := sql.Open("sqlite", conn)
	if err != nil {
		return nil, err
	}
	// WAL allows concurrent readers; a small pool keeps writer contention low.
	sdb.SetMaxOpenConns(4)
	if err := sdb.Ping(); err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	return &DB{DB: sdb, Driver: "sqlite"}, nil
}

// Rebind turns ? placeholders into $1, $2 ... for Postgres.
func (d *DB) Rebind(q string) string {
	if d.Driver != "postgres" {
		return q
	}
	var b strings.Builder
	b.Grow(len(q) + 16)
	n := 0
	inQuote := false
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c == '\'' {
			inQuote = !inQuote
		}
		if c == '?' && !inQuote {
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func (d *DB) X(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return d.ExecContext(ctx, d.Rebind(q), args...)
}

func (d *DB) Q(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return d.QueryContext(ctx, d.Rebind(q), args...)
}

func (d *DB) Row(ctx context.Context, q string, args ...any) *sql.Row {
	return d.QueryRowContext(ctx, d.Rebind(q), args...)
}

// Like returns a case-insensitive pattern match of col against one ?
// argument built with Contains or Prefix, which escape the wildcards.
func (d *DB) Like(col string) string {
	op := "LIKE"
	if d.Driver == "postgres" {
		op = "ILIKE"
	}
	return col + " " + op + ` ? ESCAPE '\'`
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Contains is the pattern for "has q anywhere", with q taken literally.
func Contains(q string) string { return "%" + likeEscaper.Replace(q) + "%" }

// Prefix is the pattern for "starts with q", with q taken literally.
func Prefix(q string) string { return likeEscaper.Replace(q) + "%" }

// Fold returns an expression that prepares col for a spelling-tolerant match
// against FoldText of the search words: case, Arabic letter variants and
// diacritics are ignored.
func (d *DB) Fold(col string) string {
	if d.Driver == "postgres" {
		return "translate(lower(" + col + "), '" + foldFrom + foldDrop + "', '" + foldTo + "')"
	}
	return "hollr_fold(" + col + ")"
}

// FoldLike matches a folded col against one ? argument built with
// Contains(FoldText(q)).
func (d *DB) FoldLike(col string) string { return d.Fold(col) + ` LIKE ? ESCAPE '\'` }

// Tx runs fn inside a transaction.
func (d *DB) Tx(ctx context.Context, fn func(tx *Tx) error) error {
	stx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	tx := &Tx{Tx: stx, db: d}
	if err := fn(tx); err != nil {
		_ = stx.Rollback()
		return err
	}
	return stx.Commit()
}

type Tx struct {
	*sql.Tx
	db *DB
}

func (t *Tx) X(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return t.ExecContext(ctx, t.db.Rebind(q), args...)
}

func (t *Tx) Row(ctx context.Context, q string, args ...any) *sql.Row {
	return t.QueryRowContext(ctx, t.db.Rebind(q), args...)
}

func (t *Tx) Q(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return t.QueryContext(ctx, t.db.Rebind(q), args...)
}

var enc = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// NewID returns a 26 character, time sortable, URL safe id.
func NewID() string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixMilli())<<16)
	_, _ = rand.Read(b[6:])
	return enc.EncodeToString(b[:])
}

// Now returns the current time in unix milliseconds, the unit used for every
// timestamp column.
func Now() int64 { return time.Now().UnixMilli() }
