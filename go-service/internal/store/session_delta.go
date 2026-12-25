package store

import (
	"database/sql"
	"maps"

	"archivecenter2/goservice/internal/lifecycle"
)

// storedSession is what the database holds for a session, as it was last
// read or written (lifecycle.Session.Stored). SaveSession writes only what
// differs from it. It holds the stored values, not the lifecycle's reading
// of them (a member state from before 1.10 is rewritten in today's form).
type storedSession struct {
	db        *DB
	key       string
	turns     map[int]storedTurn
	members   map[string]storedMember
	responses map[string]storedResponse
	revisions map[string][]storedRevision // by row key
	branch    storedBranch
	copies    map[int]lifecycle.Copy
	progress  map[string]int64
}

type storedTurn struct {
	confirmed, inactive, off bool
	dates                    string // the stored JSON, "" for none
}

type storedMember struct {
	ord         int
	data, state string
	cut         bool
}

type storedResponse struct {
	ord                int
	state, gen         string
	awaiting, off, cut bool
}

type storedRevision struct {
	seq       int
	gen       string
	confirmed bool
}

type storedBranch struct {
	of, copiesOf [2]string
	markers      string // the stored JSON, "" for none
}

func newStoredSession(d *DB, key string) *storedSession {
	return &storedSession{db: d, key: key,
		turns: map[int]storedTurn{}, members: map[string]storedMember{},
		responses: map[string]storedResponse{}, revisions: map[string][]storedRevision{},
		progress: map[string]int64{},
	}
}

// storedSessionOf is the session's note when it is about this chat in this
// database, else nil (everything is written).
func storedSessionOf(d *DB, s *lifecycle.Session) *storedSession {
	if was, ok := s.Stored().(*storedSession); ok && was != nil && was.db == d && was.key == s.Key {
		return was
	}
	return nil
}

func storedTurnOf(t *lifecycle.Turn) storedTurn {
	out := storedTurn{confirmed: t.Confirmed, inactive: t.Inactive, off: t.Off}
	out.dates, _ = datesJSON(t.Dates).(string)
	return out
}

func storedMemberOf(m *lifecycle.Member, ord int) storedMember {
	return storedMember{ord: ord, data: m.Data, state: memberState(m), cut: m.Cut}
}

func storedResponseOf(r *lifecycle.ResponseRow, ord int) storedResponse {
	return storedResponse{ord: ord, state: string(r.State), gen: r.Gen, awaiting: r.AwaitingReplacement, off: r.Off, cut: r.Cut}
}

func storedRevisionsOf(r *lifecycle.ResponseRow) []storedRevision {
	out := make([]storedRevision, len(r.Revisions))
	for i, rev := range r.Revisions {
		out[i] = storedRevision{seq: rev.Seq, gen: rev.GenerationID, confirmed: rev.Confirmed}
	}
	return out
}

func storedBranchOf(s *lifecycle.Session) storedBranch {
	out := storedBranch{of: s.BranchOf, copiesOf: s.CopiesOf}
	out.markers, _ = markersJSON(s.Markers).(string)
	return out
}

// rename follows the row key changes, as the database rows are.
func (o *storedSession) rename(renames []lifecycle.Rename) {
	for _, r := range renames {
		if m, ok := o.members[r.Old]; ok {
			delete(o.members, r.Old)
			o.members[r.New] = m
		}
		if row, ok := o.responses[r.Old]; ok {
			delete(o.responses, r.Old)
			o.responses[r.New] = row
		}
		if revs, ok := o.revisions[r.Old]; ok {
			delete(o.revisions, r.Old)
			o.revisions[r.New] = revs
		}
	}
}

// sessionChanges are the rows of a session to write.
type sessionChanges struct {
	turns     []*lifecycle.Turn
	members   []changedMember
	responses []changedResponse
	revisions []changedRevision
	branch    bool // the branch marker and the parent its copies are of
	copies    bool // the recorded copies, all of them
	progress  []string
}

type changedMember struct {
	turn, ord int
	row       *lifecycle.Member
}

type changedResponse struct {
	turn, ord int
	row       *lifecycle.ResponseRow
}

type changedRevision struct {
	key string
	rev lifecycle.Revision
}

// rows counts the rows written (the branch marker is one, each copy one).
func (c sessionChanges) rows(s *lifecycle.Session) int {
	n := len(c.turns) + len(c.members) + len(c.responses) + len(c.revisions) + len(c.progress)
	if c.branch {
		n++
	}
	if c.copies {
		n += len(s.Copies)
	}
	return n
}

// changesSince compares the whole session with what is stored; a nil was
// means nothing is known to be stored, and every row is written.
func changesSince(s *lifecycle.Session, was *storedSession) sessionChanges {
	if was == nil {
		was = &storedSession{}
	}
	var out sessionChanges
	for _, t := range s.Turns {
		if old, ok := was.turns[t.ID]; !ok || old != storedTurnOf(t) {
			out.turns = append(out.turns, t)
		}
		for i, m := range t.Members {
			if old, ok := was.members[m.Key]; !ok || old != storedMemberOf(m, i) {
				out.members = append(out.members, changedMember{t.ID, i, m})
			}
		}
		for i, r := range t.Responses {
			if old, ok := was.responses[r.Key]; !ok || old != storedResponseOf(r, i) {
				out.responses = append(out.responses, changedResponse{t.ID, i, r})
			}
			for _, rev := range r.Revisions {
				if !hasRevision(was.revisions[r.Key], rev) {
					out.revisions = append(out.revisions, changedRevision{r.Key, rev})
				}
			}
		}
	}
	out.branch = s.BranchOf[0] != "" && was.branch != storedBranchOf(s)
	out.copies = s.CopiesOf[0] != "" && (was.branch.copiesOf != s.CopiesOf || !maps.Equal(was.copies, s.Copies))
	for boot, seq := range s.Progress {
		if old, ok := was.progress[boot]; !ok || old != seq {
			out.progress = append(out.progress, boot)
		}
	}
	return out
}

func hasRevision(stored []storedRevision, rev lifecycle.Revision) bool {
	want := storedRevision{seq: rev.Seq, gen: rev.GenerationID, confirmed: rev.Confirmed}
	for _, old := range stored {
		if old == want {
			return true
		}
	}
	return false
}

// written notes the changes as stored, once they are committed.
func (o *storedSession) written(s *lifecycle.Session, c sessionChanges) {
	for _, t := range c.turns {
		o.turns[t.ID] = storedTurnOf(t)
	}
	for _, m := range c.members {
		o.members[m.row.Key] = storedMemberOf(m.row, m.ord)
	}
	for _, r := range c.responses {
		o.responses[r.row.Key] = storedResponseOf(r.row, r.ord)
	}
	for _, t := range s.Turns {
		for _, r := range t.Responses {
			// a new text takes the earlier ones' place; the rows of the others
			// are as they were
			if old := o.revisions[r.Key]; len(old) != len(r.Revisions) || !allRevisions(old, r.Revisions) {
				o.revisions[r.Key] = storedRevisionsOf(r)
			}
		}
	}
	if c.branch {
		o.branch = storedBranchOf(s)
	}
	if c.copies {
		o.copies = maps.Clone(s.Copies)
	}
	for _, boot := range c.progress {
		o.progress[boot] = s.Progress[boot]
	}
}

func allRevisions(stored []storedRevision, revs []lifecycle.Revision) bool {
	for _, rev := range revs {
		if !hasRevision(stored, rev) {
			return false
		}
	}
	return true
}

// holds says the database still holds what was noted: the chat was not
// deleted, reset or written by someone else since. It reads counts and the
// observation progress, not the rows.
func (o *storedSession) holds(tx *sql.Tx) (bool, error) {
	var turns, copies int
	if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM logical_turns WHERE session_key=?), (SELECT COUNT(*) FROM branch_copies WHERE session_key=?)`, o.key, o.key).Scan(&turns, &copies); err != nil {
		return false, err
	}
	if turns != len(o.turns) || (o.branch.copiesOf[0] != "" && copies != len(o.copies)) {
		return false, nil
	}
	progress := map[string]int64{}
	err := eachOn(tx, `SELECT boot_id, seq FROM session_progress WHERE session_key=?`, []any{o.key}, func(rows *sql.Rows) error {
		var boot string
		var seq int64
		if err := rows.Scan(&boot, &seq); err != nil {
			return err
		}
		progress[boot] = seq
		return nil
	})
	return err == nil && maps.Equal(progress, o.progress), err
}
