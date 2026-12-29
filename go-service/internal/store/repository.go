package store

import (
	"context"
	"database/sql"
	"errors"

	"archivecenter2/goservice/internal/memory"
)

// MemoryRepository owns revision writes and bounded, consistent reads. Delivery
// policy remains in Deliver; a snapshot never creates jobs or records traces.
type MemoryRepository interface {
	ApplyRevision(Job, Generation) ([]string, error)
	RetractRevision(memory.Source) error
	OpenSnapshot(context.Context, string, Through) (*Snapshot, error)
}

// Through is an inclusive local logical-turn cutoff, including turn zero.
// It bounds story time, not wall-clock history of edits to that story.
type Through int

func (d *DB) ApplyRevision(j Job, g Generation) ([]string, error) { return d.SaveGeneration(j, g) }
func (d *DB) RetractRevision(src memory.Source) error             { return d.RemakeGeneration(src) }

type sqlBackend interface {
	Begin() (*sql.Tx, error)
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	Exec(string, ...any) (sql.Result, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	Conn(context.Context) (*sql.Conn, error)
	Ping() error
	Close() error
	SetMaxIdleConns(int)
	SetMaxOpenConns(int)
}

// Reads use the pinned transaction; writes are also forbidden by MariaDB's
// READ ONLY transaction. No pool or extra connection can escape the snapshot.
type snapshotSQL struct {
	tx *sql.Tx
}

func (s snapshotSQL) Query(q string, a ...any) (*sql.Rows, error) { return s.tx.Query(q, a...) }
func (s snapshotSQL) QueryRow(q string, a ...any) *sql.Row        { return s.tx.QueryRow(q, a...) }
func (s snapshotSQL) QueryContext(c context.Context, q string, a ...any) (*sql.Rows, error) {
	return s.tx.QueryContext(c, q, a...)
}
func (s snapshotSQL) QueryRowContext(c context.Context, q string, a ...any) *sql.Row {
	return s.tx.QueryRowContext(c, q, a...)
}
func (s snapshotSQL) ExecContext(c context.Context, q string, a ...any) (sql.Result, error) {
	return s.tx.ExecContext(c, q, a...)
}
func (s snapshotSQL) Exec(q string, a ...any) (sql.Result, error)              { return s.tx.Exec(q, a...) }
func (s snapshotSQL) Begin() (*sql.Tx, error)                                  { return nil, errors.New("snapshot is read only") }
func (s snapshotSQL) BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error) { return s.Begin() }
func (s snapshotSQL) Conn(context.Context) (*sql.Conn, error) {
	return nil, errors.New("snapshot connection is private")
}
func (s snapshotSQL) Close() error        { return s.tx.Rollback() }
func (s snapshotSQL) Ping() error         { var one int; return s.tx.QueryRow(`SELECT 1`).Scan(&one) }
func (s snapshotSQL) SetMaxIdleConns(int) {}
func (s snapshotSQL) SetMaxOpenConns(int) {}

// Snapshot holds one repeatable-read transaction until Close. Its scope stays
// private so callers cannot append future turns or enable an ineligible job.
type Snapshot struct {
	db    *DB
	tx    *sql.Tx
	scope []memory.ScopedTurn
}

func (d *DB) OpenSnapshot(ctx context.Context, chat string, through Through) (*Snapshot, error) {
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			tx.Rollback()
		}
	}()
	s, found, err := loadSessionOn(tx, chat)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, sql.ErrNoRows
	}
	var confirmedLater bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM lifecycle_events WHERE session_key=? AND turn_id=? AND kind='turn_confirmed' AND detail='next_input')`, chat, int(through)).Scan(&confirmedLater); err != nil {
		return nil, err
	}
	var scope []memory.ScopedTurn
	for _, t := range memory.ScopeOf(s) {
		if !t.Past && t.OwnSource().Turn > int(through) {
			continue
		}
		if !t.Confirmed || (!t.Past && t.OwnSource().Turn == int(through) && confirmedLater) {
			src := t.Source
			src.Session = ""
			t = memory.ScopedTurn{Source: src, Off: t.Off, Past: t.Past}
		}
		scope = append(scope, t)
	}
	ok = true
	return &Snapshot{db: &DB{sql: snapshotSQL{tx: tx}}, tx: tx, scope: scope}, nil
}
func (s *Snapshot) Close() error { return s.tx.Rollback() }
func (s *Snapshot) Known() (memory.Known, error) {
	k, _, e := s.db.knownScope(memory.On(s.scope), true)
	return k, e
}
func (s *Snapshot) Deliver(req DeliveryRequest) (Delivery, error) { return s.db.Deliver(s.scope, req) }

var _ MemoryRepository = (*DB)(nil)
