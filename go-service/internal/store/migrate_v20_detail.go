package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
)

// Legacy backups survive normal open, migration and reset. Inspection and
// explicit cleanup are available to the maintenance caller.
func (d *DB) LegacyBackupTables(ctx context.Context) ([]string, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE() AND table_type='BASE TABLE' ORDER BY table_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if backupName.MatchString(name) {
			tables = append(tables, name)
		}
	}
	return tables, rows.Err()
}

func (d *DB) DropLegacyBackup(ctx context.Context, table string) error {
	if !backupName.MatchString(table) {
		return fmt.Errorf("not a legacy backup table: %s", table)
	}
	_, err := d.sql.Exec(`DROP TABLE ` + quote16(table))
	return err
}

// Add the permanent suffix to the canonical JSON without decoding any of its
// unrelated fields into Go's model structs.
func backfillEffectUIDs(ctx context.Context, db *sql.DB) error {
	var after int64
	for {
		var id int64
		var detail string
		err := db.QueryRowContext(ctx, `SELECT id,detail FROM memories WHERE id>? ORDER BY id LIMIT 1`, after).Scan(&id, &detail)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		after = id
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(detail), &fields); err != nil {
			return err
		}
		if len(fields["effects"]) == 0 {
			continue
		}
		var effects []map[string]json.RawMessage
		if err := json.Unmarshal(fields["effects"], &effects); err != nil {
			return err
		}
		var seq int
		_ = json.Unmarshal(fields["effect_seq"], &seq)
		for i, effect := range effects {
			if effect == nil {
				continue
			}
			var uid int
			_ = json.Unmarshal(effect["effect_uid"], &uid)
			if uid == 0 {
				uid = i + 1
				effect["effect_uid"] = json.RawMessage(strconv.Itoa(uid))
			}
			seq = max(seq, uid)
		}
		fields["effects"], err = json.Marshal(effects)
		if err != nil {
			return err
		}
		fields["effect_seq"] = json.RawMessage(strconv.Itoa(seq))
		b, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `UPDATE memories SET detail=? WHERE id=?`, string(b), id); err != nil {
			return err
		}
	}
}
