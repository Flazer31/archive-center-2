package store

import (
	"database/sql"
	"fmt"
	"strings"
)

const sessionBatchRows = 128
const sessionBatchArgumentBytes = 256 << 10

type sessionBatch struct {
	tx                           *sql.Tx
	kind, prefix, values, suffix string
	args                         []any
	rows, bytes                  int
	maxBytes                     int
}

func newSessionBatch(tx *sql.Tx, maxBytes int, kind, prefix, values, suffix string) sessionBatch {
	return sessionBatch{tx: tx, maxBytes: maxBytes, kind: kind, prefix: prefix, values: values, suffix: suffix}
}

func (b *sessionBatch) add(args ...any) error {
	// Bound text-bearing batches as well as their placeholder count.
	// A large single row still goes through the driver's normal write path.
	size := 16 * len(args)
	for _, arg := range args {
		switch v := arg.(type) {
		case string:
			size += 2 * len(v)
		case []byte:
			size += 2 * len(v)
		}
	}
	if b.rows == sessionBatchRows || b.bytes+size > b.maxBytes {
		if err := b.flush(); err != nil {
			return err
		}
	}
	b.args = append(b.args, args...)
	b.rows++
	b.bytes += size
	return nil
}

func (b *sessionBatch) flush() error {
	if b.rows == 0 {
		return nil
	}
	query := b.prefix + strings.Repeat(b.values+",", b.rows-1) + b.values + b.suffix
	if _, err := b.tx.Exec(query, b.args...); err != nil {
		return fmt.Errorf("%s: %w", b.kind, err)
	}
	clear(b.args)
	b.args = b.args[:0]
	b.rows, b.bytes = 0, 0
	return nil
}
