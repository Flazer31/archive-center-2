package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/go-sql-driver/mysql"
)

const SchemaVersionV20 = 20

// OpenOptions configures the database open and legacy migration handoff.
type OpenOptions struct {
	LegacyHandoffPending bool
	BlockLegacyMigration bool
	// WrapConnector instruments the runtime connection pool. The separate
	// migration pool uses the unwrapped MariaDB driver.
	WrapConnector func(driver.Connector) driver.Connector
}

var ErrLegacyMigrationPending = errors.New("database migration to 2.0 is pending")

type v20Index struct{ table, name, ddl string }

var v20SessionIndexes = []v20Index{
	{"name_relations", "by_session", `CREATE INDEX IF NOT EXISTS by_session ON name_relations (session_key)`},
	{"scenes", "by_session", `CREATE INDEX IF NOT EXISTS by_session ON scenes (session_key)`},
	{"scene_marks", "by_session", `CREATE INDEX IF NOT EXISTS by_session ON scene_marks (session_key)`},
}

func schemaVersion(ctx context.Context, db *sql.DB) (int, sql.NullInt64, bool, error) {
	var version int
	var from sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT schema_version,migrated_from FROM ac2_schema_meta WHERE id=1`).Scan(&version, &from)
	var missing *mysql.MySQLError
	if errors.Is(err, sql.ErrNoRows) || (errors.As(err, &missing) && missing.Number == 1146) {
		return 0, from, false, nil
	}
	return version, from, err == nil, err
}

// MigrateToV20 is the one-time converter. The updater owns the pre-migration
// physical backup and exclusive backend lock. The schema lock also serializes
// standalone database opens.
func MigrateToV20(ctx context.Context, dsn string, opts OpenOptions) error {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var locked int
	if err = conn.QueryRowContext(ctx, `SELECT GET_LOCK(CONCAT(DATABASE(),':ac2-schema'),60)`).Scan(&locked); err != nil {
		return err
	}
	if locked != 1 {
		return errors.New("schema migration lock unavailable")
	}
	defer conn.ExecContext(context.Background(), `DO RELEASE_LOCK(CONCAT(DATABASE(),':ac2-schema'))`)
	version, previous, marked, err := schemaVersion(ctx, db)
	if err != nil {
		return err
	}
	if version == SchemaVersionV20 {
		// A stamped database can predate additive tables. Install those
		// before inspecting indexes and columns on existing tables.
		for _, q := range schemaV20[1:] {
			if strings.HasPrefix(q, "CREATE TABLE IF NOT EXISTS ") {
				if _, err := db.ExecContext(ctx, q); err != nil {
					return fmt.Errorf("schema v20: %w", err)
				}
			}
		}
		for _, q := range schemaV20[1:] {
			if strings.HasPrefix(q, "CREATE INDEX IF NOT EXISTS ") {
				if _, err := db.ExecContext(ctx, q); err != nil {
					return fmt.Errorf("schema v20: %w", err)
				}
			}
		}
		var obsolete bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='embedding_models' AND (column_name IN ('provider','deployment','preprocess','doc_version') OR (column_name='space_key' AND column_default IS NULL)))`).Scan(&obsolete); err != nil {
			return err
		}
		if obsolete {
			if _, err := db.ExecContext(ctx, `ALTER TABLE embedding_models MODIFY space_key VARCHAR(191) NOT NULL DEFAULT '', DROP COLUMN IF EXISTS provider, DROP COLUMN IF EXISTS deployment, DROP COLUMN IF EXISTS preprocess, DROP COLUMN IF EXISTS doc_version`); err != nil {
				return err
			}
		}
		for _, index := range v20SessionIndexes {
			var exists bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name=? AND index_name=?)`, index.table, index.name).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				if _, err := db.ExecContext(ctx, index.ddl); err != nil {
					return err
				}
			}
		}
		if err := ensureGrantOrigin(ctx, db); err != nil {
			return err
		}
		if err := ensureJobCacheTokens(ctx, db); err != nil {
			return err
		}
		// Wave 1.1 databases can still have inline trace payloads.
		var staged bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='delivery_traces' AND column_name='trace')`).Scan(&staged); err != nil || !staged {
			return err
		}
		for _, q := range schemaV20[1:] {
			if _, err := db.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return convertLegacyV20(ctx, db)
	}
	if version > SchemaVersionV20 {
		return fmt.Errorf("unsupported database schema %d", version)
	}
	legacy := previous.Valid
	if !marked {
		if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND LEFT(table_name,8)<>'ac16bak_' AND table_name<>'ac2_schema_meta')`).Scan(&legacy); err != nil {
			return err
		}
	}
	if legacy && (opts.LegacyHandoffPending || opts.BlockLegacyMigration) {
		return ErrLegacyMigrationPending
	}
	if legacy {
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='ac2_schema')`).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errors.New("legacy schema table ac2_schema missing; upgrade through 1.11 first")
		}
		var complete, backed bool
		if err := db.QueryRowContext(ctx, `SELECT complete,backup_done FROM ac2_schema WHERE version=16`).Scan(&complete, &backed); err != nil {
			return fmt.Errorf("legacy schema 1.6 completion required: %w", err)
		}
		if !complete {
			if !backed {
				return errors.New("legacy schema 1.6 backup incomplete")
			}
			if err := finish16(db); err != nil {
				return err
			}
		}
	}
	var from any
	if legacy {
		from = 16
	}
	if !marked {
		if _, err = db.ExecContext(ctx, schemaV20[0]); err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, `INSERT INTO ac2_schema_meta(id,schema_version,migrated_from,migrated_at) VALUES (1,0,?,UTC_TIMESTAMP(6))`, from); err != nil {
			return err
		}
	}
	for _, q := range schemaV20[1:] {
		if _, err = db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("schema v20: %w", err)
		}
	}
	if legacy {
		for _, index := range v20SessionIndexes {
			if _, err = db.ExecContext(ctx, index.ddl); err != nil {
				return fmt.Errorf("legacy indexes: %w", err)
			}
		}
		if err = convertLegacyV20(ctx, db); err != nil {
			return err
		}
	}
	_, err = db.ExecContext(ctx, `UPDATE ac2_schema_meta SET schema_version=?,migrated_at=UTC_TIMESTAMP(6) WHERE id=1`, SchemaVersionV20)
	return err
}

func convertLegacyV20(ctx context.Context, db *sql.DB) error {
	// Legacy 1.6 through 1.11 databases can lack later columns. ADD IF NOT
	// EXISTS also allows resuming an interrupted copy before the final stamp.
	changes := []string{
		`ALTER TABLE memories ADD COLUMN IF NOT EXISTS doc_revision BIGINT NOT NULL DEFAULT 1`,
		`ALTER TABLE turn_members ADD COLUMN IF NOT EXISTS cut BOOL NOT NULL DEFAULT FALSE`,
		`ALTER TABLE response_rows ADD COLUMN IF NOT EXISTS cut BOOL NOT NULL DEFAULT FALSE`,
		`ALTER TABLE pending_observation_scrubs ADD COLUMN IF NOT EXISTS max_obs_id BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE gen_jobs ADD COLUMN IF NOT EXISTS parent_job BIGINT NULL, ADD COLUMN IF NOT EXISTS elapsed_days BIGINT NULL, ADD COLUMN IF NOT EXISTS story_date VARCHAR(32) NULL, ADD COLUMN IF NOT EXISTS request_sha256 CHAR(64) NULL, ADD COLUMN IF NOT EXISTS prompt_tokens BIGINT NULL, ADD COLUMN IF NOT EXISTS output_tokens BIGINT NULL`,
		`ALTER TABLE memories ADD COLUMN IF NOT EXISTS origin_job BIGINT NULL, ADD COLUMN IF NOT EXISTS read_words LONGTEXT NULL, ADD COLUMN IF NOT EXISTS hold VARCHAR(8) NOT NULL DEFAULT '', ADD COLUMN IF NOT EXISTS logical_id VARCHAR(64) NOT NULL DEFAULT '', ADD COLUMN IF NOT EXISTS revision_seq INT NOT NULL DEFAULT 1, MODIFY mode VARCHAR(500) NOT NULL DEFAULT '', MODIFY status VARCHAR(500) NOT NULL DEFAULT '', MODIFY owner VARCHAR(500) NOT NULL DEFAULT '', MODIFY scene VARCHAR(500) NOT NULL DEFAULT ''`,
		`ALTER TABLE names ADD COLUMN IF NOT EXISTS person_uid VARCHAR(64) NOT NULL DEFAULT '', MODIFY type VARCHAR(500) NOT NULL DEFAULT ''`,
		`ALTER TABLE name_relations MODIFY how VARCHAR(500) NOT NULL DEFAULT ''`,
		`ALTER TABLE awareness MODIFY via LONGTEXT NOT NULL DEFAULT '', MODIFY extent LONGTEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE scene_marks MODIFY scene VARCHAR(500) NOT NULL`,
		`ALTER TABLE links MODIFY rel VARCHAR(500) NOT NULL`,
		`ALTER TABLE scenes ADD COLUMN IF NOT EXISTS detail LONGTEXT NULL, ADD COLUMN IF NOT EXISTS origin_job BIGINT NULL`,
		`ALTER TABLE gen_grants ADD COLUMN IF NOT EXISTS source_key VARCHAR(64) NULL`,
		`ALTER TABLE body_events ADD COLUMN IF NOT EXISTS episode_id VARCHAR(64) NOT NULL DEFAULT ''`,
		`ALTER TABLE embedding_models ADD COLUMN IF NOT EXISTS space_key VARCHAR(191) NOT NULL DEFAULT ''`,
		`ALTER TABLE embedding_models MODIFY space_key VARCHAR(191) NOT NULL DEFAULT '', DROP COLUMN IF EXISTS provider, DROP COLUMN IF EXISTS deployment, DROP COLUMN IF EXISTS preprocess, DROP COLUMN IF EXISTS doc_version`,
		`ALTER TABLE names MODIFY name LONGTEXT NOT NULL`,
		`ALTER TABLE name_relations MODIFY same_as LONGTEXT NOT NULL`,
		`ALTER TABLE memories MODIFY about LONGTEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE memory_was MODIFY target LONGTEXT NOT NULL`,
		`ALTER TABLE mentions MODIFY target LONGTEXT NOT NULL`,
		`ALTER TABLE awareness MODIFY target LONGTEXT NOT NULL, MODIFY who LONGTEXT NOT NULL, MODIFY from_who LONGTEXT NOT NULL DEFAULT '', MODIFY ref LONGTEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE links MODIFY from_ref LONGTEXT NOT NULL, MODIFY to_ref LONGTEXT NOT NULL`,
		`ALTER TABLE body_events MODIFY who LONGTEXT NOT NULL`,
		`ALTER TABLE name_ref_changes MODIFY origin_ref LONGTEXT NOT NULL, MODIFY before_ref LONGTEXT NOT NULL, MODIFY after_ref LONGTEXT NOT NULL`,
	}
	for _, q := range changes {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("legacy columns: %w", err)
		}
	}
	if err := migrateLegacyEmbeddingModels(ctx, db); err != nil {
		return err
	}
	var modelPrimary bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='embedding_models' AND index_name='PRIMARY' AND column_name='model')`).Scan(&modelPrimary); err != nil {
		return err
	}
	if modelPrimary {
		if _, err := db.ExecContext(ctx, `ALTER TABLE embedding_models DROP PRIMARY KEY, ADD PRIMARY KEY(space_key), ADD INDEX IF NOT EXISTS by_model(model,dim)`); err != nil {
			return err
		}
	}
	vectorRows, err := db.QueryContext(ctx, `SELECT table_name FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name REGEXP '^embedding_vectors_[0-9]+$' AND column_name='model'`)
	if err != nil {
		return err
	}
	var vectorTables []string
	for vectorRows.Next() {
		var name string
		if err := vectorRows.Scan(&name); err != nil {
			vectorRows.Close()
			return err
		}
		vectorTables = append(vectorTables, name)
	}
	err = vectorRows.Err()
	vectorRows.Close()
	if err != nil {
		return err
	}
	for _, table := range vectorTables {
		dim := strings.TrimPrefix(table, "embedding_vectors_")
		if _, err := db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS space_key VARCHAR(191) NULL`); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `UPDATE `+table+` SET space_key=CONCAT('legacy:',SHA2(CONCAT(model,':',?),256))`, dim); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `ALTER TABLE `+table+` DROP PRIMARY KEY, DROP COLUMN model, MODIFY space_key VARCHAR(191) NOT NULL, ADD PRIMARY KEY(space_key,text_hash)`); err != nil {
			return err
		}
	}
	var hasPayload bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='gen_jobs' AND column_name='request')`).Scan(&hasPayload); err != nil {
		return err
	}
	if hasPayload {
		if err := migrateMarks16(db, true); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO gen_job_payloads(job_id,request,read_items,response,unread_answers,notes)
			SELECT job_id,request,read_items,response,unread_answers,notes FROM gen_jobs ON DUPLICATE KEY UPDATE request=VALUES(request),read_items=VALUES(read_items),response=VALUES(response),unread_answers=VALUES(unread_answers),notes=VALUES(notes)`); err != nil {
			return err
		}
		var different int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id WHERE p.job_id IS NULL OR NOT (BINARY j.request <=> BINARY p.request AND BINARY j.read_items <=> BINARY p.read_items AND BINARY j.response <=> BINARY p.response AND BINARY j.unread_answers <=> BINARY p.unread_answers AND BINARY j.notes <=> BINARY p.notes)`).Scan(&different); err != nil {
			return err
		}
		if different != 0 {
			return fmt.Errorf("payload copy mismatch: %d jobs", different)
		}
		if _, err := db.ExecContext(ctx, `UPDATE gen_jobs SET request_sha256=CASE WHEN LEFT(request,?)=? OR LEFT(response,?)=? THEN NULL ELSE SHA2(request,256) END`,
			len(removedMark), removedMark, len(removedMark), removedMark); err != nil {
			return err
		}
		// Rebuild as part of the drop so instant DDL cannot retain the old payload pages.
		if _, err := db.ExecContext(ctx, `ALTER TABLE gen_jobs DROP COLUMN request, DROP COLUMN read_items, DROP COLUMN response, DROP COLUMN unread_answers, DROP COLUMN notes, FORCE`); err != nil {
			return err
		}
	}
	// A legacy scrub retained only fingerprints of the request/answer.
	// Clear the remaining payload text on precisely those retired jobs.
	if _, err := db.ExecContext(ctx, `UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id
		SET p.read_items=NULL,p.notes=NULL,j.request_sha256=NULL WHERE LEFT(p.request,?)=? OR LEFT(p.response,?)=?`,
		len(removedMark), removedMark, len(removedMark), removedMark); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE delivery_traces ADD COLUMN IF NOT EXISTS row_total INT NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	var hasTrace bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='delivery_traces' AND column_name='trace')`).Scan(&hasTrace); err != nil {
		return err
	}
	if hasTrace {
		if _, err := db.ExecContext(ctx, `INSERT INTO delivery_trace_details(trace_id,block,trace) SELECT id,block,trace FROM delivery_traces ON DUPLICATE KEY UPDATE block=VALUES(block),trace=VALUES(trace)`); err != nil {
			return err
		}
		var different int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_traces d LEFT JOIN delivery_trace_details x ON x.trace_id=d.id WHERE x.trace_id IS NULL OR NOT (BINARY d.block <=> BINARY x.block AND BINARY d.trace <=> BINARY x.trace)`).Scan(&different); err != nil {
			return err
		}
		if different != 0 {
			return fmt.Errorf("delivery trace copy mismatch: %d", different)
		}
		if err := backfillDeliveryOutcomes(ctx, db); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `ALTER TABLE delivery_traces DROP COLUMN block, DROP COLUMN trace, FORCE`); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`UPDATE memories SET logical_id=CONCAT('M',id) WHERE logical_id=''`,
		`UPDATE names SET person_uid=CONCAT('P-',id) WHERE person_uid=''`,
		`UPDATE body_events SET episode_id=CONCAT('E-',id) WHERE kind='pregnancy_confirmed' AND episode_id=''`,
		`UPDATE memories SET origin_job=job_id WHERE origin_job IS NULL`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if err := backfillEffectUIDs(ctx, db); err != nil {
		return err
	}
	var mirrorExists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='effects')`).Scan(&mirrorExists); err != nil {
		return err
	}
	if mirrorExists {
		var mismatches int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM effects e LEFT JOIN memories m ON m.id=e.memory_id
			WHERE m.id IS NULL OR JSON_EXTRACT(m.detail, CONCAT('$.effects[', e.k-1, ']')) IS NULL`).Scan(&mismatches); err != nil {
			return err
		}
		if mismatches != 0 {
			return fmt.Errorf("effect mirror has %d rows missing canonical detail", mismatches)
		}
	}
	// Confirm the surviving unique index can serve the same left-prefix lookup.
	var plan string
	if err := db.QueryRowContext(ctx, `EXPLAIN FORMAT=JSON SELECT job_id FROM gen_jobs FORCE INDEX (one_job_per_source) WHERE session_key='migration-probe' AND turn_id=1`).Scan(&plan); err != nil {
		return err
	}
	if !strings.Contains(plan, "one_job_per_source") {
		return fmt.Errorf("gen_jobs turn lookup lacks the surviving index")
	}
	for _, q := range []string{
		`ALTER TABLE gen_jobs DROP INDEX IF EXISTS by_turn`,
		`ALTER TABLE pending_observation_scrubs DROP COLUMN IF EXISTS bare_done`,
		`ALTER TABLE memories DROP COLUMN IF EXISTS imp, DROP COLUMN IF EXISTS slot, DROP COLUMN IF EXISTS aspect`,
		`DROP TABLE IF EXISTS effects`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Capture the original settings atomically with the legacy model keys, before
// a 2.0 settings save can change the endpoint. Resuming migration preserves
// the first captured provenance.
func migrateLegacyEmbeddingModels(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := captureLegacyEmbedProvenanceIfPresent(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE embedding_models SET space_key=CONCAT('legacy:',SHA2(CONCAT(model,':',dim),256)) WHERE space_key=''`); err != nil {
		return err
	}
	return tx.Commit()
}

func backfillDeliveryOutcomes(ctx context.Context, db *sql.DB) error {
	// Reuse the writer's projection, avoiding JSON_ARRAYAGG's server-side
	// group_concat_max_len limit for large legacy deliveries.
	var cursor int64
	for {
		var id int64
		var raw string
		err := db.QueryRowContext(ctx, `SELECT id,trace FROM delivery_traces WHERE id>? ORDER BY id LIMIT 1`, cursor).Scan(&id, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var trace []TraceRow
		if err := json.Unmarshal([]byte(raw), &trace); err != nil {
			return err
		}
		projection, err := candidateOutcomes(trace)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `UPDATE delivery_traces SET row_total=COALESCE(JSON_LENGTH(trace),0),
			summary=JSON_SET(summary,'$.candidate_outcomes',JSON_EXTRACT(?,'$')) WHERE id=?`, string(projection), id); err != nil {
			return err
		}
		cursor = id
	}
}
