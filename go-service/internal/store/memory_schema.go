package store

import (
	"context"
	"database/sql"
)

// memorySchema holds the generated memory. Every row a
// generation job adds carries its job_id: a job belongs to one turn read at
// one source (input texts + response revisions), so when a reroll or an edit
// changes the turn's source, that job's contributions drop out of current
// reads and stay as history. Persistent ids are N<id> names, R<id> identity
// relations, M<id> memories, M<id>.<k> event effects, S<id> scenes and
// L<id> links.
var memorySchema = []string{
	`CREATE TABLE IF NOT EXISTS chat_spoiler_roles (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		name_ref VARCHAR(32) NOT NULL,
		KEY by_session(session_key), KEY by_ref(name_ref)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS prop_archives (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		title TEXT NOT NULL,
		kind VARCHAR(191) NOT NULL,
		secret BOOL NOT NULL,
		memory_id VARCHAR(64) NOT NULL,
		owner_ref VARCHAR(191) NOT NULL,
		created_at DATETIME(6) NOT NULL,
		updated_at DATETIME(6) NOT NULL,
		turn_id INT NOT NULL,
		turn_ord INT NOT NULL,
		job_id BIGINT NOT NULL,
		source_session VARCHAR(191) NOT NULL,
		source_turn INT NOT NULL,
		source_key VARCHAR(64) NOT NULL,
		inherited BOOL NOT NULL,
		row_role VARCHAR(16) NOT NULL,
		row_key VARCHAR(191) NOT NULL,
		revision_id VARCHAR(210) NOT NULL,
		span_unit VARCHAR(8) NOT NULL,
		span_start INT NOT NULL,
		span_end INT NOT NULL,
		content_hash CHAR(64) NOT NULL,
		KEY by_session_turn (session_key,turn_id,id), KEY by_owner (owner_ref,id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS name_merges (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		keep_ref VARCHAR(64) NOT NULL,
		merge_ref VARCHAR(64) NOT NULL,
		relation_id BIGINT NOT NULL,
		created_at DATETIME(6) NOT NULL,
		undone_at DATETIME(6) NULL,
		KEY by_session (session_key,id), KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS name_ref_changes (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		merge_id BIGINT NOT NULL,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		row_table VARCHAR(32) NOT NULL,
		row_id BIGINT NOT NULL,
		path VARCHAR(191) NOT NULL,
		origin_ref LONGTEXT NOT NULL,
		before_ref LONGTEXT NOT NULL,
		after_ref LONGTEXT NOT NULL,
		KEY by_row (row_table,row_id,path,id), KEY by_job (job_id),
		KEY by_merge (merge_id), KEY by_session (session_key)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS gen_jobs (
		job_id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		turn_id INT NOT NULL,
		source_key VARCHAR(64) NOT NULL,
		source LONGTEXT NOT NULL,          -- what the job read (memory.Source)
		state VARCHAR(16) NOT NULL,        -- requested | received | unreadable | done | failed
		attempts INT NOT NULL DEFAULT 0,   -- model calls started for this job
		next_at DATETIME(6) NULL,          -- after a failed call: no new call before this
		model VARCHAR(191) NOT NULL DEFAULT '',
		parent_job BIGINT NULL,
		story_date VARCHAR(32) NULL,
		request_sha256 CHAR(64) NULL,
		prompt_tokens BIGINT NULL,
		output_tokens BIGINT NULL,
		cache_read_tokens BIGINT NULL,     -- prompt cache; NULL = the provider reported none
		cache_write_tokens BIGINT NULL,
		cache_model_mixed TINYINT(1) NOT NULL DEFAULT 0, -- its calls were made by more than one model
		elapsed_days BIGINT NULL,           -- turn delta; NULL for legacy generations
		created_at DATETIME(6) NOT NULL,
		done_at DATETIME(6) NULL,
		UNIQUE KEY one_job_per_source (session_key, turn_id, source_key)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS names (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		person_uid VARCHAR(64) NOT NULL DEFAULT '',
		name LONGTEXT NOT NULL,
		type VARCHAR(500) NOT NULL DEFAULT '',
		q LONGTEXT NOT NULL,
		KEY by_session (session_key, name(100)),
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS name_relations (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		name_ref VARCHAR(64) NOT NULL,     -- N<id>
		same_as LONGTEXT NOT NULL,     -- N<id>, or the unresolved text
		how VARCHAR(500) NOT NULL DEFAULT '',
		q LONGTEXT NOT NULL,
		KEY by_session (session_key),
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS memories (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		kind VARCHAR(16) NOT NULL,
		body LONGTEXT NOT NULL,
		q LONGTEXT NOT NULL,
		about LONGTEXT NOT NULL DEFAULT '',
		mode VARCHAR(500) NOT NULL DEFAULT '',
		status VARCHAR(500) NOT NULL DEFAULT '',
		owner VARCHAR(500) NOT NULL DEFAULT '',
		scene VARCHAR(500) NOT NULL DEFAULT '',
		detail LONGTEXT NOT NULL,          -- the whole item with persistent ids (lossless)
		origin_job BIGINT NULL,
		logical_id VARCHAR(64) NOT NULL DEFAULT '',
		revision_seq INT NOT NULL DEFAULT 1,
		read_words LONGTEXT NULL,
		hold VARCHAR(8) NOT NULL DEFAULT '',
		doc_hash CHAR(64) NOT NULL DEFAULT '',
		doc_revision BIGINT NOT NULL DEFAULT 1,
		KEY by_session (session_key, id),
		KEY by_doc (doc_hash),
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS memory_was (
		memory_id BIGINT NOT NULL,
		ord INT NOT NULL,
		target LONGTEXT NOT NULL,      -- M<id>, M<id>.<k>, or the unresolved text
		PRIMARY KEY (memory_id, ord)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS mentions (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		target LONGTEXT NOT NULL,      -- the re-mentioned item
		q LONGTEXT NOT NULL,
		KEY by_target (session_key, target(64)),
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS awareness (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		target LONGTEXT NOT NULL,      -- memory, name, relation or link it applies to
		kind VARCHAR(16) NOT NULL,         -- knows | unaware | hide_from | allow_to
		who LONGTEXT NOT NULL,
		via LONGTEXT NOT NULL DEFAULT '',
		from_who LONGTEXT NOT NULL DEFAULT '',
		extent LONGTEXT NOT NULL DEFAULT '',
		part LONGTEXT NOT NULL,
		ref LONGTEXT NOT NULL DEFAULT '',
		q LONGTEXT NOT NULL,
		KEY by_target (session_key, target(64)),
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS scenes (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,            -- the job that opened it
		detail LONGTEXT NULL,
		origin_job BIGINT NULL,
		KEY by_session (session_key),
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS scene_marks (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		scene VARCHAR(500) NOT NULL,       -- S<id>, or the unresolved text
		change_kind VARCHAR(16) NOT NULL,  -- open | continue | close
		q LONGTEXT NOT NULL,
		KEY by_session (session_key),
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS links (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,
		from_ref LONGTEXT NOT NULL,
		rel VARCHAR(500) NOT NULL,
		to_ref LONGTEXT NOT NULL,
		q LONGTEXT NOT NULL,
		KEY by_job (job_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	// Direct-node management reads use endpoint PK cursors, independently
	// of generation job. Existing rows acquire the same lookup indexes.
	`CREATE INDEX IF NOT EXISTS detail_from ON links (from_ref(64), id)`,
	`CREATE INDEX IF NOT EXISTS detail_to ON links (to_ref(64), id)`,
	`CREATE INDEX IF NOT EXISTS detail_target ON awareness (target(64), id)`,
	`CREATE INDEX IF NOT EXISTS gen_jobs_state_source ON gen_jobs (state, source_key, job_id)`,
	`CREATE INDEX IF NOT EXISTS memories_job_kind ON memories (job_id, kind)`,
	`CREATE INDEX IF NOT EXISTS awareness_kind_job ON awareness (kind, job_id)`,
	`CREATE INDEX IF NOT EXISTS by_turn ON turn_members (session_key, turn_id, ord)`,
	`CREATE INDEX IF NOT EXISTS by_turn ON response_rows (session_key, turn_id, ord)`,
	// document vectors by model and document text (embeddings.go): each
	// model's dimension, the vectors (float32 bytes) in a table per dimension.
	// The same text is embedded once; a vector stays when its memory leaves
	// current reads (search filters by current jobs). Losing them loses no
	// memory.
	`CREATE TABLE IF NOT EXISTS embedding_models (
		model VARCHAR(191) NOT NULL,
		dim INT NOT NULL,
		space_key VARCHAR(191) NOT NULL DEFAULT '' PRIMARY KEY,
		KEY by_model (model,dim)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS memory_embedding_links (
		memory_id BIGINT NOT NULL,
		space_key VARCHAR(191) NOT NULL,
		doc_hash CHAR(64) NOT NULL,
		doc_revision BIGINT NOT NULL,
		PRIMARY KEY(memory_id,space_key),
		KEY by_hash(doc_hash),
		FOREIGN KEY(memory_id) REFERENCES memories(id) ON DELETE CASCADE
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	// one row per memory delivery (the request's input, the choice and every
	// candidate considered), kept so a delivery can be checked after a
	// restart; the latest deliveryTracesKept per chat are kept
	`CREATE TABLE IF NOT EXISTS delivery_traces (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		at DATETIME(6) NOT NULL,
		summary LONGTEXT NOT NULL,         -- JSON: input, window, ceilings, used, warning
		row_total INT NOT NULL DEFAULT 0,
		KEY by_session (session_key, id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	// History turns the user asked to make, bound to their requested source;
	// origin tells who asked (backfill21.go).
	`CREATE TABLE IF NOT EXISTS gen_grants (
		session_key VARCHAR(191) NOT NULL,
		turn_id INT NOT NULL,
		created_at DATETIME(6) NOT NULL,
		source_key VARCHAR(64) NULL,
		origin VARCHAR(32) NOT NULL DEFAULT '',
		PRIMARY KEY (session_key, turn_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	grantOriginDDL,    // a legacy table lacks it
	jobCacheTokensDDL, // so does a gen_jobs made before 2.2
	// which persistent id each new item of a job's parsed answer got (the
	// array and the item's place in it), so a later re-read of the same
	// stored answer can give a changed item its existing id
	`CREATE TABLE IF NOT EXISTS gen_items (
		job_id BIGINT NOT NULL,
		arr VARCHAR(16) NOT NULL,          -- entities | relations | memories | scenes | links
		pos INT NOT NULL,                  -- index in the parsed array
		temp_id LONGTEXT NOT NULL,         -- the id the model wrote, as written ('' if none)
		item_id VARCHAR(64) NOT NULL,      -- the persistent id issued
		PRIMARY KEY (job_id, arr, pos)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE INDEX IF NOT EXISTS by_item ON gen_items (item_id)`,
	// Large payloads have one owning job and are loaded only when needed.
	`CREATE TABLE IF NOT EXISTS gen_job_payloads (
		job_id BIGINT PRIMARY KEY,
		request LONGTEXT NULL,
		read_items LONGTEXT NULL,
		response LONGTEXT NULL,
		unread_answers LONGTEXT NULL,
		notes LONGTEXT NULL,
		FOREIGN KEY (job_id) REFERENCES gen_jobs(job_id) ON DELETE CASCADE
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS memory_user_marks (memory_id BIGINT PRIMARY KEY, session_key VARCHAR(191) NOT NULL, origin LONGTEXT NOT NULL, origin_key CHAR(64) NOT NULL, turn_id INT NOT NULL, edited BOOL NOT NULL DEFAULT FALSE, deleted BOOL NOT NULL DEFAULT FALSE, hold VARCHAR(8) NOT NULL DEFAULT '', KEY by_session(session_key)) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS memory_revisions (write_seq BIGINT AUTO_INCREMENT PRIMARY KEY, job_id BIGINT NOT NULL, parent_job BIGINT NULL, operation VARCHAR(16) NOT NULL, KEY by_job(job_id)) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS delivery_trace_details (
		trace_id BIGINT PRIMARY KEY,
		block LONGTEXT NOT NULL,
		trace LONGTEXT NOT NULL,
		FOREIGN KEY (trace_id) REFERENCES delivery_traces(id) ON DELETE CASCADE
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
}

func init() {
	schemaV20 = append(schemaV20, memorySchema...)
	schemaV20 = append(schemaV20, ltmSchema...)
}

var ltmSchema = []string{
	`CREATE TABLE IF NOT EXISTS scene_index (
		session_key VARCHAR(191) NOT NULL,
		visibility VARCHAR(6) NOT NULL,
		segment_id BIGINT NOT NULL,
		start_job BIGINT NOT NULL,
		end_job BIGINT NOT NULL,
		start_turn INT NOT NULL,
		end_turn INT NOT NULL,
		date_from VARCHAR(32) NOT NULL,
		date_to VARCHAR(32) NOT NULL,
		topic_key VARCHAR(64) NOT NULL,
		title_memory_id VARCHAR(64) NOT NULL,
		source_rev CHAR(64) NOT NULL,
		updated_at DATETIME(6) NOT NULL,
		PRIMARY KEY (session_key, visibility, segment_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE INDEX IF NOT EXISTS scene_index_by_turn ON scene_index (session_key, visibility, start_turn)`,
	`CREATE INDEX IF NOT EXISTS scene_index_by_topic ON scene_index (session_key, visibility, topic_key, start_turn)`,
	`CREATE TABLE IF NOT EXISTS ltm_sources (
		session_key VARCHAR(191) NOT NULL,
		source_kind VARCHAR(16) NOT NULL,
		source_id BIGINT NOT NULL,
		source_slot VARCHAR(8) NOT NULL,
		projection_kind VARCHAR(16) NOT NULL,
		projection_id BIGINT NOT NULL,
		PRIMARY KEY (session_key, source_kind, source_id, source_slot, projection_kind, projection_id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE INDEX IF NOT EXISTS ltm_sources_by_projection ON ltm_sources (session_key, projection_kind, projection_id)`,
	`CREATE INDEX IF NOT EXISTS ltm_sources_by_source ON ltm_sources (source_kind, source_id, session_key)`,
	`CREATE TABLE IF NOT EXISTS ltm_projection_meta (
		session_key VARCHAR(191) NOT NULL,
		projection_kind VARCHAR(16) NOT NULL,
		canonical_rev CHAR(64) NOT NULL,
		updated_at DATETIME(6) NOT NULL,
		PRIMARY KEY (session_key, projection_kind)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
}

const grantOriginDDL = `ALTER TABLE gen_grants ADD COLUMN IF NOT EXISTS origin VARCHAR(32) NOT NULL DEFAULT ''`

// ensureGrantOrigin adds who asked for a turn to a database already stamped
// 2.0, whose schema statements do not run again. The grants it holds get the
// empty origin; with the column there it only reads the catalog.
func ensureGrantOrigin(ctx context.Context, db *sql.DB) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='gen_grants' AND column_name='origin')`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := db.ExecContext(ctx, grantOriginDDL)
	return err
}

const jobCacheTokensDDL = `ALTER TABLE gen_jobs ADD COLUMN IF NOT EXISTS cache_read_tokens BIGINT NULL, ADD COLUMN IF NOT EXISTS cache_write_tokens BIGINT NULL, ADD COLUMN IF NOT EXISTS cache_model_mixed TINYINT(1) NOT NULL DEFAULT 0`

// ensureJobCacheTokens adds the prompt-cache counts (2.2) and whose they are
// to a database already stamped v20, as ensureGrantOrigin does. The jobs it
// holds read as not reported (NULL); an older backend does not name the
// columns.
func ensureJobCacheTokens(ctx context.Context, db *sql.DB) error {
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='gen_jobs' AND column_name IN ('cache_read_tokens','cache_write_tokens','cache_model_mixed')`).Scan(&columns); err != nil || columns == 3 {
		return err
	}
	_, err := db.ExecContext(ctx, jobCacheTokensDDL)
	return err
}
