package store

import (
	"database/sql"
	"slices"
	"sort"
	"strings"
)

// sqlInBatch is the most ids one statement's IN list holds. The driver reads
// a prepared statement's parameter count as 16 bits, so a statement may bind
// at most 65,535 values; 5,000 leaves room for a list used several times in
// one statement beside its fixed values.
const sqlInBatch = 5000

// inBatch is the batch size inJobChunks uses; tests lower it to split small
// lists.
var inBatch = sqlInBatch

const (
	largeReadBatch  = 64
	sourceReadBatch = 32
)

// Limit result sizes for queries reading story rows or whole source texts.
var largeBatch = largeReadBatch

// inJobChunks calls fn with an IN list "(?,?,...)" and its arguments for at
// most sqlInBatch of the jobs at a time, each job once, in the order given.
// Without a job fn is called once with "(NULL)" (as inJobs): the statement
// runs and finds nothing.
//
// Rows ordered by a statement are ordered within one call only: a caller
// that needs the whole order restores it (sortByID), and a condition on
// other rows of the scope (EXISTS over the same jobs) cannot be given one
// call's list.
func inJobChunks(jobs []int64, fn func(in string, args []any) error) error {
	return inJobChunksOf(jobs, inBatch, fn)
}

func inJobChunksOf(jobs []int64, size int, fn func(in string, args []any) error) error {
	if len(jobs) > size {
		jobs = uniqueJobs(jobs)
	}
	if len(jobs) <= size {
		in, args := inJobs(jobs)
		return fn(in, args)
	}
	for part := range slices.Chunk(jobs, size) {
		in, args := inJobs(part)
		if err := fn(in, args); err != nil {
			return err
		}
	}
	return nil
}

// uniqueJobs gives each job once, where it first comes.
func uniqueJobs(jobs []int64) []int64 {
	seen := make(map[int64]bool, len(jobs))
	out := make([]int64, 0, len(jobs))
	for _, j := range jobs {
		if !seen[j] {
			seen[j] = true
			out = append(out, j)
		}
	}
	return out
}

// insertRowsBatch is the most rows one INSERT of insertRows writes: their
// texts together stay far below the server's packet limit.
const insertRowsBatch = 100

// insertRows inserts rows of the given number of columns, their values one
// row after another in args, in that order. The ids the rows get are not
// known (a statement's are not promised to be consecutive): it is only for
// rows nothing refers to by id.
func insertRows(tx *sql.Tx, into string, columns int, args []any) error {
	row := "(" + strings.TrimSuffix(strings.Repeat("?,", columns), ",") + ")"
	for part := range slices.Chunk(args, insertRowsBatch*columns) {
		if _, err := tx.Exec(`INSERT INTO `+into+` VALUES `+row+strings.Repeat(","+row, len(part)/columns-1), part...); err != nil {
			return err
		}
	}
	return nil
}

// sortByID orders rows by their numeric ids, given in step with them: the
// order one statement's ORDER BY id gives, after several statements read the
// rows. Rows read by one statement are already in it.
func sortByID[T any](ids []int64, rows []T) {
	if !slices.IsSorted(ids) {
		sort.Stable(rowsByID[T]{ids, rows})
	}
}

type rowsByID[T any] struct {
	ids  []int64
	rows []T
}

func (r rowsByID[T]) Len() int           { return len(r.ids) }
func (r rowsByID[T]) Less(i, j int) bool { return r.ids[i] < r.ids[j] }
func (r rowsByID[T]) Swap(i, j int) {
	r.ids[i], r.ids[j] = r.ids[j], r.ids[i]
	r.rows[i], r.rows[j] = r.rows[j], r.rows[i]
}
