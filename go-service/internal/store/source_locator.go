package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// SourceLocator is the 2.4/2.5 read coordinate of a half-open span. RowKey
// and RevisionID describe the local row, including on an inherited copy.
// Turn is the display ordinal when anchored. TurnID binds the local turn.
type SourceLocator struct {
	ChatID        string `json:"chat_id"`
	TurnID        int    `json:"turn_id"`
	Turn          int    `json:"turn"`
	JobID         int64  `json:"job_id"`
	SourceSession string `json:"source_session"`
	SourceTurn    int    `json:"source_turn"`
	SourceKey     string `json:"source_key"`
	Inherited     bool   `json:"inherited"`
	RowRole       string `json:"row_role"`
	RowKey        string `json:"row_key"`
	RevisionID    string `json:"revision_id"`
	SpanUnit      string `json:"span_unit"`
	Start         int    `json:"start"`
	End           int    `json:"end"`
	ContentHash   string `json:"content_hash"`
}

type SourceLocatorStatus string

const (
	SourceAvailable  SourceLocatorStatus = "available"
	SourceRevised    SourceLocatorStatus = "revised"
	SourceRerolled   SourceLocatorStatus = "rerolled"
	SourceDeleted    SourceLocatorStatus = "deleted"
	SourceOutOfScope SourceLocatorStatus = "out_of_scope"
	SourceUnverified SourceLocatorStatus = "unverified"
)

// SourceLocatorResult contains live text only for an available span.
type SourceLocatorResult struct {
	Status SourceLocatorStatus `json:"status"`
	Text   string              `json:"text,omitempty"`
}

// LocateSourceSpan seals a locator built from authorized detail coordinates
// and a local row selection. The locator stores digests and coordinates only.
func (d *DB) LocateSourceSpan(ctx context.Context, chat string, loc SourceLocator) (SourceLocator, SourceLocatorStatus, error) {
	loc.RevisionID, loc.ContentHash = "", ""
	result, err := d.sourceSpanOn(ctx, nil, chat, &loc, true)
	return loc, result.Status, err
}

// ResolveSourceLocator reads the latest active local rows in a single SQL
// snapshot. Neither a generation payload nor an earlier row supplies text.
func (d *DB) ResolveSourceLocator(ctx context.Context, chat string, loc SourceLocator) (SourceLocatorResult, error) {
	return d.sourceSpanOn(ctx, nil, chat, &loc, false)
}

// sourceSpanOn uses the caller's snapshot when supplied.
func (d *DB) sourceSpanOn(ctx context.Context, tx *sql.Tx, chat string, loc *SourceLocator, anchor bool) (SourceLocatorResult, error) {
	status := func(s SourceLocatorStatus) (SourceLocatorResult, error) { return SourceLocatorResult{Status: s}, nil }
	if chat == "" || loc.ChatID != chat {
		return status(SourceOutOfScope)
	}
	if loc.TurnID <= 0 || !anchor && loc.Turn <= 0 || loc.JobID <= 0 || loc.SourceTurn <= 0 || loc.SourceSession == "" || loc.RowKey == "" ||
		(loc.RowRole != "user" && loc.RowRole != "assistant") ||
		(loc.SpanUnit != "rune" && loc.SpanUnit != "utf16") || loc.Start < 0 || loc.End <= loc.Start || !sourceDigest(loc.SourceKey, 16) ||
		(!anchor && (!sourceRevisionValid(loc.RowRole, loc.RevisionID) || !sourceDigest(loc.ContentHash, sha256.Size))) {
		return status(SourceUnverified)
	}
	if loc.Inherited != (loc.SourceSession != chat) || !loc.Inherited && loc.SourceTurn != loc.TurnID {
		return status(SourceOutOfScope)
	}
	if tx == nil {
		var err error
		tx, err = d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return SourceLocatorResult{}, err
		}
		defer tx.Rollback()
	}
	var storedChat string
	var inactive, greeting, off bool
	err := tx.QueryRowContext(ctx, `SELECT session_key,inactive,greeting,off FROM logical_turns WHERE session_key=? AND turn_id=?`, chat, loc.TurnID).Scan(&storedChat, &inactive, &greeting, &off)
	if err == sql.ErrNoRows || err == nil && (greeting || storedChat != chat) {
		return status(SourceOutOfScope)
	}
	if err != nil {
		return SourceLocatorResult{}, err
	}
	var ownKey string
	if loc.Inherited {
		var frozen memory.Source
		frozen, ownKey, err = frozenLocatorSource(ctx, tx, chat, loc.TurnID)
		if err == sql.ErrNoRows || err == nil && (frozen.Session != loc.SourceSession || frozen.Turn != loc.SourceTurn) {
			return status(SourceOutOfScope)
		}
		if err != nil {
			return SourceLocatorResult{}, err
		}
		if frozen.Key() != loc.SourceKey {
			return status(SourceUnverified)
		}
	}
	var key, jobState string
	err = tx.QueryRowContext(ctx, `SELECT source_key,state FROM gen_jobs WHERE job_id=? AND session_key=? AND turn_id=?`, loc.JobID, loc.SourceSession, loc.SourceTurn).Scan(&key, &jobState)
	if err == sql.ErrNoRows {
		return status(SourceOutOfScope)
	}
	if err != nil {
		return SourceLocatorResult{}, err
	}
	if inactive {
		return status(SourceDeleted)
	}
	if off {
		return status(SourceOutOfScope)
	}
	if key != loc.SourceKey || jobState != "done" {
		return status(SourceUnverified)
	}
	current, row, err := readLocatorSource(ctx, tx, loc)
	if err != nil {
		return SourceLocatorResult{}, err
	}
	if row.off {
		return status(SourceOutOfScope)
	}
	switch row.state {
	case lifecycle.Replaced:
		return status(SourceRerolled)
	case lifecycle.Deleted:
		return status(SourceDeleted)
	case lifecycle.Active:
		if row.data == "" || row.revision == "" {
			return status(SourceUnverified)
		}
	default:
		return status(SourceUnverified)
	}
	if !anchor && row.revision != loc.RevisionID {
		if loc.RowRole == "user" {
			return status(SourceRevised)
		}
		_, oldGen, ok := strings.Cut(loc.RevisionID, ":")
		if ok && oldGen != "" && row.generation != "" {
			if oldGen != row.generation {
				return status(SourceRerolled)
			}
			return status(SourceRevised)
		}
		return status(SourceUnverified)
	}
	if !loc.Inherited {
		ownKey = loc.SourceKey
	}
	if current.Key() != ownKey {
		return status(SourceUnverified)
	}
	span, ok := sourceSpanText(row.data, loc.SpanUnit, loc.Start, loc.End)
	if !ok {
		return status(SourceUnverified)
	}
	digest := sourceHash(span)
	if anchor {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM logical_turns WHERE session_key=? AND NOT greeting AND NOT inactive AND turn_id<=?`,
			chat, loc.TurnID).Scan(&loc.Turn); err != nil {
			return SourceLocatorResult{}, err
		}
		loc.RevisionID, loc.ContentHash = row.revision, digest
	} else if loc.ContentHash != digest {
		return status(SourceUnverified)
	}
	return SourceLocatorResult{Status: SourceAvailable, Text: span}, nil
}

// frozenLocatorSource keeps the copied parent's revisions separate from the
// child's active row and revision counters.
func frozenLocatorSource(ctx context.Context, tx *sql.Tx, chat string, turn int) (memory.Source, string, error) {
	var source memory.Source
	var raw, ownKey string
	err := tx.QueryRowContext(ctx, `SELECT b.source,b.own_key FROM branch_copies b JOIN session_branch s ON s.session_key=b.session_key
		WHERE b.session_key=? AND b.turn_id=? AND s.parent_chat=s.copies_chat AND s.parent_message=s.copies_message`, chat, turn).Scan(&raw, &ownKey)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &source)
	}
	return source, ownKey, err
}

type locatorRow struct {
	state                      lifecycle.RowState
	data, revision, generation string
	off                        bool
}

func readLocatorSource(ctx context.Context, tx *sql.Tx, loc *SourceLocator) (memory.Source, locatorRow, error) {
	src := memory.Source{Session: loc.ChatID, Turn: loc.TurnID}
	var row locatorRow
	q := ltmQuery{ctx, tx}
	args := []any{loc.ChatID, loc.TurnID}
	err := eachOn(q, `SELECT member_key,state,IF(state IN ('active','cut'),data,'') FROM turn_members
		WHERE session_key=? AND turn_id=? ORDER BY ord`, args, func(rows *sql.Rows) error {
		var m memory.SourceMember
		var state string
		if err := rows.Scan(&m.Key, &state, &m.Data); err != nil {
			return err
		}
		var member lifecycle.Member
		decodeMemberState(&member, state)
		if member.State == lifecycle.Active && !member.Off {
			src.Members = append(src.Members, m)
		}
		if loc.RowRole == "user" && m.Key == loc.RowKey {
			// v20 has no user edit counter. Bind the full current row as
			// well as the span. An identical edit-and-revert is unobservable.
			row = locatorRow{state: member.State, data: m.Data, revision: "user:" + sourceHash(m.Data), off: member.Off}
		}
		return nil
	})
	if err != nil {
		return src, row, err
	}
	err = eachOn(q, `SELECT r.row_key,r.state,r.off,r.generation_id,v.seq,v.data,v.generation_id
		FROM response_rows r LEFT JOIN revisions v ON r.state='active' AND NOT r.off AND v.session_key=r.session_key AND v.row_key=r.row_key
		AND v.seq=(SELECT MAX(x.seq) FROM revisions x WHERE x.session_key=r.session_key AND x.row_key=r.row_key)
		WHERE r.session_key=? AND r.turn_id=? ORDER BY r.ord`, args, func(rows *sql.Rows) error {
		var r memory.SourceResponse
		var state lifecycle.RowState
		var off bool
		var seq sql.NullInt64
		var data, gen sql.NullString
		if err := rows.Scan(&r.Key, &state, &off, &r.Gen, &seq, &data, &gen); err != nil {
			return err
		}
		if state == lifecycle.Active && !off {
			if seq.Valid && data.String != "" && (r.Gen == "" || gen.String == "" || gen.String == r.Gen) {
				r.Seq, r.Data = int(seq.Int64), data.String
			}
			src.Responses = append(src.Responses, r)
		}
		if loc.RowRole == "assistant" && r.Key == loc.RowKey {
			row = locatorRow{state: state, data: r.Data, generation: r.Gen, off: off}
			if r.Seq > 0 && (r.Gen == "" || r.Gen == gen.String) {
				row.generation = gen.String
				row.revision = strconv.Itoa(r.Seq) + ":" + row.generation
			}
		}
		return nil
	})
	return src, row, err
}

func sourceHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func sourceDigest(s string, size int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == size && hex.EncodeToString(b) == s
}

func sourceRevisionValid(role, revision string) bool {
	seq, suffix, ok := strings.Cut(revision, ":")
	if !ok {
		return false
	}
	if role == "user" {
		return seq == "user" && sourceDigest(suffix, sha256.Size)
	}
	n, err := strconv.Atoi(seq)
	return err == nil && n > 0 && strconv.Itoa(n) == seq
}

func sourceSpanText(text, unit string, start, end int) (string, bool) {
	if start < 0 || end <= start || unit != "rune" && unit != "utf16" || !utf8.ValidString(text) {
		return "", false
	}
	lo, pos := -1, 0
	for i, r := range text {
		if pos == end && lo >= 0 {
			return text[lo:i], true
		}
		if pos == start {
			lo = i
		}
		pos++
		if unit == "utf16" && r > 0xffff {
			pos++
		}
	}
	if pos == end && lo >= 0 {
		return text[lo:], true
	}
	return "", false
}
