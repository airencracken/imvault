// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sqltrace opens a SQLite database through a driver that remembers
// every statement it is asked to run, so a test can ask SQLite how it planned
// the exact queries a page issued. It is test support and never part of the
// server.
package sqltrace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"modernc.org/sqlite"
)

// Statement is one query as it reached the driver.
type Statement struct {
	SQL  string
	Args []driver.NamedValue
}

// Recorder collects statements while it is recording.
type Recorder struct {
	mu        sync.Mutex
	on        bool
	collected []Statement
}

// Start clears what was recorded and begins recording.
func (r *Recorder) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on, r.collected = true, nil
}

// Stop ends recording and returns what was recorded.
func (r *Recorder) Stop() []Statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on = false
	out := r.collected
	r.collected = nil
	return out
}

func (r *Recorder) add(query string, args []driver.NamedValue) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.on {
		r.collected = append(r.collected, Statement{SQL: query, Args: append([]driver.NamedValue(nil), args...)})
	}
}

// DSN is the connection string the server uses for the database at path,
// with the same pragmas.
func DSN(path string) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
}

// Open returns a single-connection database handle on dsn whose statements
// go to rec, configured the way the server's own handle is.
func Open(dsn string, rec *Recorder) *sql.DB {
	db := sql.OpenDB(connector{dsn: dsn, rec: rec})
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	return db
}

type connector struct {
	dsn string
	rec *Recorder
}

func (c connector) Connect(context.Context) (driver.Conn, error) {
	inner, err := (&sqlite.Driver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &conn{inner: inner, rec: c.rec}, nil
}

func (c connector) Driver() driver.Driver { return &sqlite.Driver{} }

type conn struct {
	inner driver.Conn
	rec   *Recorder
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var (
		st  driver.Stmt
		err error
	)
	if p, ok := c.inner.(driver.ConnPrepareContext); ok {
		st, err = p.PrepareContext(ctx, query)
	} else {
		st, err = c.inner.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &stmt{Stmt: st, query: query, rec: c.rec}, nil
}

func (c *conn) Close() error { return c.inner.Close() }

func (c *conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.inner.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return nil, fmt.Errorf("sqltrace: driver cannot begin with options")
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.rec.add(query, args)
	q, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return q.QueryContext(ctx, query, args)
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.rec.add(query, args)
	e, ok := c.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return e.ExecContext(ctx, query, args)
}

func (c *conn) CheckNamedValue(v *driver.NamedValue) error {
	if checker, ok := c.inner.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(v)
	}
	return driver.ErrSkip
}

func (c *conn) ResetSession(ctx context.Context) error {
	if r, ok := c.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

type stmt struct {
	driver.Stmt
	query string
	rec   *Recorder
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.rec.add(s.query, args)
	if e, ok := s.Stmt.(driver.StmtExecContext); ok {
		return e.ExecContext(ctx, args)
	}
	return nil, fmt.Errorf("sqltrace: statement cannot execute with a context")
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.rec.add(s.query, args)
	if q, ok := s.Stmt.(driver.StmtQueryContext); ok {
		return q.QueryContext(ctx, args)
	}
	return nil, fmt.Errorf("sqltrace: statement cannot query with a context")
}

// Plan asks SQLite how it would run a recorded read, one line per step with
// nesting shown by indentation. Writes and statements that cannot be
// explained return nil.
func Plan(ctx context.Context, db *sql.DB, st Statement) ([]string, error) {
	head := strings.ToUpper(strings.TrimSpace(st.SQL))
	if !strings.HasPrefix(head, "SELECT") && !strings.HasPrefix(head, "WITH") {
		return nil, nil
	}
	args := make([]any, len(st.Args))
	for i, a := range st.Args {
		args[i] = a.Value
	}
	rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+st.SQL, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	depth := map[int]int{}
	var lines []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			return nil, err
		}
		depth[id] = depth[parent] + 1
		lines = append(lines, strings.Repeat("  ", depth[id]-1)+detail)
	}
	return lines, rows.Err()
}

var scanLine = regexp.MustCompile(`^\s*SCAN (\w+)(.*)$`)

// FullScans returns the plan lines that read every row of one of the named
// tables or aliases without an index to narrow them.
func FullScans(plan []string, tables ...string) []string {
	watched := map[string]bool{}
	for _, t := range tables {
		watched[t] = true
	}
	var out []string
	for _, line := range plan {
		m := scanLine.FindStringSubmatch(line)
		if m == nil || !watched[m[1]] {
			continue
		}
		if !strings.Contains(m[2], "USING") {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

// Compact collapses whitespace so a query fits on one line of a report.
func Compact(query string) string {
	return strings.Join(strings.Fields(query), " ")
}
