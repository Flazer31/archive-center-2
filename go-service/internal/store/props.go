package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

var (
	ErrPropsDisabled = errors.New("props_disabled")
	ErrPropNotFound  = errors.New("prop_not_found")
	ErrPropSecret    = errors.New("secret_hidden")
	ErrPropInvalid   = errors.New("invalid_prop")
)

// Prop holds user metadata and a sealed coordinate in the active chat.
type Prop struct {
	ID        int64         `json:"id"`
	Title     string        `json:"title"`
	Kind      string        `json:"kind"`
	Secret    bool          `json:"secret"`
	MemoryID  string        `json:"memory_id"`
	OwnerRef  string        `json:"owner_ref"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	Locator   SourceLocator `json:"locator"`
}

// PropPatch changes only the supplied metadata fields.
type PropPatch struct {
	Title    *string `json:"title"`
	Kind     *string `json:"kind"`
	Secret   *bool   `json:"secret"`
	OwnerRef *string `json:"owner_ref"`
}

type PropListItem struct {
	Prop
	Status SourceLocatorStatus `json:"status"`
}

type OpenPropResult struct {
	Prop   Prop                `json:"prop"`
	Status SourceLocatorStatus `json:"status"`
	Text   string              `json:"text"`
}

// PropTurnRow is an active local row with the coordinates needed to select a span.
type PropTurnRow struct {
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
	Text          string `json:"text"`
}

const propColumns = `id,title,kind,secret,memory_id,owner_ref,CAST(created_at AS CHAR),CAST(updated_at AS CHAR),session_key,
	turn_id,turn_ord,job_id,source_session,source_turn,source_key,inherited,row_role,row_key,revision_id,span_unit,span_start,span_end,content_hash`

type propScanner interface{ Scan(...any) error }

func scanProp(row propScanner, p *Prop) error {
	l := &p.Locator
	var created, updated string
	if err := row.Scan(&p.ID, &p.Title, &p.Kind, &p.Secret, &p.MemoryID, &p.OwnerRef, &created, &updated,
		&l.ChatID, &l.TurnID, &l.Turn, &l.JobID, &l.SourceSession, &l.SourceTurn, &l.SourceKey, &l.Inherited,
		&l.RowRole, &l.RowKey, &l.RevisionID, &l.SpanUnit, &l.Start, &l.End, &l.ContentHash); err != nil {
		return err
	}
	var err error
	const sqlTime = "2006-01-02 15:04:05.999999"
	p.CreatedAt, err = time.Parse(sqlTime, created)
	if err != nil {
		return err
	}
	p.UpdatedAt, err = time.Parse(sqlTime, updated)
	return err
}

func insertProp(ctx context.Context, tx *sql.Tx, p Prop) (int64, error) {
	l := p.Locator
	result, err := tx.ExecContext(ctx, `INSERT INTO prop_archives
		(title,kind,secret,memory_id,owner_ref,created_at,updated_at,session_key,turn_id,turn_ord,job_id,source_session,
		 source_turn,source_key,inherited,row_role,row_key,revision_id,span_unit,span_start,span_end,content_hash)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, p.Title, p.Kind, p.Secret, p.MemoryID, p.OwnerRef, p.CreatedAt, p.UpdatedAt,
		l.ChatID, l.TurnID, l.Turn, l.JobID, l.SourceSession, l.SourceTurn, l.SourceKey, l.Inherited,
		l.RowRole, l.RowKey, l.RevisionID, l.SpanUnit, l.Start, l.End, l.ContentHash)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func validProp(p Prop) bool {
	return strings.TrimSpace(p.Title) != "" && len(p.Title) <= 65535 && utf8.ValidString(p.Title) &&
		utf8.RuneCountInString(p.Kind) <= 191 && utf8.RuneCountInString(p.OwnerRef) <= 191 &&
		utf8.RuneCountInString(p.MemoryID) <= 64 && utf8.ValidString(p.Kind+p.OwnerRef+p.MemoryID)
}

// PropsEnabled defaults to false without writing a settings row.
func (d *DB) PropsEnabled(ctx context.Context) (bool, error) {
	return propSetting(d.sql.QueryRowContext(ctx, `SELECT value FROM settings WHERE name=?`, propsEnabledSetting))
}

func propSetting(row *sql.Row) (bool, error) {
	var value string
	err := row.Scan(&value)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return value == "true", err
}

// SetPropsEnabled saves the opt-in while preserving the archive and its journal.
func (d *DB) SetPropsEnabled(ctx context.Context, enabled bool) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeSettings(tx, map[string]string{propsEnabledSetting: strconv.FormatBool(enabled)}); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) beginPropWrite(ctx context.Context) (*sql.Tx, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	enabled, err := propSetting(tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE name=? FOR UPDATE`, propsEnabledSetting))
	if err == nil && enabled {
		return tx, nil
	}
	_ = tx.Rollback()
	if err == nil {
		err = ErrPropsDisabled
	}
	return nil, err
}

// CreateProp seals a span of the current source before writing any metadata.
func (d *DB) CreateProp(ctx context.Context, chat string, p Prop) (Prop, SourceLocatorStatus, error) {
	enabled, err := d.PropsEnabled(ctx)
	if err != nil {
		return Prop{}, "", err
	}
	if !enabled {
		return Prop{}, "", ErrPropsDisabled
	}
	if chat == "" || !validProp(p) {
		return Prop{}, "", ErrPropInvalid
	}
	loc, status, err := d.LocateSourceSpan(ctx, chat, p.Locator)
	if err != nil || status != SourceAvailable {
		return Prop{}, status, err
	}
	tx, err := d.beginPropWrite(ctx)
	if err != nil {
		return Prop{}, "", err
	}
	defer tx.Rollback()
	// Serialize the insert with deletion or materialization of this local turn.
	var turn int
	err = tx.QueryRowContext(ctx, `SELECT turn_id FROM logical_turns WHERE session_key=? AND turn_id=? FOR UPDATE`, chat, loc.TurnID).Scan(&turn)
	if err == sql.ErrNoRows {
		return Prop{}, SourceOutOfScope, nil
	}
	if err != nil {
		return Prop{}, "", err
	}
	src, selected, err := readLocatorSource(ctx, tx, &loc)
	if err != nil {
		return Prop{}, "", err
	}
	valid, err := activePropBinding(ctx, tx, loc, src, selected)
	if err != nil {
		return Prop{}, "", err
	}
	if !valid {
		_ = tx.Rollback()
		live, err := d.ResolveSourceLocator(ctx, chat, loc)
		if live.Status == SourceAvailable {
			return Prop{}, SourceUnverified, err
		}
		return Prop{}, live.Status, err
	}
	p.Locator = loc
	p.CreatedAt = time.Now().UTC().Truncate(time.Microsecond)
	p.UpdatedAt = p.CreatedAt
	// The create response echoes the submitted references.
	stored := p
	stored.MemoryID, stored.OwnerRef = canonicalReference(p.MemoryID), canonicalReference(p.OwnerRef)
	p.ID, err = insertProp(ctx, tx, stored)
	if err != nil {
		return Prop{}, "", err
	}
	return p, status, tx.Commit()
}

func propAwareness(ctx context.Context, tx *sql.Tx, chat string) (*AwarenessEvaluator, error) {
	session, found, err := loadSession(queryWithContext{ctx, tx}, chat, nil)
	if err != nil || !found {
		return NewAwarenessEvaluator(memory.Known{}, nil), err
	}
	reader := &DB{sql: snapshotSQL{tx}}
	known, jobs, err := reader.knownScope(memory.ScopeOf(session), true)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(jobs))
	for job := range jobs {
		ids = append(ids, job)
	}
	holds, err := reader.holdsOf(ids)
	if err != nil {
		return nil, err
	}
	return NewAwarenessEvaluator(known, holds), nil
}

func propProtected(p Prop, e *AwarenessEvaluator) bool {
	if p.Secret {
		return true
	}
	if len(e.nameProtection.boundaries(&memory.KnownMemory{Memory: memory.Memory{Body: p.Title + "\n" + p.Kind}}, nil)) != 0 {
		return true
	}
	if p.MemoryID != "" {
		ref := canonicalReference(p.MemoryID)
		projection, found := e.Project(ref, nil, nil, AwarenessPlacement{})
		base, _, _ := strings.Cut(ref, ".")
		m := e.book.byID[base]
		if !found || projection.protected() || m != nil && propUnlikeProtected(m.Unlike, nil, e) {
			return true
		}
	}
	if p.OwnerRef == "" {
		return false
	}
	owner := canonicalReference(p.OwnerRef)
	if projection, found := e.Project(owner, nil, nil, AwarenessPlacement{}); found {
		base, _, _ := strings.Cut(owner, ".")
		m := e.book.byID[base]
		if projection.protected() || m != nil && propUnlikeProtected(m.Unlike, nil, e) {
			return true
		}
		if link, ok := e.links[owner]; ok {
			for _, endpoint := range []string{link.From, link.To} {
				base, _, _ := strings.Cut(canonicalReference(endpoint), ".")
				if m := e.book.byID[base]; m != nil && propUnlikeProtected(m.Unlike, nil, e) {
					return true
				}
			}
		}
	} else if base, ok := detailReferenceBase(owner); ok && strings.ContainsRune("MNRL", rune(base[0])) {
		return true
	}
	// The evaluator also protects literal names and aliases embedded in an owner.
	return len(e.nameProtection.boundaries(&memory.KnownMemory{Memory: memory.Memory{Owner: owner}}, nil)) > 0
}

func propHasProtectionFields(p Prop) bool {
	return p.Secret || p.MemoryID != "" || p.OwnerRef != "" || p.Title != "" || p.Kind != ""
}

func (r *SpoilerRole) allowsProp(p Prop) bool {
	if !r.AllowsText(p.Title) || !r.AllowsText(p.Kind) {
		return false
	}
	if p.MemoryID != "" {
		ref := canonicalReference(p.MemoryID)
		if !r.AllowsPlacement(ref, AwarenessPlacement{}, p.Secret) || !r.AllowsTargetMeta(ref) {
			return false
		}
	}
	if p.Secret && p.MemoryID == "" {
		return false
	}
	if p.OwnerRef != "" {
		ref := canonicalReference(p.OwnerRef)
		if _, ok := detailReferenceBase(ref); ok {
			return r.AllowsTargetMeta(ref)
		}
		return r.AllowsText(p.OwnerRef)
	}
	return true
}

func propSpanOverlaps(a, b Prop) bool {
	x, y := a.Locator, b.Locator
	return x.RowRole == y.RowRole && x.RowKey == y.RowKey &&
		(x.End == 0 || y.End == 0 || x.Start < y.End && y.Start < x.End)
}

func propRuneLocator(src memory.Source, loc SourceLocator) SourceLocator {
	if loc.End == 0 {
		return loc
	}
	var text string
	if loc.RowRole == "user" {
		if i := slices.IndexFunc(src.Members, func(m memory.SourceMember) bool { return m.Key == loc.RowKey }); i >= 0 {
			text = src.Members[i].Data
		}
	} else if i := slices.IndexFunc(src.Responses, func(r memory.SourceResponse) bool { return r.Key == loc.RowKey }); i >= 0 {
		text = src.Responses[i].Data
	}
	span, ok := sourceSpanText(text, loc.SpanUnit, loc.Start, loc.End)
	if !ok || sourceHash(span) != loc.ContentHash {
		loc.End = 0 // The archived range cannot be located in the live row.
		return loc
	}
	if loc.SpanUnit == "utf16" {
		prefix, _ := sourceSpanText(text, "utf16", 0, loc.Start)
		loc.Start = utf8.RuneCountInString(prefix)
		loc.End = loc.Start + utf8.RuneCountInString(span)
	}
	loc.SpanUnit = "rune"
	return loc
}

func protectedPropOverlap(p Prop, siblings []Prop, src memory.Source, includeSecret bool, role *SpoilerRole, eval *AwarenessEvaluator) bool {
	a := p.Locator
	if a.TurnID <= 0 || a.RowKey == "" {
		return false
	}
	return slices.ContainsFunc(siblings, func(other Prop) bool {
		b := other.Locator
		if !other.Secret || other.ID == p.ID || a.TurnID != b.TurnID || a.RowRole != b.RowRole || a.RowKey != b.RowKey {
			return false
		}
		if !(role != nil && !role.allowsProp(other) || !includeSecret && propHasProtectionFields(other) && propProtected(other, eval)) {
			return false
		}
		candidate := p
		candidate.Locator, other.Locator = propRuneLocator(src, a), propRuneLocator(src, b)
		return propSpanOverlaps(candidate, other)
	})
}

func readProps(ctx context.Context, tx *sql.Tx, chat string, turnID int) ([]Prop, error) {
	query := `SELECT ` + propColumns + ` FROM prop_archives WHERE session_key=?`
	args := []any{chat}
	if turnID != 0 {
		query += ` AND turn_id=?`
		args = append(args, turnID)
	}
	var props []Prop
	err := eachOnContext(ctx, tx, query+` ORDER BY id`, args, func(rows *sql.Rows) error {
		var p Prop
		if err := scanProp(rows, &p); err != nil {
			return err
		}
		props = append(props, p)
		return nil
	})
	return props, err
}

func (d *DB) beginPropRead(ctx context.Context) (*sql.Tx, error) {
	return d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

func propReadAccessOn(ctx context.Context, tx *sql.Tx, chat string, role *SpoilerRole, useSavedRole bool) (bool, *SpoilerRole, error) {
	reader := &DB{sql: snapshotSQL{tx}}
	enabled, err := reader.PropsEnabled(ctx)
	if err != nil || !enabled || !useSavedRole {
		return enabled, role, err
	}
	views, err := reader.AwarenessViewsEnabled(ctx)
	if err != nil || !views {
		return true, nil, err
	}
	refs, err := reader.SpoilerPlayerRefs(ctx, chat)
	if err != nil || len(refs) == 0 {
		return true, nil, err
	}
	snapshot, err := awarenessSnapshotOn(tx, chat)
	if err != nil {
		return true, nil, err
	}
	return true, NewSpoilerRole(snapshot.Evaluator, refs), nil
}

// ListProps returns one filtered list. Its length is the visible count.
func (d *DB) ListProps(ctx context.Context, chat string, includeSecret bool, roles ...*SpoilerRole) (bool, []PropListItem, error) {
	return d.listProps(ctx, chat, includeSecret, firstSpoilerRole(roles), false)
}

// ListPropsForSavedRole can read the saved role in the same snapshot as the list.
func (d *DB) ListPropsForSavedRole(ctx context.Context, chat string, includeSecret, useSavedRole bool) (bool, []PropListItem, error) {
	return d.listProps(ctx, chat, includeSecret, nil, useSavedRole)
}

func (d *DB) listProps(ctx context.Context, chat string, includeSecret bool, role *SpoilerRole, useSavedRole bool) (bool, []PropListItem, error) {
	tx, err := d.beginPropRead(ctx)
	if err != nil {
		return true, nil, err
	}
	defer tx.Rollback()
	out := []PropListItem{}
	enabled, role, err := propReadAccessOn(ctx, tx, chat, role, useSavedRole)
	if err != nil || !enabled {
		return enabled, out, err
	}
	props, err := readProps(ctx, tx, chat, 0)
	if err != nil {
		return true, nil, err
	}
	var evaluator *AwarenessEvaluator
	protectedJobs := map[int64]bool{}
	type propTurnSource struct {
		job int64
		src memory.Source
	}
	liveSources := map[int]propTurnSource{}
	propsByTurn := map[int][]Prop{}
	if role != nil || !includeSecret {
		for _, p := range props {
			propsByTurn[p.Locator.TurnID] = append(propsByTurn[p.Locator.TurnID], p)
		}
	}
	for _, p := range props {
		if role != nil && !role.allowsProp(p) || !includeSecret && p.Secret {
			continue
		}
		if !includeSecret || role != nil {
			if evaluator == nil {
				evaluator, err = propReadAwareness(ctx, tx, chat, role)
				if err != nil {
					return true, nil, err
				}
			}
			if !includeSecret && propHasProtectionFields(p) && propProtected(p, evaluator) {
				continue
			}
			turnID := p.Locator.TurnID
			live, resolved := liveSources[turnID]
			if !resolved {
				live.job, live.src, err = propLocatorJob(ctx, tx, p.Locator)
				if err != nil {
					return true, nil, err
				}
				liveSources[turnID] = live
			}
			if protectedPropOverlap(p, propsByTurn[turnID], live.src, includeSecret, role, evaluator) {
				continue
			}
			protected := false
			for _, job := range [2]int64{p.Locator.JobID, live.job} {
				if job == 0 {
					continue
				}
				blocked, checked := protectedJobs[job]
				if !checked {
					blocked, err = propJobProtected(ctx, tx, job, includeSecret, role, evaluator)
					if err != nil {
						return true, nil, err
					}
					protectedJobs[job] = blocked
				}
				if blocked {
					protected = true
					break
				}
			}
			if protected {
				continue
			}
		}
		out = append(out, PropListItem{Prop: p})
	}
	for i := range out {
		resolved, err := d.sourceSpanOn(ctx, tx, chat, &out[i].Locator, false)
		if err != nil {
			return true, nil, err
		}
		out[i].Status = resolved.Status
	}
	if err := tx.Commit(); err != nil {
		return true, nil, err
	}
	return true, out, nil
}

// OpenProp returns the live span only for an available and authorized locator.
func (d *DB) OpenProp(ctx context.Context, chat string, id int64, includeSecret bool, roles ...*SpoilerRole) (OpenPropResult, error) {
	return d.openProp(ctx, chat, id, includeSecret, firstSpoilerRole(roles), false)
}

// OpenPropForSavedRole can read the saved role in the same snapshot as the span.
func (d *DB) OpenPropForSavedRole(ctx context.Context, chat string, id int64, includeSecret, useSavedRole bool) (OpenPropResult, error) {
	return d.openProp(ctx, chat, id, includeSecret, nil, useSavedRole)
}

func (d *DB) openProp(ctx context.Context, chat string, id int64, includeSecret bool, role *SpoilerRole, useSavedRole bool) (OpenPropResult, error) {
	tx, err := d.beginPropRead(ctx)
	if err != nil {
		return OpenPropResult{}, err
	}
	defer tx.Rollback()
	enabled, role, err := propReadAccessOn(ctx, tx, chat, role, useSavedRole)
	if err != nil {
		return OpenPropResult{}, err
	}
	if !enabled {
		return OpenPropResult{}, ErrPropsDisabled
	}
	var p Prop
	err = scanProp(tx.QueryRowContext(ctx, `SELECT `+propColumns+` FROM prop_archives WHERE session_key=? AND id=?`, chat, id), &p)
	if err == sql.ErrNoRows {
		return OpenPropResult{}, ErrPropNotFound
	}
	if err != nil {
		return OpenPropResult{}, err
	}
	if role != nil && !role.allowsProp(p) || !includeSecret && p.Secret {
		return OpenPropResult{}, ErrPropSecret
	}
	var evaluator *AwarenessEvaluator
	if !includeSecret || role != nil {
		evaluator, err = propReadAwareness(ctx, tx, chat, role)
		if err != nil {
			return OpenPropResult{}, err
		}
		if !includeSecret && propHasProtectionFields(p) && propProtected(p, evaluator) {
			return OpenPropResult{}, ErrPropSecret
		}
		liveJob, src, err := propLocatorJob(ctx, tx, p.Locator)
		if err != nil {
			return OpenPropResult{}, err
		}
		siblings, err := readProps(ctx, tx, chat, p.Locator.TurnID)
		if err != nil {
			return OpenPropResult{}, err
		}
		if protectedPropOverlap(p, siblings, src, includeSecret, role, evaluator) {
			return OpenPropResult{}, ErrPropSecret
		}
		for i, job := range [2]int64{p.Locator.JobID, liveJob} {
			if job == 0 || i == 1 && job == p.Locator.JobID {
				continue
			}
			protected, err := propJobProtected(ctx, tx, job, includeSecret, role, evaluator)
			if err != nil {
				return OpenPropResult{}, err
			}
			if protected {
				return OpenPropResult{}, ErrPropSecret
			}
		}
	}
	resolved, err := d.sourceSpanOn(ctx, tx, chat, &p.Locator, false)
	if err != nil {
		return OpenPropResult{}, err
	}
	result := OpenPropResult{Prop: p, Status: resolved.Status}
	if resolved.Status == SourceAvailable {
		if !role.AllowsText(resolved.Text) || !includeSecret && len(evaluator.nameProtection.boundaries(
			&memory.KnownMemory{Memory: memory.Memory{Body: resolved.Text}}, nil)) != 0 {
			return OpenPropResult{}, ErrPropSecret
		}
		result.Text = resolved.Text
	}
	if err := tx.Commit(); err != nil {
		return OpenPropResult{}, err
	}
	return result, nil
}

// UpdateProp changes metadata in place. The sealed locator and memory link stay fixed.
func (d *DB) UpdateProp(ctx context.Context, chat string, id int64, patch PropPatch) (Prop, error) {
	tx, err := d.beginPropWrite(ctx)
	if err != nil {
		return Prop{}, err
	}
	defer tx.Rollback()
	var p Prop
	err = scanProp(tx.QueryRowContext(ctx, `SELECT `+propColumns+` FROM prop_archives WHERE session_key=? AND id=? FOR UPDATE`, chat, id), &p)
	if err == sql.ErrNoRows {
		return Prop{}, ErrPropNotFound
	}
	if err != nil {
		return Prop{}, err
	}
	if patch.Title != nil {
		p.Title = *patch.Title
	}
	if patch.Kind != nil {
		p.Kind = *patch.Kind
	}
	if patch.Secret != nil {
		p.Secret = *patch.Secret
	}
	p.MemoryID, p.OwnerRef = canonicalReference(p.MemoryID), canonicalReference(p.OwnerRef)
	if patch.OwnerRef != nil {
		owner := canonicalReference(*patch.OwnerRef)
		if owner != p.OwnerRef {
			p.OwnerRef = owner
			if _, err := tx.ExecContext(ctx, `DELETE FROM name_ref_changes WHERE row_table='prop_archives' AND row_id=?`, id); err != nil {
				return Prop{}, err
			}
		}
	}
	if !validProp(p) {
		return Prop{}, ErrPropInvalid
	}
	p.UpdatedAt = time.Now().UTC().Truncate(time.Microsecond)
	if _, err := tx.ExecContext(ctx, `UPDATE prop_archives SET title=?,kind=?,secret=?,memory_id=?,owner_ref=?,updated_at=? WHERE session_key=? AND id=?`,
		p.Title, p.Kind, p.Secret, p.MemoryID, p.OwnerRef, p.UpdatedAt, chat, id); err != nil {
		return Prop{}, err
	}
	return p, tx.Commit()
}

// DeleteProp deletes one chat-owned archive entry and its reference history.
func (d *DB) DeleteProp(ctx context.Context, chat string, id int64) error {
	tx, err := d.beginPropWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM prop_archives WHERE session_key=? AND id=?`, chat, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrPropNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM name_ref_changes WHERE row_table='prop_archives' AND row_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// PropTurnRows enumerates live local rows with a finished, scoped source job.
func (d *DB) PropTurnRows(ctx context.Context, chat string, turnID int, includeSecret bool, roles ...*SpoilerRole) ([]PropTurnRow, error) {
	return d.propTurnRows(ctx, chat, turnID, includeSecret, firstSpoilerRole(roles), false)
}

// PropTurnRowsForSavedRole can read the saved role in the same snapshot as the rows.
func (d *DB) PropTurnRowsForSavedRole(ctx context.Context, chat string, turnID int, includeSecret, useSavedRole bool) ([]PropTurnRow, error) {
	return d.propTurnRows(ctx, chat, turnID, includeSecret, nil, useSavedRole)
}

func (d *DB) propTurnRows(ctx context.Context, chat string, turnID int, includeSecret bool, role *SpoilerRole, useSavedRole bool) ([]PropTurnRow, error) {
	out := []PropTurnRow{}
	tx, err := d.beginPropRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	enabled, role, err := propReadAccessOn(ctx, tx, chat, role, useSavedRole)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, ErrPropsDisabled
	}
	var id int
	err = tx.QueryRowContext(ctx, `SELECT turn_id FROM logical_turns WHERE session_key=? AND turn_id=? AND NOT greeting AND NOT inactive AND NOT off`, chat, turnID).Scan(&id)
	if err == sql.ErrNoRows {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	src, _, err := readLocatorSource(ctx, tx, &SourceLocator{ChatID: chat, TurnID: id})
	if err != nil {
		return nil, err
	}
	job, source, err := propLiveSourceJob(ctx, tx, src)
	if err != nil || job == 0 {
		return out, err
	}
	base := PropTurnRow{ChatID: chat, TurnID: id, SourceSession: source.Session, SourceTurn: source.Turn, SourceKey: source.Key(),
		JobID: job, Inherited: source.Session != chat}
	hidden := map[[2]string]bool{}
	var eval *AwarenessEvaluator
	if !includeSecret || role != nil {
		eval, err = propReadAwareness(ctx, tx, chat, role)
		if err != nil {
			return nil, err
		}
		protected, err := propJobProtected(ctx, tx, base.JobID, includeSecret, role, eval)
		if err != nil || protected {
			return out, err
		}
		props, err := readProps(ctx, tx, chat, turnID)
		if err != nil {
			return nil, err
		}
		for _, p := range props {
			if role != nil && !role.allowsProp(p) ||
				!includeSecret && propHasProtectionFields(p) && propProtected(p, eval) {
				hidden[[2]string{p.Locator.RowRole, p.Locator.RowKey}] = true
			}
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM logical_turns WHERE session_key=? AND NOT greeting AND NOT inactive AND turn_id<=?`, chat, id).Scan(&base.Turn); err != nil {
		return nil, err
	}
	add := func(rowRole, key, data string) {
		if data == "" || hidden[[2]string{rowRole, key}] || !role.AllowsText(data) {
			return
		}
		if !includeSecret && eval != nil && len(eval.nameProtection.boundaries(
			&memory.KnownMemory{Memory: memory.Memory{Body: data}}, nil)) > 0 {
			return
		}
		row := base
		row.RowRole, row.RowKey, row.Text = rowRole, key, data
		out = append(out, row)
	}
	for _, row := range src.Members {
		add("user", row.Key, row.Data)
	}
	verified := map[string]bool{}
	err = eachOnContext(ctx, tx, `SELECT r.row_key FROM response_rows r JOIN revisions v
		ON v.session_key=r.session_key AND v.row_key=r.row_key
		AND v.seq=(SELECT MAX(x.seq) FROM revisions x WHERE x.session_key=r.session_key AND x.row_key=r.row_key)
		WHERE r.session_key=? AND r.turn_id=? AND r.state='active' AND NOT r.off
		AND v.seq>0 AND (r.generation_id='' OR r.generation_id=v.generation_id)`, []any{chat, id}, func(rows *sql.Rows) error {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		verified[key] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, row := range src.Responses {
		if verified[row.Key] {
			add("assistant", row.Key, row.Data)
		}
	}
	return out, nil
}

func propReadAwareness(ctx context.Context, tx *sql.Tx, chat string, role *SpoilerRole) (*AwarenessEvaluator, error) {
	if role != nil {
		return role.evaluator, nil
	}
	return propAwareness(ctx, tx, chat)
}

func propLocatorJob(ctx context.Context, tx *sql.Tx, loc SourceLocator) (int64, memory.Source, error) {
	if loc.TurnID <= 0 {
		return 0, memory.Source{}, nil
	}
	src, _, err := readLocatorSource(ctx, tx, &loc)
	if err != nil {
		return 0, memory.Source{}, err
	}
	job, _, err := propLiveSourceJob(ctx, tx, src)
	return job, src, err
}

func propLiveSourceJob(ctx context.Context, tx *sql.Tx, src memory.Source) (int64, memory.Source, error) {
	parent, ownKey, err := frozenLocatorSource(ctx, tx, src.Session, src.Turn)
	if err != nil && err != sql.ErrNoRows {
		return 0, src, err
	}
	if err == nil && ownKey == src.Key() && parent.Session != "" && parent.Session != src.Session {
		job, err := propSourceJob(ctx, tx, parent)
		if err != nil || job != 0 {
			return job, parent, err
		}
	}
	job, err := propSourceJob(ctx, tx, src)
	return job, src, err
}

func propMemoryProtected(m *memory.KnownMemory, includeSecret bool, role *SpoilerRole, eval *AwarenessEvaluator) bool {
	if role != nil {
		return !role.AllowsMemoryDetail(MemoryDetail{ID: m.ID, Memory: m.Memory}) || role.RedactsPriorValues(m.ID)
	}
	if includeSecret {
		return false
	}
	p, _ := eval.evaluate(m, AwarenessPlacement{})
	if p.Retained || p.Protected() || propUnlikeProtected(m.Unlike, nil, eval) {
		return true
	}
	for i, e := range m.Effects {
		e.EffectUID = m.EffectSlot(i)
		if (e.Before != "" || e.Delta != "") && !eval.beforeAllowed(m, e, p) {
			return true
		}
	}
	return false
}

func propUnlikeProtected(refs memory.Refs, role *SpoilerRole, eval *AwarenessEvaluator) bool {
	if role != nil {
		return slices.ContainsFunc(refs, role.hiddenReference) || !role.allowsTextFields(refs...)
	}
	if len(refs) > 0 && len(eval.nameProtection.boundaries(&memory.KnownMemory{Memory: memory.Memory{Unlike: refs}}, nil)) > 0 {
		return true
	}
	return slices.ContainsFunc(refs, func(ref string) bool {
		ref = canonicalReference(ref)
		base, coordinate := detailReferenceBase(ref)
		if !coordinate || base[0] != 'M' && base[0] != 'N' && base[0] != 'R' {
			return false
		}
		projection, found := eval.Project(ref, nil, nil, AwarenessPlacement{})
		return !found || projection.protected()
	})
}

func propJobProtected(ctx context.Context, tx *sql.Tx, jobID int64, includeSecret bool, role *SpoilerRole, eval *AwarenessEvaluator) (bool, error) {
	if jobID == 0 || includeSecret && role == nil {
		return false, nil
	}
	textProtected := func(text string) bool {
		return text != "" && (!role.AllowsText(text) || !includeSecret &&
			len(eval.nameProtection.boundaries(&memory.KnownMemory{Memory: memory.Memory{Body: text}}, nil)) > 0)
	}
	protected := false
	err := eachOnContext(ctx, tx, `SELECT CONCAT('N',id), '' FROM names WHERE job_id=?
		UNION ALL SELECT CONCAT('R',id), '' FROM name_relations WHERE job_id=?
		UNION ALL SELECT CONCAT('L',id), q FROM links WHERE job_id=?
		UNION ALL SELECT CONCAT('M',id), '' FROM memories WHERE job_id=?
		UNION ALL SELECT target, '' FROM mentions WHERE job_id=?
		UNION ALL SELECT target, '' FROM awareness WHERE job_id=?`,
		[]any{jobID, jobID, jobID, jobID, jobID, jobID}, func(rows *sql.Rows) error {
			var ref, quote string
			if err := rows.Scan(&ref, &quote); err != nil {
				return err
			}
			if protected {
				return nil
			}
			ref = canonicalReference(ref)
			base, ok := detailReferenceBase(ref)
			if !ok || base[0] != 'M' && base[0] != 'N' && base[0] != 'R' && base[0] != 'L' {
				protected = ref != "" && textProtected(ref)
				return nil
			}
			if m := eval.book.byID[base]; base[0] == 'M' && m != nil && propMemoryProtected(m, includeSecret, role, eval) {
				protected = true
			}
			if link, ok := eval.links[base]; base[0] == 'L' && ok {
				protected = textProtected(quote) || textProtected(link.Rel)
				for _, endpoint := range []string{link.From, link.To} {
					endpoint = canonicalReference(endpoint)
					protected = protected || !role.AllowsTargetMeta(endpoint)
					endBase, ok := detailReferenceBase(endpoint)
					if ok && endBase[0] == 'M' {
						m := eval.book.byID[endBase]
						protected = protected || m != nil && propMemoryProtected(m, includeSecret, role, eval)
					}
				}
			}
			if !role.AllowsTargetMeta(ref) {
				protected = true
			}
			if !includeSecret {
				p, ok := eval.Project(ref, nil, nil, AwarenessPlacement{})
				protected = protected || !ok || p.protected()
			}
			return nil
		})
	if err == nil && !protected && !includeSecret {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM awareness WHERE job_id=? AND kind IN ('hide_from','unaware','allow_to'))`,
			jobID).Scan(&protected)
	}
	return protected, err
}

func propSourceJob(ctx context.Context, tx *sql.Tx, src memory.Source) (int64, error) {
	var job int64
	err := tx.QueryRowContext(ctx, `SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=? AND state='done'`, src.Session, src.Turn, src.Key()).Scan(&job)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return job, err
}

// propCopy describes one archive row and the matched local turn, if any.
type propCopy struct {
	prop            Prop
	from            memory.Source
	to              memory.Source
	destination     string
	materialize     bool
	update          bool
	sourceProtected bool
}

// A prior copy carries the same logical memory revisions into the matched job.
// Dialogue alone gives no evidence that the destination carries that generation.
func propJobCopyMatches(ctx context.Context, tx *sql.Tx, source, dest int64) (bool, error) {
	var matched, originals, copies int
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM memories src JOIN memories dst
			ON dst.logical_id=src.logical_id AND dst.revision_seq=src.revision_seq
			WHERE src.job_id=? AND dst.job_id=? AND src.logical_id<>''),
		(SELECT COUNT(*) FROM memories WHERE job_id=?),
		(SELECT COUNT(*) FROM memories WHERE job_id=?)`, source, dest, source, dest).Scan(&matched, &originals, &copies)
	return matched > 0 && matched == originals && matched == copies, err
}

func planPropCopies(tx *sql.Tx, pairs []chatCopy, materialize bool, options copyChatContext) ([]propCopy, error) {
	var copies []propCopy
	collect := func(chat string, turn int, add func(Prop)) error {
		query, args := `SELECT `+propColumns+` FROM prop_archives WHERE session_key=?`, []any{chat}
		if turn != 0 {
			query += ` AND turn_id=?`
			args = append(args, turn)
		}
		return eachOn(tx, query+` ORDER BY id FOR UPDATE`, args, func(rows *sql.Rows) error {
			var p Prop
			if err := scanProp(rows, &p); err != nil {
				return err
			}
			add(p)
			return nil
		})
	}
	if materialize {
		for _, pair := range pairs {
			if err := collect(pair.from.Session, pair.from.Turn, func(p Prop) {
				copies = append(copies, propCopy{prop: p, from: pair.from, to: pair.to, destination: pair.to.Session, materialize: true})
			}); err != nil {
				return nil, err
			}
			if err := collect(pair.to.Session, pair.to.Turn, func(p Prop) {
				if p.Locator.Inherited && p.Locator.SourceSession == pair.from.Session && p.Locator.SourceTurn == pair.from.Turn {
					copies = append(copies, propCopy{prop: p, to: pair.to, destination: pair.to.Session, update: true})
				}
			}); err != nil {
				return nil, err
			}
		}
		return copies, nil
	}
	if options.manualOwner == "" {
		return nil, nil
	}
	matching := make(map[int]memory.Source, len(options.propPairs))
	for _, pair := range options.propPairs {
		matching[pair.from.Turn] = pair.to
	}
	err := collect(options.manualOwner, 0, func(p Prop) {
		copies = append(copies, propCopy{prop: p, to: matching[p.Locator.TurnID], destination: options.destination})
	})
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	var sourceEval, destEval *AwarenessEvaluator
	carriedProtection := func(job int64, copy propCopy) (bool, error) {
		if copy.to.Turn == 0 {
			return false, nil
		}
		loc, err := remapPropLocator(ctx, tx, copy)
		if err != nil || loc.JobID == 0 {
			return false, err
		}
		matched, err := propJobCopyMatches(ctx, tx, job, loc.JobID)
		if err != nil || !matched {
			return false, err
		}
		if destEval == nil {
			destEval, err = propAwareness(ctx, tx, options.destination)
			if err != nil {
				return false, err
			}
		}
		return propJobProtected(ctx, tx, loc.JobID, false, nil, destEval)
	}
	for i := range copies {
		copy := &copies[i]
		p := &copy.prop
		if p.Secret {
			copy.sourceProtected = true
			continue
		}
		if sourceEval == nil {
			sourceEval, err = propAwareness(ctx, tx, options.manualOwner)
			if err != nil {
				return nil, err
			}
		}
		if propProtected(*p, sourceEval) {
			p.Secret, copy.sourceProtected = true, true
			continue
		}
		live, _, err := propLocatorJob(ctx, tx, p.Locator)
		if err != nil {
			return nil, err
		}
		sourceJobs := []int64{p.Locator.JobID}
		if live != p.Locator.JobID {
			sourceJobs = append(sourceJobs, live)
		}
		for _, job := range sourceJobs {
			protected, err := propJobProtected(ctx, tx, job, false, nil, sourceEval)
			if err != nil {
				return nil, err
			}
			if !protected {
				continue
			}
			carried, err := carriedProtection(job, *copy)
			if err != nil {
				return nil, err
			}
			if carried {
				continue
			}
			p.Secret, copy.sourceProtected = true, true
			break
		}
	}
	return copies, nil
}

func copyPropBindings(tx *sql.Tx, copies []propCopy, r *resolver, rowIDs map[string]int64) error {
	ctx := context.Background()
	// CreatedAt and the sealed span survive a copy and metadata edits.
	// Match one existing archive per source row, including duplicate spans.
	type archiveKey struct {
		created    time.Time
		turn       int
		role, unit string
		start, end int
		hash       string
	}
	keyOf := func(p Prop, turn int) archiveKey {
		l := p.Locator
		return archiveKey{p.CreatedAt, turn, l.RowRole, l.SpanUnit, l.Start, l.End, l.ContentHash}
	}
	existing := map[string]map[archiveKey][]Prop{}
	for _, copy := range copies {
		p := copy.prop
		manual := !copy.materialize && !copy.update
		if manual {
			to := copy.destination
			if existing[to] == nil {
				archives := map[archiveKey][]Prop{}
				err := eachOn(tx, `SELECT `+propColumns+` FROM prop_archives WHERE session_key=? ORDER BY id FOR UPDATE`, []any{to}, func(rows *sql.Rows) error {
					var p Prop
					if err := scanProp(rows, &p); err != nil {
						return err
					}
					key := keyOf(p, p.Locator.TurnID)
					archives[key] = append(archives[key], p)
					return nil
				})
				if err != nil {
					return err
				}
				existing[to] = archives
			}
			var err error
			p, err = remapCopiedProp(tx, to, p, r)
			if err != nil {
				return err
			}
			archives := existing[to]
			key := keyOf(p, copy.to.Turn)
			rebind := len(archives[key]) == 0 && copy.to.Turn > 0
			if rebind {
				key.turn = 0
			}
			if matches := archives[key]; len(matches) > 0 {
				current := matches[0]
				archives[key] = matches[1:]
				mem, owner, secret := current.MemoryID, current.OwnerRef, current.Secret
				secret = secret || copy.sourceProtected || copy.to.Turn == 0 && copy.prop.Secret
				// An unmatched copy clears unresolved links and marks the archive
				// secret. Restore links that resolve now, keeping the archive's flag.
				repairMissing := rebind && current.Secret
				if (canonicalReference(mem) == canonicalReference(copy.prop.MemoryID) || repairMissing && mem == "") && p.MemoryID != mem {
					mem, secret = p.MemoryID, secret || mem != "" && p.MemoryID == ""
				}
				if (canonicalReference(owner) == canonicalReference(copy.prop.OwnerRef) || repairMissing && owner == "") && p.OwnerRef != owner {
					if p.OwnerRef == "" {
						mem, secret = "", true
					}
					owner = p.OwnerRef
				}
				if rebind {
					loc, err := remapPropLocator(ctx, tx, copy)
					if err != nil {
						return err
					}
					if _, err := tx.Exec(`UPDATE prop_archives SET memory_id=?,owner_ref=?,secret=?,turn_id=?,turn_ord=?,job_id=?,
						source_session=?,source_turn=?,source_key=?,inherited=?,row_key=?,revision_id=? WHERE session_key=? AND id=?`,
						mem, owner, secret, loc.TurnID, loc.Turn, loc.JobID, loc.SourceSession, loc.SourceTurn,
						loc.SourceKey, loc.Inherited, loc.RowKey, loc.RevisionID, to, current.ID); err != nil {
						return err
					}
					if rowIDs != nil {
						rowIDs[fmt.Sprintf("prop_archives/%d", copy.prop.ID)] = current.ID
					}
					if loc.JobID != 0 {
						if _, err := tx.Exec(`UPDATE name_ref_changes SET job_id=? WHERE row_table='prop_archives' AND session_key=? AND row_id=?`,
							loc.JobID, to, current.ID); err != nil {
							return err
						}
					}
				} else if mem != current.MemoryID || owner != current.OwnerRef || secret != current.Secret {
					if _, err := tx.Exec(`UPDATE prop_archives SET memory_id=?,owner_ref=?,secret=? WHERE session_key=? AND id=?`,
						mem, owner, secret, to, current.ID); err != nil {
						return err
					}
				}
				continue
			}
		}
		loc, err := remapPropLocator(ctx, tx, copy)
		if err != nil {
			return err
		}
		p.Locator = loc
		if !manual && r != nil {
			p.MemoryID, p.OwnerRef = mapStoredReference(r, p.MemoryID), mapStoredReference(r, p.OwnerRef)
		}
		if copy.update {
			// Later remapChatReferences also updates this row's merge journal.
			_, err := tx.Exec(`UPDATE prop_archives SET memory_id=?,owner_ref=?,turn_ord=?,job_id=?,source_session=?,source_turn=?,
				source_key=?,inherited=?,row_key=?,revision_id=? WHERE session_key=? AND id=?`, p.MemoryID, p.OwnerRef, loc.Turn, loc.JobID,
				loc.SourceSession, loc.SourceTurn, loc.SourceKey, loc.Inherited, loc.RowKey, loc.RevisionID, loc.ChatID, p.ID)
			if err != nil {
				return err
			}
			if loc.JobID != 0 {
				if _, err := tx.Exec(`UPDATE name_ref_changes SET job_id=? WHERE row_table='prop_archives' AND session_key=? AND row_id=?`, loc.JobID, loc.ChatID, p.ID); err != nil {
					return err
				}
			}
			continue
		}
		id, err := insertProp(ctx, tx, p)
		if err != nil {
			return err
		}
		if rowIDs != nil {
			rowIDs[fmt.Sprintf("prop_archives/%d", p.ID)] = id
		}
	}
	return nil
}

func remapCopiedProp(tx *sql.Tx, destination string, p Prop, r *resolver) (Prop, error) {
	for _, field := range []*string{&p.MemoryID, &p.OwnerRef} {
		if *field == "" {
			continue
		}
		ref := canonicalReference(*field)
		if _, stored := detailReferenceBase(ref); field == &p.OwnerRef && !stored {
			continue
		}
		mapped := r.ids[ref]
		if mapped == "" {
			var err error
			mapped, err = existingPropReference(tx, destination, ref)
			if err != nil {
				return Prop{}, err
			}
		}
		// An unresolved link might have been the archive's only protection.
		p.Secret = p.Secret || mapped == ""
		if field == &p.OwnerRef && mapped == "" {
			// A visible memory alone cannot authorize a lost owner link.
			p.MemoryID = ""
		}
		*field = mapped
	}
	return p, nil
}

// A prior copy preserves logical memory IDs and person UIDs. Use those keys
// to resolve links without relying on coincidentally identical generated text.
func existingPropReference(tx *sql.Tx, destination, ref string) (string, error) {
	base, slot, dotted := strings.Cut(ref, ".")
	prefix, table, identity, detail := byte('N'), "names", "person_uid", "''"
	if strings.HasPrefix(base, "M") {
		prefix, table, identity, detail = 'M', "memories", "logical_id", "dst.detail"
	}
	if _, ok := detailID(base, prefix); !ok || dotted && prefix != 'M' {
		return "", nil
	}
	rows, err := tx.Query(`SELECT dst.id,`+detail+` FROM `+table+` src JOIN `+table+` dst ON dst.`+identity+`=src.`+identity+`
		JOIN gen_jobs g ON g.job_id=dst.job_id WHERE src.id=? AND src.`+identity+`<>''
		AND dst.session_key=? AND g.state='done' AND g.source_key NOT LIKE 'remade:%' LIMIT 2`, base[1:], destination)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	var id, data string
	if err := rows.Scan(&id, &data); err != nil {
		return "", err
	}
	if rows.Next() || rows.Err() != nil {
		return "", rows.Err()
	}
	if dotted {
		var m memory.Memory
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			return "", err
		}
		n, _ := strconv.Atoi(slot)
		if _, ok := m.EffectAtSlot(n); !ok {
			return "", nil
		}
		id += "." + slot
	}
	return base[:1] + id, nil
}

func remapPropLocator(ctx context.Context, tx *sql.Tx, copy propCopy) (SourceLocator, error) {
	old := copy.prop.Locator
	next := old
	next.ChatID, next.TurnID = copy.destination, copy.to.Turn
	next.SourceSession, next.SourceTurn = next.ChatID, next.TurnID
	next.JobID, next.Turn, next.Inherited, next.SourceKey = 0, 0, false, ""
	if copy.materialize {
		// Keep the inherited provenance. The frozen branch link is removed by
		// materialization, so this locator becomes out of scope by construction.
		next.Inherited, next.SourceSession, next.SourceTurn = true, old.SourceSession, old.SourceTurn
		next.JobID, next.SourceKey = old.JobID, old.SourceKey
	}
	if next.TurnID == 0 {
		next.RowKey = ""
		return next, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM logical_turns WHERE session_key=? AND NOT greeting AND NOT inactive AND turn_id<=?`, next.ChatID, next.TurnID).Scan(&next.Turn); err != nil {
		return next, err
	}
	to, _, err := readLocatorSource(ctx, tx, &next)
	if err != nil {
		return next, err
	}
	if copy.materialize {
		next.RowKey = matchingPropRow(old, copy.from, to)
		return next, nil
	}
	from, selected, err := readLocatorSource(ctx, tx, &old)
	if err != nil {
		return next, err
	}
	next.RowKey = matchingPropRow(old, from, to)
	if next.RowKey == "" || !sameChatText(from, to) {
		return next, nil
	}
	valid, err := activePropBinding(ctx, tx, old, from, selected)
	if err != nil || !valid {
		return next, err
	}
	_, target, err := readLocatorSource(ctx, tx, &next)
	if err != nil {
		return next, err
	}
	span, ok := sourceSpanText(target.data, old.SpanUnit, old.Start, old.End)
	if !ok || sourceHash(span) != old.ContentHash || target.revision == "" {
		return next, nil
	}
	next.JobID, err = propSourceJob(ctx, tx, to)
	if next.JobID != 0 {
		next.SourceKey, next.RevisionID = to.Key(), target.revision
	}
	return next, err
}

// activePropBinding verifies a sealed span inside an existing write transaction.
func activePropBinding(ctx context.Context, tx *sql.Tx, loc SourceLocator, src memory.Source, selected locatorRow) (bool, error) {
	if selected.state != lifecycle.Active || selected.off || selected.revision == "" || selected.revision != loc.RevisionID || !sourceRevisionValid(loc.RowRole, loc.RevisionID) {
		return false, nil
	}
	span, ok := sourceSpanText(selected.data, loc.SpanUnit, loc.Start, loc.End)
	if !ok || sourceHash(span) != loc.ContentHash {
		return false, nil
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT NOT greeting AND NOT inactive AND NOT off FROM logical_turns WHERE session_key=? AND turn_id=?`, loc.ChatID, loc.TurnID).Scan(&active)
	if err == sql.ErrNoRows || err == nil && !active {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if loc.Inherited {
		parent, ownKey, err := frozenLocatorSource(ctx, tx, loc.ChatID, loc.TurnID)
		if err == sql.ErrNoRows || err == nil && (ownKey != src.Key() || parent.Session != loc.SourceSession || parent.Turn != loc.SourceTurn) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		src = parent
	}
	job, err := propSourceJob(ctx, tx, src)
	return job != 0 && job == loc.JobID && src.Key() == loc.SourceKey, err
}

func matchingPropRow(loc SourceLocator, from, to memory.Source) string {
	if loc.RowRole == "user" {
		for i, row := range from.Members {
			if row.Key == loc.RowKey && i < len(to.Members) {
				return to.Members[i].Key
			}
		}
	} else {
		for i, row := range from.Responses {
			if row.Key == loc.RowKey && i < len(to.Responses) {
				return to.Responses[i].Key
			}
		}
	}
	return ""
}

func replayPropReferences(tx *sql.Tx, job int64, opFor func(string) int64, r *resolver) error {
	if job != 0 {
		return nil // a generation never creates or edits a prop
	}
	candidates := map[int64]bool{}
	if err := journaledRows(tx, "prop_archives", candidates); err != nil {
		return err
	}
	if len(r.ids) > 0 {
		if err := eachOn(tx, `SELECT id,owner_ref FROM prop_archives WHERE owner_ref<>''`, nil, func(rows *sql.Rows) error {
			var id int64
			var ref string
			if err := rows.Scan(&id, &ref); err != nil {
				return err
			}
			if _, mapped := r.ids[canonicalReference(ref)]; mapped {
				candidates[id] = true
			}
			return nil
		}); err != nil {
			return err
		}
	}
	canonicalOp := func(ref string) int64 { return opFor(canonicalReference(ref)) }
	for _, batch := range chunkIDs(sortedIDs(candidates), replayLockBatch) {
		rows, err := chatRows(tx, "prop_archives", `id IN (`+placeholders(len(batch))+`) ORDER BY id FOR UPDATE`, idArgs(batch)...)
		if err != nil {
			return err
		}
		origins, err := referenceOriginsPage(tx, "prop_archives", batch)
		if err != nil {
			return err
		}
		for _, row := range rows {
			id, current := rowInt(row["id"]), rowString(row["owner_ref"])
			next, err := referenceValue(tx, r, origins[id], canonicalOp, rowString(row["session_key"]), rowInt(row["job_id"]), "prop_archives", id, "owner_ref", current, false)
			if err != nil {
				return err
			}
			if next != current {
				if _, err := tx.Exec(`UPDATE prop_archives SET owner_ref=? WHERE id=?`, next, id); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func remapPropReferences(tx *sql.Tx, chat string, r *resolver) error {
	rows, err := chatRows(tx, "prop_archives", `session_key=? AND (owner_ref<>'' OR memory_id<>'')`, chat)
	if err != nil {
		return err
	}
	for _, row := range rows {
		owner, memoryID := rowString(row["owner_ref"]), rowString(row["memory_id"])
		newOwner, newMemory := mapStoredReference(r, owner), mapStoredReference(r, memoryID)
		if owner == newOwner && memoryID == newMemory {
			continue
		}
		if _, err := tx.Exec(`UPDATE prop_archives SET owner_ref=?,memory_id=? WHERE session_key=? AND id=?`, newOwner, newMemory, chat, row["id"]); err != nil {
			return err
		}
	}
	return nil
}

func previewPropReferenceJobs(d *DB, ref string, scope map[referenceJob]bool) error {
	return d.each(`SELECT DISTINCT session_key,job_id,owner_ref FROM prop_archives WHERE owner_ref<>''`, nil, func(rows *sql.Rows) error {
		var item referenceJob
		var owner string
		if err := rows.Scan(&item.session, &item.job, &owner); err != nil {
			return err
		}
		if canonicalReference(owner) == ref {
			scope[item] = true
		}
		return nil
	})
}
