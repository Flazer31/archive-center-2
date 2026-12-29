package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
)

// ForgetVectors invalidates only the current model's selected document keys.
// Vectors are a shared text cache; other models are retained.
func (d *DB) ForgetVectors(model string, hashes []string) error {
	return d.ForgetVectorsContext(context.Background(), model, hashes)
}

func (d *DB) ForgetVectorsContext(ctx context.Context, model string, hashes []string) error {
	if ctx.Err() != nil || len(hashes) == 0 {
		return ctx.Err()
	}
	dim, err := d.embeddingDimensionContext(ctx, model)
	if err != nil || dim == 0 {
		return err
	}
	end := d.beginVectorWrite()
	defer end()
	space := embeddingSpaceKey(model, dim)
	query := fmt.Sprintf("DELETE FROM embedding_vectors_%d WHERE space_key=? AND text_hash IN (", dim)
	for batch := range slices.Chunk(hashes, 250) {
		if err := ctx.Err(); err != nil {
			return err
		}
		args := make([]any, 1, len(batch)+1)
		args[0] = space
		for _, hash := range batch {
			args = append(args, hash)
		}
		if _, err := d.sql.ExecContext(ctx, query+placeholders(len(batch))+")", args...); err != nil {
			return err
		}
	}
	return nil
}

// ResetData deletes application data in one transaction. Settings and the
// schema remain; access tokens and the sealing key are files, never touched.
func (d *DB) ResetData(ctx context.Context) error {
	end := d.beginVectorWrite()
	defer end()
	defer d.invalidateKnown() // after the commit
	db := d.sql
	if d.ddlDSN != "" {
		dedicated, err := sql.Open("mysql", d.ddlDSN)
		if err != nil {
			return err
		}
		dedicated.SetMaxOpenConns(1)
		defer dedicated.Close()
		db = dedicated
	}
	tables := []string{"memory_user_marks", "memory_revisions", "raw_observations", "pending_observation_scrubs", "logical_turns", "turn_members", "response_rows", "revisions", "session_branch", "branch_copies", "session_past", "session_progress", "lifecycle_events",
		"name_merges", "name_ref_changes", "gen_jobs", "names", "name_relations", "memories", "memory_was", "mentions", "awareness", "scenes", "scene_marks", "links", "embedding_models", "gen_grants", "gen_items", "search_words", "search_refs", "chat_labels", "delivery_traces"}
	// Dimension tables are created on first use, rather than in the schema.
	rows, err := db.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE()`)
	if err != nil {
		return err
	}
	var vectorTables []string
	vectorTable := regexp.MustCompile(`^embedding_vectors_[0-9]+$`)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		if vectorTable.MatchString(name) {
			vectorTables = append(vectorTables, name)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+quote16(table)); err != nil {
			return err
		}
	}
	if err := lifecycleRegistry().reset(ctx, tx); err != nil {
		return err
	}
	for _, table := range vectorTables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+quote16(table)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.vectorTableMu.Lock()
	clear(d.ensuredVectorTables)
	d.vectorTableMu.Unlock()
	return nil
}
