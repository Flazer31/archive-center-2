package store

import (
	"errors"

	"github.com/go-sql-driver/mysql"
)

// conflictRetries is how often a management write runs again when another
// write changed the rows it read (11-05: a C16 edit and an unmerge in
// flight together made the unmerge fail with 1020).
const conflictRetries = 3

// againOnConflict runs a whole transaction again on MariaDB's "record has
// changed since last read" (1020) and deadlock (1213) errors. The transaction
// rolled back, so running it again from the start reads the newer rows.
func againOnConflict[T any](run func() (T, error)) (T, error) {
	for i := 0; ; i++ {
		v, err := run()
		var my *mysql.MySQLError
		if err == nil || i >= conflictRetries || !errors.As(err, &my) || (my.Number != 1020 && my.Number != 1213) {
			return v, err
		}
	}
}

// DataError reports a MariaDB error about a value that does not fit its
// column (too long 1406, wrong string 1366, truncated 1265, out of range
// 1264, wrong value 1292, NULL 1048). Writing the same values again fails the
// same way, so a caller does not keep retrying it on a timer (12-02: a
// critic's 40-character memory kind failed the turn's save every 60 seconds).
func DataError(err error) bool {
	var my *mysql.MySQLError
	if !errors.As(err, &my) {
		return false
	}
	switch my.Number {
	case 1048, 1264, 1265, 1292, 1366, 1406:
		return true
	}
	return false
}
