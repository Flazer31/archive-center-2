package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/observe"
)

type DB struct {
	sql              sqlBackend
	maxAllowedPacket int64
	// OnScopeLinksInvalidated runs after a scope change commits. Set it
	// before the DB is used by the worker or request handlers.
	OnScopeLinksInvalidated func(sessionKey string)
	// ddlDSN is the DSN without read and write timeouts, for reset and long index
	// builds (EnsureRawObservationIndexes). It holds credentials: never
	// logged or shown.
	ddlDSN string
	// a dropped reply's observations are cleared later, in small steps
	// (ProcessPendingObservationScrubs), not inside SaveSession
	asyncObservationScrub bool
	// the read memories kept between reads (known_cache.go) and the quantized
	// vectors (vector_int8.go); the zero value of each is ready to use
	known         knownCache
	vectors       vectorInt8Cache
	vectorEpoch   atomic.Uint64
	vectorWriteMu sync.Mutex
	vectorWriters int

	vectorTableMu       sync.Mutex
	ensuredVectorTables map[int]bool
}

// beginVectorWrite brackets writes whose commit can become visible before
// the writer returns. Both transitions invalidate overlapping vector reads.
func (d *DB) beginVectorWrite() func() {
	d.vectorWriteMu.Lock()
	d.vectorWriters++
	d.vectorEpoch.Add(1)
	d.vectorWriteMu.Unlock()
	return func() {
		d.vectorWriteMu.Lock()
		d.vectorWriters--
		d.vectorEpoch.Add(1)
		d.vectorWriteMu.Unlock()
	}
}

// SetAsyncObservationScrub sets whether SaveSession queues the clearing of
// dropped replies from the raw observations (on) or does it in its own
// transaction (off, the default). Set it before the DB is used.
func (d *DB) SetAsyncObservationScrub(on bool) { d.asyncObservationScrub = on }

// Open connects and applies the schema. Every connection reads with
// snapshot isolation (innodb_snapshot_isolation, ON by default from
// MariaDB 11.6.2): a write to rows another write changed since this
// transaction read them fails with 1020 and is run again (againOnConflict)
// instead of overwriting that change; 1.1 serves older servers that have
// the setting off.
//
// Its handle keeps no read memories (SetKnownCache) and no quantized vectors
// (SetVectorCache): it is for tools and tests, which write beside another
// handle or with their own SQL.
func Open(dsn string) (*DB, error) { return openDB(dsn, OpenOptions{}) }

// ProbeLegacyDatabase is the compatibility-only readiness check during the
// old runner's health handoff. It opens no application repository or schema.
func ProbeLegacyDatabase(dsn string) error {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Ping()
}

// OpenWithOptions is Open for the backend's own handle, which keeps quantized
// vectors (SetVectorCache): their keys are read from the database on every
// request.
//
// It also keeps read memories (SetKnownCache): every writer of stored items
// goes through this handle and calls invalidateKnown after its commit. A new
// writer has to do the same, or a read after it could give a memory as it was
// before.
func OpenWithOptions(dsn string, opts OpenOptions) (*DB, error) {
	d, err := openDB(dsn, opts)
	if err != nil {
		return nil, err
	}
	d.SetVectorCache(true)
	d.SetKnownCache(true)
	return d, nil
}

func openDB(dsn string, opts OpenOptions) (*DB, error) {
	cfg, err := connConfig(dsn)
	if err != nil {
		return nil, err
	}
	var db *sql.DB
	if opts.WrapConnector == nil {
		db, err = sql.Open("mysql", cfg.FormatDSN())
	} else {
		// The test observer uses the same DSN normalization as the runtime pool.
		formatted := cfg.FormatDSN()
		parsed, err := mysql.ParseDSN(formatted)
		if err != nil {
			return nil, err
		}
		connector, err := mysql.NewConnector(parsed)
		if err != nil {
			return nil, err
		}
		db = sql.OpenDB(opts.WrapConnector(connector))
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		var my *mysql.MySQLError
		if errors.As(err, &my) && my.Number == 1193 {
			// no such variable: a server older than the setting
			plain, perr := sql.Open("mysql", dsn)
			if perr == nil {
				var version string
				plain.QueryRow(`SELECT VERSION()`).Scan(&version)
				plain.Close()
				return nil, VersionError{version}
			}
		}
		return nil, err
	}
	var version string
	if err := db.QueryRow(`SELECT VERSION()`).Scan(&version); err != nil {
		db.Close()
		return nil, err
	}
	if err := checkMariaDBVersion(version); err != nil {
		db.Close()
		return nil, err
	}
	var maxAllowedPacket int64
	if err := db.QueryRow(`SELECT @@max_allowed_packet`).Scan(&maxAllowedPacket); err != nil {
		maxAllowedPacket = 0
	}
	if maxAllowedPacket > 0 && maxAllowedPacket < 64<<20 {
		log.Printf("MariaDB max_allowed_packet is %.1f MiB; set it to 256M or higher for large chat snapshots", float64(maxAllowedPacket)/(1<<20))
	}
	// The migration (backup, schema, 1.6 columns and marks) waits on single
	// statements longer than the DSN's read and write timeouts (the schema
	// lock waits up to 60 s, a copy or ALTER on a large table longer): it runs
	// on its own pool without them. The backup holds the lock connection and
	// its transaction at once, so the pool allows more than one connection.
	// The runtime pool keeps the DSN's timeouts.
	migDSN := maintenanceDSN(cfg)
	if err := MigrateToV20(context.Background(), migDSN, opts); err != nil {
		db.Close()
		return nil, err
	}
	return &DB{sql: db, ddlDSN: migDSN, maxAllowedPacket: maxAllowedPacket}, nil
}

// MaxAllowedPacket returns the server packet limit at startup in bytes, or zero when unavailable.
func (d *DB) MaxAllowedPacket() int64 {
	if d == nil {
		return 0
	}
	return d.maxAllowedPacket
}

// rawObservationIndexes are the raw_observations indexes 1.6 reads (the chat
// list's last observation time and the bare-row scans, issue #1). A new table
// is created with them; an older table gets them in the background
// (EnsureRawObservationIndexes), after the backend is ready.
var rawObservationIndexes = []string{"by_chat_received", "by_chat2_received", "by_bare_hook"}

// EnsureRawObservationIndexes adds the raw_observations indexes an older
// table lacks. Building them on a large table (1.9 GB in issue #1) takes
// long, so it runs on its own connection without the DSN's read and write
// timeouts; with all of them present it only reads the catalog.
func (d *DB) EnsureRawObservationIndexes(ctx context.Context) error {
	in := "(?" + strings.Repeat(",?", len(rawObservationIndexes)-1) + ")"
	args := []any{}
	for _, n := range rawObservationIndexes {
		args = append(args, n)
	}
	have, err := d.rawIDs(ctx, `SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics
		WHERE table_schema=DATABASE() AND table_name='raw_observations' AND index_name IN `+in, args...)
	if err != nil {
		return err
	}
	if len(have) == 1 && have[0] == int64(len(rawObservationIndexes)) {
		return nil
	}
	dsn := d.ddlDSN
	if dsn == "" {
		return errors.New("raw observation indexes: no connection settings")
	}
	ddl, err := sql.Open("mysql", dsn)
	if err != nil {
		return err
	}
	defer ddl.Close()
	ddl.SetMaxOpenConns(1)
	// One statement reads the table once.
	_, err = ddl.ExecContext(ctx, `ALTER TABLE raw_observations
		ADD INDEX IF NOT EXISTS by_chat_received (chat_id, received_at),
		ADD INDEX IF NOT EXISTS by_chat2_received (chat_id2, received_at),
		ADD INDEX IF NOT EXISTS by_bare_hook (hook, chat_id, chat_id2, id)`)
	return err
}

// connConfig is the connection every backend connection is made with:
// the DSN given, read with snapshot isolation (see Open).
func connConfig(dsn string) (*mysql.Config, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	// Match ParseDSN's delimiters because passwords and socket paths may contain '?'.
	_, params, _ := strings.Cut(dsn[strings.LastIndexByte(dsn, '/')+1:], "?")
	explicitPacketLimit := false
	for param := range strings.SplitSeq(params, "&") {
		if name, _, ok := strings.Cut(param, "="); ok && name == "maxAllowedPacket" {
			explicitPacketLimit = true
			break
		}
	}
	if !explicitPacketLimit {
		cfg.MaxAllowedPacket = 0
	}
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.Params["innodb_snapshot_isolation"] = "ON"
	if _, set := cfg.Params["max_statement_time"]; !set && cfg.ReadTimeout > 0 {
		if cfg.ReadTimeout < 6*time.Second {
			cfg.Params["max_statement_time"] = strconv.FormatFloat(cfg.ReadTimeout.Seconds()*0.8, 'f', -1, 64)
		} else {
			cfg.Params["max_statement_time"] = strconv.FormatInt(int64(cfg.ReadTimeout/time.Second)-5, 10)
		}
	}
	return cfg, nil
}

func maintenanceDSN(cfg *mysql.Config) string {
	migCfg := cfg.Clone() // Clone also copies the populated Params map.
	migCfg.ReadTimeout, migCfg.WriteTimeout = 0, 0
	migCfg.Params["max_statement_time"] = "0"
	return migCfg.FormatDSN()
}

// MinimumMariaDB names the oldest release of each MariaDB series served:
// the first with innodb_snapshot_isolation (MariaDB documentation), which
// also has JSON_TABLE reading a JSON object (10.6.9).
const MinimumMariaDB = "10.6.18, 10.11.8, 11.4.2"

// snapshotSince is the first patch of each series with
// innodb_snapshot_isolation (11.5.2: its source declares it; 11.5.1 not
// checked); 11.6 and later have it.
var snapshotSince = map[[2]int]int{{10, 6}: 18, {10, 11}: 8, {11, 0}: 6, {11, 1}: 5, {11, 2}: 4, {11, 4}: 2, {11, 5}: 2}

// VersionError is a MariaDB server older than MinimumMariaDB. It holds no
// credentials, so it may be shown as it is.
type VersionError struct{ Version string }

func (e VersionError) Error() string {
	return fmt.Sprintf("MariaDB %s or newer required; actual server version: %q", MinimumMariaDB, e.Version)
}

func checkMariaDBVersion(version string) error {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) >= 2 {
		major, majorErr := strconv.Atoi(parts[0])
		minor, minorErr := strconv.Atoi(parts[1])
		patch, patchErr := 0, error(nil) // "X.Y" alone: patch 0
		if len(parts) == 3 {
			digits := len(parts[2]) - len(strings.TrimLeft(parts[2], "0123456789"))
			patch, patchErr = strconv.Atoi(parts[2][:digits])
		}
		if majorErr == nil && minorErr == nil && patchErr == nil {
			if since, ok := snapshotSince[[2]int{major, minor}]; ok && patch >= since {
				return nil
			}
			if major > 11 || major == 11 && minor >= 6 {
				return nil
			}
		}
	}
	return VersionError{version}
}

// CheckMariaDBVersion is checkMariaDBVersion for a version read elsewhere
// (the start file reads the system server's "mariadbd --version").
func CheckMariaDBVersion(version string) error { return checkMariaDBVersion(version) }

func (d *DB) Close() error { return d.sql.Close() }

// RawSink stores observation records verbatim; it implements observe.Sink.
type RawSink struct{ DB *DB }

func (s RawSink) Ready() error { return s.DB.sql.Ping() }

// Write stores a batch in one transaction. A resent event (same boot_id and
// seq, after a lost response) is stored once. Batches of different chats are
// written at the same time, so one that meets another's lock runs again.
func (s RawSink) Write(records []observe.Record) ([]observe.Record, error) {
	return againOnConflict(func() ([]observe.Record, error) { return s.write(records) })
}

func (s RawSink) write(records []observe.Record) ([]observe.Record, error) {
	tx, err := s.DB.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT IGNORE INTO raw_observations
		(received_at, receive_seq, plugin_version, boot_id, seq, hook, chat_id, chat_id2, event) VALUES (?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	var stored []observe.Record
	for _, r := range records {
		boot, seq, hook, ids := ingest.RawEventFields(r.Event)
		at, err := time.Parse(time.RFC3339Nano, r.ReceivedAt)
		if err != nil {
			return nil, fmt.Errorf("received_at: %w", err)
		}
		var chat, chat2 *string
		if len(ids) > 0 {
			chat = &ids[0]
			if len(ids) > 1 {
				chat2 = &ids[1]
			}
		}
		res, err := stmt.Exec(at, r.ReceiveSeq, r.PluginVersion, boot, seq, hook, chat, chat2, string(r.Event))
		if err != nil {
			limit := s.DB.MaxAllowedPacket()
			var my *mysql.MySQLError
			isPacketErr := errors.Is(err, mysql.ErrPktTooLarge) ||
				(errors.As(err, &my) && my.Number == 1153) ||
				strings.Contains(strings.ToLower(err.Error()), "max_allowed_packet") ||
				(limit > 0 && int64(len(r.Event)) >= limit)
			if isPacketErr {
				eventMiB := float64(len(r.Event)) / (1 << 20)
				if limit > 0 {
					return nil, fmt.Errorf("max_allowed_packet exceeded (event %.1f MiB, server %.1f MiB): raise MariaDB max_allowed_packet to 256M or higher: %w",
						eventMiB, float64(limit)/(1<<20), err)
				}
				return nil, fmt.Errorf("max_allowed_packet exceeded (event %.1f MiB): raise MariaDB max_allowed_packet to 256M or higher: %w",
					eventMiB, err)
			}
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stored = append(stored, r)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return stored, nil
}

// RawTextsOf passes each stored event of a plugin chat, in receive order.
func (d *DB) RawTextsOf(chat string, fn func(json.RawMessage)) error {
	return d.each(`SELECT event FROM raw_observations WHERE chat_id=? OR chat_id2=? ORDER BY id`, []any{chat, chat}, func(rows *sql.Rows) error {
		var ev string
		if err := rows.Scan(&ev); err != nil {
			return err
		}
		fn(json.RawMessage(ev))
		return nil
	})
}

// RawEvent is one stored observation as read back.
type RawEvent struct {
	ID    int64
	Hook  string
	Event json.RawMessage
}

// RawAfter returns stored observations with id > after, in receive order.
func (d *DB) RawAfter(after int64, limit int) ([]RawEvent, error) {
	rows, err := d.sql.Query(`SELECT id, hook, event FROM raw_observations WHERE id > ? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RawEvent
	for rows.Next() {
		var e RawEvent
		var ev string
		if err := rows.Scan(&e.ID, &e.Hook, &ev); err != nil {
			return nil, err
		}
		e.Event = json.RawMessage(ev)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Raw observation retention (issue #1): the newest of each chat and of the
// observations without chat are kept, older ones deleted a few at a time.
const (
	DefaultKeepPerChat = 50
	DefaultKeepBare    = 200
	DefaultPruneLimit  = 200
)

// PruneRawObservations deletes at most deleteLimit raw observations older
// than the newest keepPerChat of their chat and than the newest keepBare
// observations without chat. A chat's observations are those naming it as
// chat_id or chat_id2 (as RawTextsOf reads them); a row naming two chats
// goes only when it is older than the newest of both. Each statement reads
// the indexes and deletes by id, so none waits long on a large table.
func (d *DB) PruneRawObservations(ctx context.Context, keepPerChat, keepBare, deleteLimit int) (int64, error) {
	if keepPerChat < 1 {
		keepPerChat = DefaultKeepPerChat
	}
	if keepBare < 1 {
		keepBare = DefaultKeepBare
	}
	if deleteLimit < 1 {
		deleteLimit = DefaultPruneLimit
	}
	var deleted int64
	// the observations without chat first
	cut, err := d.rawIDs(ctx, `SELECT id FROM raw_observations WHERE chat_id IS NULL AND chat_id2 IS NULL ORDER BY id DESC LIMIT 1 OFFSET ?`, keepBare-1)
	if err != nil {
		return 0, err
	}
	if len(cut) == 1 {
		ids, err := d.rawIDs(ctx, `SELECT id FROM raw_observations WHERE chat_id IS NULL AND chat_id2 IS NULL AND id<? ORDER BY id LIMIT ?`, cut[0], deleteLimit)
		if err != nil {
			return 0, err
		}
		n, err := d.deleteRaw(ctx, ids)
		deleted += n
		if err != nil {
			return deleted, err
		}
	}
	if deleted >= int64(deleteLimit) {
		return deleted, nil
	}
	chats, err := d.rawChats(ctx)
	if err != nil {
		return deleted, err
	}
	cuts := map[string]int64{}
	cutOf := func(chat string) (int64, error) {
		if c, ok := cuts[chat]; ok {
			return c, nil
		}
		c, err := d.rawChatCut(ctx, chat, keepPerChat)
		cuts[chat] = c
		return c, err
	}
	for _, chat := range chats {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		left := int64(deleteLimit) - deleted
		if left <= 0 {
			break
		}
		cut, err := cutOf(chat)
		if err != nil {
			return deleted, err
		}
		if cut == 0 {
			continue
		}
		type cand struct {
			id    int64
			other sql.NullString
		}

		var ids []int64
		var cursor int64
		for int64(len(ids)) < left {
			var cands []cand
			err = d.eachRawContext(ctx, `SELECT id, chat_id2 FROM raw_observations WHERE chat_id=? AND id>? AND id<? ORDER BY id LIMIT ?`, []any{chat, cursor, cut, left - int64(len(ids))}, func(r *sql.Rows) error {
				var c cand
				if err := r.Scan(&c.id, &c.other); err != nil {
					return err
				}
				cands = append(cands, c)
				return nil
			})
			if err != nil {
				return deleted, err
			}
			if len(cands) == 0 {
				break
			}
			for _, c := range cands {
				cursor = c.id
				if c.other.Valid && c.other.String != chat {
					oc, err := cutOf(c.other.String)
					if err != nil {
						return deleted, err
					}
					if c.id >= oc {
						continue // among the other chat's newest (oc 0: all of them)
					}
				}
				ids = append(ids, c.id)
			}
		}
		n, err := d.deleteRaw(ctx, ids)
		deleted += n
		if err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

// rawChatCut is the id of a chat's keep-th newest observation (chat_id or
// chat_id2): older ones may go. 0 when it has no more than keep.
func (d *DB) rawChatCut(ctx context.Context, chat string, keep int) (int64, error) {
	var newest []int64
	for _, col := range []string{"chat_id", "chat_id2"} {
		ids, err := d.rawIDs(ctx, `SELECT id FROM raw_observations WHERE `+col+`=? ORDER BY id DESC LIMIT ?`, chat, keep)
		if err != nil {
			return 0, err
		}
		newest = append(newest, ids...)
	}
	sort.Slice(newest, func(i, j int) bool { return newest[i] > newest[j] })
	newest = slices.Compact(newest)
	if len(newest) < keep {
		return 0, nil
	}
	return newest[keep-1], nil
}

// rawChats are the chats observations name as their first chat.
func (d *DB) rawChats(ctx context.Context) ([]string, error) {
	var out []string
	err := d.eachRawContext(ctx, `SELECT DISTINCT chat_id FROM raw_observations WHERE chat_id IS NOT NULL`, nil, func(r *sql.Rows) error {
		var c string
		if err := r.Scan(&c); err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

func (d *DB) rawIDs(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// deleteRaw deletes the observations with these ids in one short transaction.
func (d *DB) deleteRaw(ctx context.Context, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM raw_observations WHERE id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}

func (d *DB) eachRawContext(ctx context.Context, q string, args []any, fn func(*sql.Rows) error) error {
	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
