package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"archivecenter2/goservice/internal/observe"
)

func TestRC5NegativeReadTimeoutUsesFormattedDSN(t *testing.T) {
	cfg, err := connConfig("root@tcp(127.0.0.1:1)/example?readTimeout=-1s")
	if err != nil {
		t.Fatal(err)
	}
	formatted := cfg.FormatDSN()
	parsed, err := mysql.ParseDSN(formatted)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReadTimeout != -time.Second || strings.Contains(formatted, "readTimeout=") || parsed.ReadTimeout != 0 {
		t.Fatalf("read timeout before formatting: %v, after formatting: %v", cfg.ReadTimeout, parsed.ReadTimeout)
	}

	t.Run("runtime pools", func(t *testing.T) {
		testDB(t)
		dsn := dbDSNForTest(t) + "&readTimeout=-1s"
		for _, observed := range []bool{false, true} {
			opts := OpenOptions{}
			wrapped := false
			if observed {
				opts.WrapConnector = func(conn driver.Connector) driver.Connector {
					wrapped = true
					return conn
				}
			}
			db, err := openDB(dsn, opts)
			if err != nil {
				t.Fatalf("observed=%t: open runtime pool: %v", observed, err)
			}
			t.Cleanup(func() { db.Close() })
			var got int
			if err := db.sql.QueryRow("SELECT 1").Scan(&got); err != nil || got != 1 || wrapped != observed {
				t.Fatalf("observed=%t: query after pool reuse: %d, wrapped=%t, err=%v", observed, got, wrapped, err)
			}
		}
	})
}

func TestMaxStatementTimeRuntimeVsDDL(t *testing.T) {
	for _, tc := range []struct {
		params, want string
	}{
		{"readTimeout=30s&writeTimeout=30s", "25"},
		{"readTimeout=1s", "0.8"},
		{"readTimeout=250ms", "0.2"},
		{"readTimeout=30s&max_statement_time=7.5", "7.5"},
		{"readTimeout=30s&max_statement_time=0", "0"},
		{"writeTimeout=30s", ""},
	} {
		t.Run(tc.params, func(t *testing.T) {
			cfg, err := connConfig("root@tcp(127.0.0.1:1)/example?" + tc.params)
			if err != nil {
				t.Fatal(err)
			}
			ddl, err := mysql.ParseDSN(maintenanceDSN(cfg))
			if err != nil {
				t.Fatal(err)
			}
			if ddl.ReadTimeout != 0 || ddl.WriteTimeout != 0 || ddl.Params["max_statement_time"] != "0" || ddl.Params["innodb_snapshot_isolation"] != "ON" {
				t.Fatalf("DDL timeout settings: read=%v write=%v params=%v", ddl.ReadTimeout, ddl.WriteTimeout, ddl.Params)
			}
			runtime, err := mysql.ParseDSN(cfg.FormatDSN())
			if err != nil {
				t.Fatal(err)
			}
			if got := runtime.Params["max_statement_time"]; got != tc.want {
				t.Fatalf("runtime max_statement_time = %q, want %q", got, tc.want)
			} else if got != "" {
				limit, err := strconv.ParseFloat(got, 64)
				if err != nil || limit >= runtime.ReadTimeout.Seconds() {
					t.Fatalf("runtime limit %q is not below %s", got, runtime.ReadTimeout)
				}
			}
		})
	}
	t.Run("MariaDB sessions", func(t *testing.T) {
		testDB(t) // owns the schema for the reopened runtime and maintenance pools
		cfg, err := mysql.ParseDSN(dbDSNForTest(t))
		if err != nil {
			t.Fatal(err)
		}
		delete(cfg.Params, "max_statement_time")
		for _, tc := range []struct {
			timeout time.Duration
			want    float64
		}{{30 * time.Second, 25}, {time.Second, 0.8}} {
			t.Run(tc.timeout.String(), func(t *testing.T) {
				cfg.ReadTimeout = tc.timeout
				db, err := Open(cfg.FormatDSN())
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				ddl, err := sql.Open("mysql", db.ddlDSN)
				if err != nil {
					t.Fatal(err)
				}
				defer ddl.Close()
				var runtime, maintenance float64
				if err := db.sql.QueryRow("SELECT @@SESSION.max_statement_time").Scan(&runtime); err != nil {
					t.Fatal(err)
				}
				if err := ddl.QueryRow("SELECT @@SESSION.max_statement_time").Scan(&maintenance); err != nil {
					t.Fatal(err)
				}
				if runtime != tc.want || maintenance != 0 {
					t.Fatalf("statement limits runtime=%v DDL=%v, want %v and 0", runtime, maintenance, tc.want)
				}
			})
		}
	})
}

func TestConnConfigPacketLimit(t *testing.T) {
	for _, tc := range []struct {
		name, dsn string
		want      int
	}{
		{"no query", "ac2@tcp(localhost:3306)/ac2", 0},
		{"unrelated query", "ac2@tcp(localhost:3306)/ac2?parseTime=true", 0},
		{"explicit default", "ac2@tcp(localhost:3306)/ac2?maxAllowedPacket=67108864&parseTime=true", 64 << 20},
		{"explicit override", "ac2@tcp(localhost:3306)/ac2?parseTime=true&maxAllowedPacket=16777216", 16 << 20},
		{"explicit discovery", "ac2@tcp(localhost:3306)/ac2?maxAllowedPacket=0", 0},
		{"password delimiters", "ac2:part/?maxAllowedPacket=67108864@tcp(localhost:3306)/ac2", 0},
		{"socket delimiters", "ac2@unix(/tmp/db?maxAllowedPacket=67108864)/ac2?maxAllowedPacket=1024", 1024},
		{"parameter value", "ac2@tcp(localhost:3306)/ac2?other=maxAllowedPacket=67108864", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := connConfig(tc.dsn)
			if err != nil || cfg.MaxAllowedPacket != tc.want {
				t.Fatalf("packet limit should be %d bytes, parse error: %v", tc.want, err)
			}
		})
	}
	var absent *DB
	if absent.MaxAllowedPacket() != 0 || (&DB{}).MaxAllowedPacket() != 0 {
		t.Fatal("unavailable packet limits must report zero")
	}
}

// Exercise the real RawSink transaction and prepared-statement error path.
type rawExecFailure struct {
	driver.Connector
	driver.Conn
	driver.Tx
	driver.Stmt
	err        error
	rolledBack bool
}

func (f *rawExecFailure) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *rawExecFailure) Prepare(string) (driver.Stmt, error)          { return f, nil }
func (f *rawExecFailure) Begin() (driver.Tx, error)                    { return f, nil }
func (f *rawExecFailure) NumInput() int                                { return 9 }
func (f *rawExecFailure) Exec([]driver.Value) (driver.Result, error)   { return nil, f.err }
func (f *rawExecFailure) Rollback() error                              { f.rolledBack = true; return nil }
func (f *rawExecFailure) Close() error                                 { return nil }

func TestRawSinkPacketError(t *testing.T) {
	const payload = "snapshot-payload-marker"
	record := rec(1, `{"hook":"load","text":"`+payload+`"}`)
	for _, tc := range []struct {
		name       string
		err        error
		limit      int64
		wantPacket bool
	}{
		{"driver", mysql.ErrPktTooLarge, 16 << 20, true},
		{"driver with unknown limit", mysql.ErrPktTooLarge, 0, true},
		{"server", &mysql.MySQLError{Number: 1153, Message: "packet too large"}, 16 << 20, true},
		{"server long data below limit", &mysql.MySQLError{
			Number:   1105,
			SQLState: [5]byte{'H', 'Y', '0', '0', '0'},
			Message:  "Parameter of prepared statement which is set through mysql_send_long_data() is longer than 'max_allowed_packet' bytes",
		}, int64(len(record.Event)) + 1, true},
		{"event at limit", errors.New("connection reset by peer"), int64(len(record.Event)), true},
		{"other error", errors.New("connection reset by peer"), 16 << 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := &rawExecFailure{err: tc.err}
			db := &DB{sql: sql.OpenDB(failure), maxAllowedPacket: tc.limit}
			defer db.Close()
			stored, err := (RawSink{DB: db}).Write([]observe.Record{record})
			if !errors.Is(err, tc.err) || len(stored) != 0 || !failure.rolledBack {
				t.Fatalf("write returned %v, stored %d, rolled back %t", err, len(stored), failure.rolledBack)
			}
			if got := strings.Contains(err.Error(), "raise MariaDB max_allowed_packet to 256M or higher"); got != tc.wantPacket ||
				strings.Contains(err.Error(), payload) || (!tc.wantPacket && err != tc.err) {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantPacket && !strings.HasPrefix(err.Error(), "max_allowed_packet exceeded") {
				t.Fatalf("missing packet error prefix: %v", err)
			}
			if tc.limit == 0 && !strings.Contains(err.Error(), "(event 0.0 MiB):") {
				t.Fatalf("unexpected size information for unknown limit: %v", err)
			}
			if tc.wantPacket && tc.limit == 16<<20 && !strings.Contains(err.Error(), "event 0.0 MiB, server 16.0 MiB") {
				t.Fatalf("missing size information: %v", err)
			}
		})
	}
}

// Needs a disposable MariaDB: AC2_TEST_MARIADB_DSN=user@tcp(127.0.0.1:port)/
// Each call creates and owns a unique schema, including across test processes.
func testDB(t *testing.T) *DB {
	t.Helper()
	base := os.Getenv("AC2_TEST_MARIADB_DSN")
	if base == "" {
		t.Skip("AC2_TEST_MARIADB_DSN not set")
	}
	cfg, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = ""
	boot, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { boot.Close() })
	name := "ac2_test_" + strings.ToLower(rand.Text())
	if _, err := boot.Exec("CREATE DATABASE " + name + " CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := boot.Exec("DROP DATABASE " + name); err != nil {
			t.Errorf("drop owned database %s: %v", name, err)
		}
	})
	cfg.DBName = name
	cfg.ParseTime = true
	dsn := cfg.FormatDSN()
	db, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	testDBDSNs.Store(t, dsn)
	t.Cleanup(func() { testDBDSNs.Delete(t) })
	return db
}

var testDBDSNs sync.Map // *testing.T -> isolated schema DSN

func dbDSNForTest(t *testing.T) string {
	t.Helper()
	dsn, ok := testDBDSNs.Load(t)
	if !ok {
		t.Fatal("testDB must be called before reopening the schema")
	}
	return dsn.(string)
}

func rec(seq uint64, ev string) observe.Record {
	return observe.Record{ReceivedAt: "2026-10-22T06:00:00.123456Z", ReceiveSeq: seq, PluginVersion: "0.0.3", Event: json.RawMessage(ev)}
}

func TestRawObservationsReadBackByteForByte(t *testing.T) {
	db := testDB(t)
	evs := []string{
		`{"boot_id":"b1","seq":1,"hook":"input","content":{"text":"한국어 입력 😀 \"따옴표\"\n줄바꿈"}}`,
		`{"hook":"gap","dropped_before":3}`,
		`{"boot_id":"b1","seq":2,"hook":"output","event_chat":{"rows":[]}}`,
	}
	sink := RawSink{DB: db}
	if _, err := sink.Write([]observe.Record{rec(1, evs[0]), rec(2, evs[1]), rec(3, evs[2])}); err != nil {
		t.Fatal(err)
	}
	got, err := db.RawAfter(0, 10)
	if err != nil || len(got) != 3 {
		t.Fatalf("read %d err %v", len(got), err)
	}
	for i, e := range got {
		if string(e.Event) != evs[i] {
			t.Fatalf("row %d changed:\n got %s\nwant %s", i, e.Event, evs[i])
		}
	}
	if got[0].Hook != "input" || got[1].Hook != "gap" {
		t.Fatalf("hooks %q %q", got[0].Hook, got[1].Hook)
	}
}

// A batch resent after a lost response must not double the events, and
// events without plugin order (gap records) are all kept.
func TestResentBatchStoredOnce(t *testing.T) {
	db := testDB(t)
	sink := RawSink{DB: db}
	batch := []observe.Record{rec(1, `{"boot_id":"b1","seq":1,"hook":"input"}`), rec(2, `{"hook":"gap","dropped_before":1}`)}
	for i := 0; i < 2; i++ {
		stored, err := sink.Write(batch)
		if err != nil {
			t.Fatal(err)
		}
		// only new records go on to the lifecycle pipeline
		if want := []int{2, 1}[i]; len(stored) != want {
			t.Fatalf("write %d returned %d new records, want %d", i, len(stored), want)
		}
	}
	got, _ := db.RawAfter(0, 10)
	if len(got) != 3 {
		t.Fatalf("want 1 input + 2 gaps, got %d", len(got))
	}
	if _, err := sink.Write([]observe.Record{rec(5, `{"boot_id":"b2","seq":1,"hook":"input"}`)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.RawAfter(0, 10); len(got) != 4 {
		t.Fatalf("same seq from another boot must be kept, got %d", len(got))
	}
}

// Every connection Open makes reads with snapshot isolation, whatever the
// server's default (MariaDB before 11.6.2 has it off): concurrent management
// writes rely on its conflict error to run again (againOnConflict).
func TestOpenReadsWithSnapshotIsolation(t *testing.T) {
	// the setting is asked for on every server (11.8 has it on already, so
	// the session read alone would not show it missing)
	if cfg, err := connConfig("root@tcp(127.0.0.1:1)/x"); err != nil || cfg.Params["innodb_snapshot_isolation"] != "ON" {
		t.Fatalf("connection settings: %v %v", cfg, err)
	}
	db := testDB(t)
	var packetLimit int64
	if err := db.sql.QueryRow(`SELECT @@max_allowed_packet`).Scan(&packetLimit); err != nil || packetLimit <= 0 || db.MaxAllowedPacket() != packetLimit {
		t.Fatalf("server packet limit = %d, stored = %d, error = %v", packetLimit, db.MaxAllowedPacket(), err)
	}
	// three connections held at once are three distinct connections
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		c, err := db.sql.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var v string
		if err := c.QueryRowContext(ctx, `SELECT @@session.innodb_snapshot_isolation`).Scan(&v); err != nil || v != "1" {
			t.Fatalf("connection %d: innodb_snapshot_isolation %q %v", i, v, err)
		}
	}
}

func TestW2C1BoundedPoolConcurrentReads(t *testing.T) {
	db := testDB(t)
	if got := db.sql.(*sql.DB).Stats().MaxOpenConnections; got != 12 {
		t.Fatalf("pool limit=%d", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const workers = 24
	result := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			for j := 0; j < 8; j++ {
				if _, err := db.ScopeRevisionMark(ctx, nil); err != nil {
					result <- err
					return
				}
				if _, _, err := db.LoadSession("chat:pool-fixture"); err != nil {
					result <- err
					return
				}
			}
			result <- nil
		}()
	}
	for i := 0; i < workers; i++ {
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("bounded pool concurrent work did not complete")
		}
	}
}

func TestW2C1ModelSettingsRevisionExcludesKeys(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	before, err := db.ScopeRevisionMark(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec("INSERT INTO settings(name,value) VALUES ('critic_key','fixture-secret')"); err != nil {
		t.Fatal(err)
	}
	key, err := db.ScopeRevisionMark(ctx, nil)
	if err != nil || key != before {
		t.Fatalf("secret changed revision: %v", err)
	}
	if _, err := db.sql.Exec("INSERT INTO settings(name,value) VALUES ('critic_model','changed-model')"); err != nil {
		t.Fatal(err)
	}
	model, err := db.ScopeRevisionMark(ctx, nil)
	if err != nil || model == key {
		t.Fatalf("model did not change revision: %v", err)
	}
	if err := db.SetPublisherPrompt("changed publisher prompt"); err != nil {
		t.Fatal(err)
	}
	prompt, err := db.ScopeRevisionMark(ctx, nil)
	if err != nil || prompt == model {
		t.Fatalf("prompt did not change revision: %v", err)
	}
}
