package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// ChatOpResult is also the read-only preview. Counts describe the operation,
// not the amount of available space in the destination.
type ChatOpResult struct {
	CopiedTurns     int      `json:"copied_turns"`
	UnmatchedTurns  int      `json:"unmatched_turns"`
	ExistingTurns   int      `json:"existing_turns"`
	CopiedMemories  int      `json:"copied_memories"`
	DeletedTurns    int      `json:"deleted_turns"`
	DeletedMemories int      `json:"deleted_memories"`
	Branches        []string `json:"branches"`
	// PastReaders: chats that attached the deleted or moved chat as their
	// past (C22); that attachment is removed with it.
	PastReaders []string `json:"past_readers"`
	// Invalidations are used only by the local owners after commit.
	Changed          []string `json:"-"`
	ForgottenSources []string `json:"-"`
}

type chatCopy struct{ from, to memory.Source }

// ErrTrailingUnmatched (1.10 confirm_trailing): the source chat's final
// turn matches no destination turn (the ChatOperation matching rule), so its
// memory would be made and then not copied (a move would delete it).
var ErrTrailingUnmatched = errors.New("trailing_unmatched")

// ErrTrailingNotMade (1.10 confirm_trailing): the source's final turn
// matches a destination turn without memory, but the source job that would
// be copied to it is not done (read in the operation's transaction).
var ErrTrailingNotMade = errors.New("trailing_not_made")

// ChatOperation runs under the pipeline observation lock and the generation
// worker's run lock. All copies, branch materialization and deletion commit
// together. Preview executes only reads (including no auto-increment writes).
func (d *DB) ChatOperation(op, from, to string, dry bool) (ChatOpResult, error) {
	return d.chatOperation(op, from, to, dry, false)
}

// ChatOperationTrailing is ChatOperation for a copy or move run with
// confirm_trailing (1.10): the source's final turn must match a destination
// turn by the same rule (ErrTrailingUnmatched, a preview too), and, not in a
// preview, the matched pair is read again in the operation's transaction:
// unless the destination turn already has memory, the source job copied to
// it must be done (ErrTrailingNotMade). Nothing is written on either error.
func (d *DB) ChatOperationTrailing(op, from, to string, dry bool) (ChatOpResult, error) {
	return d.chatOperation(op, from, to, dry, op == "copy" || op == "move")
}

func (d *DB) chatOperation(op, from, to string, dry, trailing bool) (ChatOpResult, error) {
	out := ChatOpResult{Branches: []string{}, PastReaders: []string{}}
	if op != "delete" && op != "copy" && op != "move" {
		return out, fmt.Errorf("unknown_chat_operation")
	}
	if from == "" || (op != "delete" && (to == "" || from == to)) {
		return out, fmt.Errorf("invalid_chats")
	}
	if !dry {
		defer d.beginVectorWrite()()
		defer d.invalidateKnown() // after the commit
	}
	s, found, err := d.LoadSession(from)
	if err != nil {
		return out, err
	}
	if !found {
		s = lifecycle.NewSession(from)
	}
	var pairs []chatCopy
	// the source's final turn (confirm_trailing): matched, and its pair when
	// it is copied (nil when the destination turn has memory already)
	var trailingPair *chatCopy
	trailingMatched := false
	if op != "delete" {
		dest, ok, err := d.LoadSession(to)
		if err != nil {
			return out, err
		}
		var target []memory.ScopedTurn
		if ok {
			target = memory.Own(dest)
		}
		own := memory.Own(s)
		for i, t := range own {
			if i >= len(target) || !sameChatText(t.OwnSource(), target[i].OwnSource()) {
				out.UnmatchedTurns++
				continue
			}
			last := i == len(own)-1
			trailingMatched = trailingMatched || last
			// A copied parent turn reads the parent's current memory; an
			// unmade parent can instead have the branch's own generation.
			src, err := d.chatReadSource(t)
			if err != nil {
				return out, err
			}
			p, err := d.chatReadSource(target[i])
			if err != nil {
				return out, err
			}
			var n int
			if err := d.sql.QueryRow(`SELECT COUNT(*) FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE g.session_key=? AND g.turn_id=? AND g.source_key=?`, p.Session, p.Turn, p.Key()).Scan(&n); err != nil {
				return out, err
			}
			if n > 0 {
				out.ExistingTurns++
				continue
			}
			pairs = append(pairs, chatCopy{src, target[i].OwnSource()})
			if last {
				trailingPair = &chatCopy{src, target[i].OwnSource()}
			}
		}
		if trailing && len(own) > 0 && !trailingMatched {
			return out, ErrTrailingUnmatched
		}
	}
	var protection *AwarenessBook
	allowed := map[string]bool{from: true}
	for _, turn := range memory.ScopeOf(s) {
		allowed[turn.Source.Session] = true
		allowed[turn.OwnSource().Session] = true
	}
	if op != "delete" && !dry && len(pairs) > 0 {
		known, err := d.CurrentKnown(s)
		if err != nil {
			return out, err
		}
		protection = NewAwarenessBook(known)
	}
	// Include descendants whose recorded source points straight to this
	// ancestor, even when their immediate parent is another branch.
	children := map[string][]chatCopy{}
	if op != "copy" {
		keys, err := d.SessionKeys()
		if err != nil {
			return out, err
		}
		for _, key := range keys {
			if key == from {
				continue
			}
			child, ok, err := d.LoadSession(key)
			if err != nil {
				return out, err
			}
			if !ok {
				continue
			}
			for _, t := range memory.Own(child) {
				if t.Inherited && t.Source.Session == from {
					children[key] = append(children[key], chatCopy{t.Source, t.OwnSource()})
				}
			}
			if child.BranchOf[0] == from || len(children[key]) > 0 {
				out.Branches = append(out.Branches, strings.TrimPrefix(key, "chat:"))
			}
		}
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if trailing && !dry {
		current, found, err := loadSessionOn(tx, from)
		if err != nil {
			return out, err
		}
		if found {
			own := memory.Own(current)
			if len(own) > 0 {
				destination, exists, err := loadSessionOn(tx, to)
				if err != nil {
					return out, err
				}
				if !exists {
					return out, ErrTrailingUnmatched
				}
				target := memory.Own(destination)
				last := len(own) - 1
				if last >= len(target) || !sameChatText(own[last].OwnSource(), target[last].OwnSource()) {
					return out, ErrTrailingUnmatched
				}
			}
		}
	}
	if trailing && !dry && trailingPair != nil {
		// the final turn's memory is copied by this transaction: its job is
		// done now, or nothing runs (a move never deletes it uncopied)
		var done int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=? AND state='done'`, trailingPair.from.Session, trailingPair.from.Turn, trailingPair.from.Key()).Scan(&done); err != nil {
			return out, err
		}
		if done == 0 {
			return out, ErrTrailingNotMade
		}
	}
	if op != "delete" {
		turns, memories, r, err := copyChatJobs(tx, pairs, dry, false, copyChatContext{protection: protection, manualOwner: from, allowed: allowed})
		if err != nil {
			return out, err
		}
		if !dry {
			// what the user set in the chat's body screen goes with its memory
			if err := copyBodyOwned(tx, from, to, r, op == "move"); err != nil {
				return out, err
			}
		}
		out.CopiedTurns, out.CopiedMemories = turns, memories
		out.Changed = append(out.Changed, to)
	}
	if op != "copy" {
		// Work in a deterministic order; remap the child's later references
		// too, so its own views/links do not point at the removed ancestor.
		var keys []string
		for key := range children {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, _, _, err := copyChatJobs(tx, children[key], dry, true, copyChatContext{allowed: allowed}); err != nil {
				return out, err
			}
			if !dry {
				for _, p := range children[key] {
					if _, err := tx.Exec(`DELETE FROM branch_copies WHERE session_key=? AND turn_id=?`, key, p.to.Turn); err != nil {
						return out, err
					}
				}
			}
			out.Changed = append(out.Changed, key)
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM logical_turns WHERE session_key=? AND NOT greeting`, from).Scan(&out.DeletedTurns); err != nil {
			return out, err
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE session_key=?`, from).Scan(&out.DeletedMemories); err != nil {
			return out, err
		}
		if err := eachOn(tx, `SELECT source_key FROM gen_jobs WHERE session_key=?`, []any{from}, func(r *sql.Rows) error {
			var k string
			if err := r.Scan(&k); err != nil {
				return err
			}
			out.ForgottenSources = append(out.ForgottenSources, k)
			return nil
		}); err != nil {
			return out, err
		}
		// A chat whose attached past reads this chat's memory (attached from
		// it, or through another chat's past): that memory goes with it, so
		// those past turns go too (the reader's own turns and the past it
		// reads from other chats stay).
		if err := eachOn(tx, `SELECT DISTINCT session_key FROM session_past WHERE (source_chat=? OR own_chat=?) AND session_key<>? ORDER BY session_key`, []any{from, from, from}, func(r *sql.Rows) error {
			var k string
			if err := r.Scan(&k); err != nil {
				return err
			}
			out.PastReaders = append(out.PastReaders, strings.TrimPrefix(k, "chat:"))
			out.Changed = append(out.Changed, k)
			return nil
		}); err != nil {
			return out, err
		}
		if !dry {
			if _, err := tx.Exec(`DELETE FROM session_past WHERE source_chat=? AND session_key<>?`, from, from); err != nil {
				return out, err
			}
			// a copy that chat made as its own: the source it copies is still read
			if _, err := tx.Exec(`UPDATE session_past SET own_source=NULL, own_chat=NULL WHERE own_chat=? AND session_key<>?`, from, from); err != nil {
				return out, err
			}
			if err := deleteChatRows(tx, from); err != nil {
				return out, err
			}
		}
		out.Changed = append(out.Changed, from)
	}
	if dry {
		return out, nil
	}
	return out, tx.Commit()
}

// Matching is exactly the user-selected order + input/reply body contract;
// row IDs, timestamps, confirmation and revision numbers do not participate.
func sameChatText(a, b memory.Source) bool {
	if len(a.Members) != len(b.Members) || len(a.Responses) != len(b.Responses) {
		return false
	}
	for i, m := range a.Members {
		if m.Data != b.Members[i].Data {
			return false
		}
	}
	for i, r := range a.Responses {
		if r.Data != b.Responses[i].Data {
			return false
		}
	}
	return true
}

func (d *DB) chatReadSource(t memory.ScopedTurn) (memory.Source, error) {
	ids, err := d.CurrentJobs([]memory.Source{t.Source})
	if err != nil {
		return memory.Source{}, err
	}
	if t.Inherited && len(ids) == 0 {
		return t.OwnSource(), nil
	}
	return t.Source, nil
}

// These are all session-owned tables in schema.go, memory_schema.go,
// search_index.go and chats.go. Child rows without session_key go first.
var chatSessionTables = []string{"memory_user_marks", "name_merges", "name_ref_changes", "search_words", "search_refs", "names", "name_relations", "memories", "mentions", "awareness", "scenes", "scene_marks", "links", "gen_grants", "gen_jobs", "turn_members", "response_rows", "revisions", "logical_turns", "session_branch", "branch_copies", "session_past", "session_progress", "lifecycle_events", "chat_labels", "delivery_traces", "body_events", "body_settings"}

func deleteChatRows(tx *sql.Tx, key string) error {
	var hashes []string
	if err := eachOn(tx, `SELECT doc_hash FROM memories WHERE session_key=? AND doc_hash<>'' UNION
		SELECT l.doc_hash FROM memory_embedding_links l JOIN memories m ON m.id=l.memory_id WHERE m.session_key=?`, []any{key, key}, func(r *sql.Rows) error {
		var hash string
		if err := r.Scan(&hash); err != nil {
			return err
		}
		hashes = append(hashes, hash)
		return nil
	}); err != nil {
		return err
	}
	for _, table := range []string{"memory_was"} {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE memory_id IN (SELECT id FROM memories WHERE session_key=?)`, key); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM memory_revisions WHERE job_id IN (SELECT job_id FROM gen_jobs WHERE session_key=?)`, key); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM gen_items WHERE job_id IN (SELECT job_id FROM gen_jobs WHERE session_key=?)`, key); err != nil {
		return err
	}
	for _, table := range chatSessionTables {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE session_key=?`, key); err != nil {
			return fmt.Errorf("delete %s: %w", table, err)
		}
	}
	// chat_id2 alone is another chat's observation, retained byte-for-byte.
	if _, err := tx.Exec(`DELETE FROM raw_observations WHERE chat_id=?`, strings.TrimPrefix(key, "chat:")); err != nil {
		return err
	}
	// The durable scrub also owns obligations for unowned and secondary
	// observations, so deleting the chat must retain the pending work.
	var dims []int
	if err := eachOn(tx, `SELECT DISTINCT dim FROM embedding_models`, nil, func(r *sql.Rows) error {
		var n int
		if err := r.Scan(&n); err != nil {
			return err
		}
		dims = append(dims, n)
		return nil
	}); err != nil {
		return err
	}
	for _, dim := range dims {
		for _, hash := range hashes {
			if _, err := tx.Exec(fmt.Sprintf(`DELETE v FROM embedding_vectors_%d v WHERE v.text_hash=? AND NOT EXISTS (SELECT 1 FROM memories m WHERE m.doc_hash=v.text_hash) AND NOT EXISTS (SELECT 1 FROM memory_embedding_links l WHERE l.doc_hash=v.text_hash)`, dim), hash); err != nil {
				return err
			}
		}
	}
	return nil
}

// A raw row clone keeps job diagnostics, optional fields and exact quotes.
// Only typed reference columns are remapped; prose that happens to contain
// an ID is never rewritten.
type chatRow map[string]any

func chatRows(tx *sql.Tx, table, where string, args ...any) ([]chatRow, error) {
	r, err := tx.Query(`SELECT * FROM `+table+` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cols, err := r.Columns()
	if err != nil {
		return nil, err
	}
	var out []chatRow
	for r.Next() {
		v := make([]any, len(cols))
		p := make([]any, len(cols))
		for i := range v {
			p[i] = &v[i]
		}
		if err := r.Scan(p...); err != nil {
			return nil, err
		}
		row := chatRow{}
		for i, c := range cols {
			if b, ok := v[i].([]byte); ok {
				v[i] = string(b)
			}
			row[c] = v[i]
		}
		out = append(out, row)
	}
	return out, r.Err()
}

// chatRowsOfJobs reads a table's rows of the jobs in the order of the numeric
// column order ("": in none).
func chatRowsOfJobs(tx *sql.Tx, table, order string, jobs []int64) ([]chatRow, error) {
	by := ""
	if order != "" {
		by = " ORDER BY " + order
	}
	var out []chatRow
	if err := inJobChunks(jobs, func(in string, args []any) error {
		rows, err := chatRows(tx, table, `job_id IN `+in+by, args...)
		out = append(out, rows...)
		return err
	}); err != nil {
		return nil, err
	}
	if order != "" {
		sortChatRows(out, order)
	}
	return out, nil
}

// nameMergesOfJobs reads the merges the jobs own or whose reference changes
// they own, each once, in the order of their ids.
func nameMergesOfJobs(tx *sql.Tx, jobs []int64) ([]chatRow, error) {
	var out []chatRow
	seen := map[int64]bool{}
	if err := inJobChunks(jobs, func(in string, args []any) error {
		rows, err := chatRows(tx, "name_merges", `job_id IN `+in+` OR id IN (SELECT merge_id FROM name_ref_changes WHERE job_id IN `+in+`) ORDER BY id`, append(append([]any{}, args...), args...)...)
		for _, row := range rows {
			if id := rowInt(row["id"]); !seen[id] {
				seen[id] = true
				out = append(out, row)
			}
		}
		return err
	}); err != nil {
		return nil, err
	}
	sortChatRows(out, "id")
	return out, nil
}

func sortChatRows(rows []chatRow, column string) {
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = rowInt(row[column])
	}
	sortByID(ids, rows)
}

func rowString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func rowInt(v any) int64 { n, _ := strconv.ParseInt(rowString(v), 10, 64); return n }
func insertChatRow(tx *sql.Tx, table string, row chatRow, omit string) (int64, error) {
	var cols []string
	for k := range row {
		if k != omit {
			cols = append(cols, k)
		}
	}
	sort.Strings(cols)
	args := make([]any, len(cols))
	for i, c := range cols {
		args[i] = row[c]
	}
	r, err := tx.Exec(`INSERT INTO `+table+` (`+strings.Join(cols, ",")+`) VALUES (`+strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",")+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("copy %s: %w", table, err)
	}
	return r.LastInsertId()
}

// chatColumnRefs lists the references a copied column holds: a memory's
// about may name several subjects ("N2,N3").
func chatColumnRefs(col, v string) []string {
	if col == "about" && memory.CompositeAbout(v) {
		return memory.SplitAbout(v)
	}
	return []string{v}
}

// chatColumnRef remaps a copied column; a composite about part by part.
func chatColumnRef(r *resolver, col, v string) string {
	if col == "about" {
		return memory.MapAbout(v, r.ref)
	}
	return mapStoredReference(r, v)
}

type chatTable struct {
	name, prefix string
	refs         []string
}

var chatItemTables = []chatTable{
	{"names", "N", nil}, {"name_relations", "R", []string{"name_ref", "same_as"}},
	{"memories", "M", []string{"about", "owner", "scene"}}, {"scenes", "S", nil},
	{"links", "L", []string{"from_ref", "to_ref"}},
	{"mentions", "", []string{"target"}}, {"awareness", "", []string{"target", "who", "from_who", "ref"}},
	{"scene_marks", "", []string{"scene"}},
	{"search_words", "", []string{"item"}}, {"search_refs", "", []string{"item", "ref"}},
	{"gen_items", "", []string{"item_id"}},
	{"body_events", "", []string{"who"}},
}

type copyChatContext struct {
	protection  *AwarenessBook
	manualOwner string
	allowed     map[string]bool
}

func copyChatJobs(tx *sql.Tx, pairs []chatCopy, dry, materialize bool, context ...copyChatContext) (int, int, *resolver, error) {
	jobs := map[int64]int64{}
	ids := map[string]string{}
	var sourceJobs []int64
	turns, mems := 0, 0
	var destination string
	for _, p := range pairs {
		// Only a finished result is carried: a parent's failed or pending job
		// never replaces the destination's own completed generation.
		rows, err := chatRows(tx, "gen_jobs", `session_key=? AND turn_id=? AND source_key=? AND state='done'`, p.from.Session, p.from.Turn, p.from.Key())
		if err != nil {
			return 0, 0, nil, err
		}
		if len(rows) == 0 {
			continue
		}
		row := rows[0]
		old := rowInt(row["job_id"])
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE job_id=?`, old).Scan(&n); err != nil {
			return 0, 0, nil, err
		}
		// Explicit copy leaves existing memory alone. Materialization instead
		// preserves the parent's currently visible result over a hidden child
		// fallback made while the parent was still unmade.
		existing, err := chatRows(tx, "gen_jobs", `session_key=? AND turn_id=? AND source_key=?`, p.to.Session, p.to.Turn, p.to.Key())
		if err != nil {
			return 0, 0, nil, err
		}
		if len(existing) > 0 {
			var have int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE job_id=?`, existing[0]["job_id"]).Scan(&have); err != nil {
				return 0, 0, nil, err
			}
			if have > 0 && !materialize {
				continue
			}
		}
		turns++
		mems += n
		if dry {
			continue
		}
		if len(existing) > 0 {
			if err := deleteChatJob(tx, rowInt(existing[0]["job_id"])); err != nil {
				return 0, 0, nil, err
			}
		}
		b, _ := json.Marshal(p.to)
		row["session_key"], row["turn_id"], row["source_key"], row["source"] = p.to.Session, p.to.Turn, p.to.Key(), string(b)
		row["cache_read_tokens"], row["cache_write_tokens"], row["cache_model_mixed"] = nil, nil, 0
		id, err := insertChatRow(tx, "gen_jobs", row, "job_id")
		if err != nil {
			return 0, 0, nil, err
		}
		jobs[old] = id
		if err := copyJobPayload(tx, old, id); err != nil {
			return 0, 0, nil, err
		}
		sourceJobs = append(sourceJobs, old)
		destination = p.to.Session
		// Copy retired ancestry as destination-owned jobs, not foreign parent IDs.
		ancestor := rowInt(row["parent_job"])
		for ancestor != 0 && jobs[ancestor] == 0 {
			anc, err := chatRows(tx, "gen_jobs", `job_id=?`, ancestor)
			if err != nil {
				return 0, 0, nil, err
			}
			if len(anc) == 0 {
				break
			}
			a := anc[0]
			previous := rowInt(a["parent_job"])
			a["session_key"], a["turn_id"], a["source"] = p.to.Session, p.to.Turn, string(b)
			a["source_key"] = fmt.Sprintf("remade:copy:%d:%d", id, ancestor)
			a["cache_read_tokens"], a["cache_write_tokens"], a["cache_model_mixed"] = nil, nil, 0
			copied, err := insertChatRow(tx, "gen_jobs", a, "job_id")
			if err != nil {
				return 0, 0, nil, err
			}
			jobs[ancestor] = copied
			if err := copyJobPayload(tx, ancestor, copied); err != nil {
				return 0, 0, nil, err
			}
			sourceJobs = append(sourceJobs, ancestor)
			ancestor = previous
		}
	}
	if dry || len(sourceJobs) == 0 {
		return turns, mems, nil, nil
	}
	for old, id := range jobs {
		var parent sql.NullInt64
		if err := tx.QueryRow(`SELECT parent_job FROM gen_jobs WHERE job_id=?`, old).Scan(&parent); err != nil {
			return 0, 0, nil, err
		}
		if _, err := tx.Exec(`UPDATE gen_jobs SET parent_job=? WHERE job_id=?`, nullableParent(jobs[parent.Int64]), id); err != nil {
			return 0, 0, nil, err
		}
	}
	revisions, err := chatRowsOfJobs(tx, "memory_revisions", "write_seq", sourceJobs)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, row := range revisions {
		row["job_id"] = jobs[rowInt(row["job_id"])]
		row["parent_job"] = nullableParent(jobs[rowInt(row["parent_job"])])
		if _, err := insertChatRow(tx, "memory_revisions", row, "write_seq"); err != nil {
			return 0, 0, nil, err
		}
	}
	// Allocate every ID first, across every copied turn, before rewriting
	// cross-turn references. Same-named source entities stay distinct.
	rowsByTable := map[string][]chatRow{}
	rowIDs := map[string]int64{}
	for _, spec := range chatItemTables {
		order := ""
		if spec.name != "gen_items" && spec.name != "search_words" && spec.name != "search_refs" {
			order = "id"
		}
		rows, err := chatRowsOfJobs(tx, spec.name, order, sourceJobs)
		if err != nil {
			return 0, 0, nil, err
		}
		for _, row := range rows {
			row["job_id"] = jobs[rowInt(row["job_id"])]
			if origin := rowInt(row["origin_job"]); origin != 0 {
				if mapped := jobs[origin]; mapped != 0 {
					row["origin_job"] = mapped
				}
			}
			if _, ok := row["session_key"]; ok {
				row["session_key"] = destination
			}
			if spec.prefix != "" {
				oldRow := rowString(row["id"])
				old := spec.prefix + rowString(row["id"])
				id, err := insertChatRow(tx, spec.name, row, "id")
				if err != nil {
					return 0, 0, nil, err
				}
				ids[old] = fmt.Sprintf("%s%d", spec.prefix, id)
				row["id"] = id
				rowIDs[spec.name+"/"+oldRow] = id
				if spec.name == "memories" {
					if _, err := tx.Exec(`INSERT INTO memory_embedding_links(memory_id,space_key,doc_hash,doc_revision)
						SELECT ?,space_key,doc_hash,doc_revision FROM memory_embedding_links WHERE memory_id=?`, id, oldRow); err != nil {
						return 0, 0, nil, err
					}
				}
			}
		}
		rowsByTable[spec.name] = rows
	}
	// Names referenced from an unpaired source turn still need their own
	// distinct destination IDs. Do not copy that turn's unrelated memories.
	needed := map[string]bool{}
	if len(context) > 0 && context[0].manualOwner != "" {
		owner := context[0].manualOwner
		facts, err := chatRows(tx, "body_events", `session_key=? AND job_id=0`, owner)
		if err != nil {
			return 0, 0, nil, err
		}
		for _, fact := range facts {
			for _, ref := range bodyEventRefs(rowString(fact["detail"])) {
				if strings.HasPrefix(ref, "N") {
					needed[ref] = true
				}
			}
		}
		settings, err := findTexts(tx, `SELECT who FROM body_settings WHERE session_key=? AND who<>''`, owner)
		if err != nil {
			return 0, 0, nil, err
		}
		for _, who := range settings {
			if strings.HasPrefix(who, "N") {
				needed[who] = true
			}
		}
	}
	// A derived record whose source was excluded from a selective copy
	// retains the unresolved audiences evaluated by the production reader.
	// These are boundary coordinates only, with no copied source quotation.
	if len(context) > 0 && context[0].protection != nil {
		for _, row := range rowsByTable["memories"] {
			var m memory.Memory
			if err := json.Unmarshal([]byte(rowString(row["detail"])), &m); err != nil {
				return 0, 0, nil, err
			}
			for _, a := range context[0].protection.RecordProvenance(m.ID) {
				base, _, _ := strings.Cut(a.Target, ".")
				if ids[base] != "" || !isAwarenessBoundary(a.KnownAwareness) {
					continue
				}
				if strings.HasPrefix(a.Who, "N") {
					needed[a.Who] = true
				}
				rowsByTable["awareness"] = append(rowsByTable["awareness"], chatRow{
					"session_key": destination, "job_id": row["job_id"], "target": m.ID,
					"kind": a.Kind, "who": a.Who, "via": "", "from_who": "", "extent": "", "part": "", "ref": "", "q": "",
				})
			}
		}
	}
	var marks []chatRow
	markSeen := map[int64]bool{}
	for _, p := range pairs {
		// Only turns actually copied can contribute marks.
		var old int64
		if err := tx.QueryRow(`SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=?`, p.from.Session, p.from.Turn, p.from.Key()).Scan(&old); err == sql.ErrNoRows {
			continue
		} else if err != nil {
			return 0, 0, nil, err
		}
		if jobs[old] == 0 {
			continue
		}
		rows, err := chatRows(tx, "memory_user_marks", `session_key=? AND turn_id=?`, p.from.Session, p.from.Turn)
		if err != nil {
			return 0, 0, nil, err
		}
		for _, row := range rows {
			oldID := rowInt(row["memory_id"])
			if markSeen[oldID] {
				continue
			}
			markSeen[oldID] = true
			row["session_key"], row["turn_id"] = p.to.Session, p.to.Turn
			var m memory.Memory
			if err = json.Unmarshal([]byte(rowString(row["origin"])), &m); err != nil {
				return 0, 0, nil, err
			}
			for _, ref := range memory.NameRefs(m) {
				if strings.HasPrefix(ref, "N") {
					needed[ref] = true
				}
			}
			// the people of the user's awareness ops go with them (1.10)
			for _, op := range manualAwarenessOf(rowString(row["origin"])) {
				if strings.HasPrefix(op.Who, "N") {
					needed[op.Who] = true
				}
			}
			key := fmt.Sprintf("M%d", oldID)
			if ids[key] == "" {
				// Reserve a new memory ID for a tombstone without creating a live row.
				res, err := tx.Exec(`INSERT INTO memories(session_key,job_id,kind,body,q,detail) VALUES (?,?,'fact','','','{}')`, destination, jobs[old])
				if err != nil {
					return 0, 0, nil, err
				}
				id, err := res.LastInsertId()
				if err != nil {
					return 0, 0, nil, err
				}
				if _, err = tx.Exec(`DELETE FROM memories WHERE id=?`, id); err != nil {
					return 0, 0, nil, err
				}
				ids[key] = fmt.Sprintf("M%d", id)
			}
			row["memory_id"] = strings.TrimPrefix(ids[key], "M")
			marks = append(marks, row)
		}
	}
	journal, err := chatRowsOfJobs(tx, "name_ref_changes", "id", sourceJobs)
	if err != nil {
		return 0, 0, nil, err
	}
	operations, err := nameMergesOfJobs(tx, sourceJobs)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, row := range journal {
		for _, col := range []string{"origin_ref", "before_ref", "after_ref"} {
			if v := rowString(row[col]); strings.HasPrefix(v, "N") {
				needed[v] = true
			}
		}
	}
	for _, row := range operations {
		needed[rowString(row["keep_ref"])], needed[rowString(row["merge_ref"])] = true, true
	}
	for _, spec := range chatItemTables {
		for _, row := range rowsByTable[spec.name] {
			if spec.name == "search_refs" || (spec.name == "search_words" && rowString(row["field"]) != "mention") {
				continue // these derived rows are rebuilt from typed detail below
			}
			for _, col := range spec.refs {
				for _, v := range chatColumnRefs(col, rowString(row[col])) {
					if strings.HasPrefix(v, "N") {
						needed[v] = true
					}
				}
			}
			if spec.name == "memories" {
				var m memory.Memory
				if err := json.Unmarshal([]byte(rowString(row["detail"])), &m); err != nil {
					return 0, 0, nil, err
				}
				memoryReferenceSlots(&m, func(_ string, ref *string) {
					if strings.HasPrefix(*ref, "N") {
						needed[*ref] = true
					}
				})
			}
			if spec.name == "body_events" {
				for _, ref := range bodyEventRefs(rowString(row["detail"])) {
					if strings.HasPrefix(ref, "N") {
						needed[ref] = true
					}
				}
			}
		}
	}
	var allowed map[string]bool
	if len(context) > 0 {
		allowed = context[0].allowed
	}
	journal, operations, err = copyNameDependencies(tx, destination, jobs, sourceJobs, ids, rowIDs, rowsByTable, needed, journal, operations, allowed)
	if err != nil {
		return 0, 0, nil, err
	}
	var nameRefs []string
	for ref := range needed {
		nameRefs = append(nameRefs, ref)
	}
	sort.Strings(nameRefs)
	for len(nameRefs) > 0 {
		ref := nameRefs[0]
		nameRefs = nameRefs[1:]
		if ids[ref] != "" {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimPrefix(ref, "N"), 10, 64)
		if err != nil {
			continue
		}
		rows, err := chatRows(tx, "names", `id=?`, n)
		if err != nil {
			return 0, 0, nil, err
		}
		if len(rows) == 0 {
			continue
		}
		row := rows[0]
		if allowed != nil && !allowed[rowString(row["session_key"])] {
			continue
		}
		originalJob := row["job_id"]
		row["q"] = "" // the unpaired source text is not part of the copy
		row["session_key"], row["job_id"] = destination, jobs[sourceJobs[0]]
		id, err := insertChatRow(tx, "names", row, "id")
		if err != nil {
			return 0, 0, nil, err
		}
		ids[ref] = fmt.Sprintf("N%d", id)
		// A dependency name carries its own disclosure/knowledge rows too.
		// Their people can in turn need distinct name definitions.
		aware, err := chatRows(tx, "awareness", `job_id=? AND target=? ORDER BY id`, originalJob, ref)
		if err != nil {
			return 0, 0, nil, err
		}
		for _, a := range aware {
			a["session_key"], a["job_id"] = destination, jobs[sourceJobs[0]]
			a["q"] = ""
			rowsByTable["awareness"] = append(rowsByTable["awareness"], a)
			for _, col := range []string{"who", "from_who", "ref"} {
				v := rowString(a[col])
				if strings.HasPrefix(v, "N") && !needed[v] {
					needed[v] = true
					nameRefs = append(nameRefs, v)
				}
			}
		}
	}
	for _, row := range rowsByTable["memories"] {
		var m memory.Memory
		if err := json.Unmarshal([]byte(rowString(row["detail"])), &m); err != nil {
			return 0, 0, nil, err
		}
		for i := range m.Effects {
			if mapped := ids[m.ID]; mapped != "" {
				ids[m.EffectRef(i)] = mapped + "." + strconv.Itoa(m.EffectSlot(i))
			}
		}
	}
	r := resolver{ids: ids}
	// Retired coordinates can outlive the memory row. Reserve an ID in the
	// destination namespace even when there is no live row to clone.
	for _, row := range rowsByTable["awareness"] {
		inner, retired := strings.CutPrefix(rowString(row["target"]), retiredBasisPrefix)
		if !retired || ids[inner] != "" {
			continue
		}
		res, err := tx.Exec(`INSERT INTO memories(session_key,job_id,kind,body,q,detail) VALUES (?,?,'fact','','','{}')`, destination, row["job_id"])
		if err != nil {
			return 0, 0, nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return 0, 0, nil, err
		}
		if _, err := tx.Exec(`DELETE FROM memories WHERE id=?`, id); err != nil {
			return 0, 0, nil, err
		}
		ids[inner] = fmt.Sprintf("M%d", id)
	}
	// The opaque subject key is derived from structured coordinates. A
	// copied active replacement must match the copied retired marker.
	subjectKeys := map[string]string{}
	for _, row := range rowsByTable["memories"] {
		var m memory.Memory
		if err := json.Unmarshal([]byte(rowString(row["detail"])), &m); err != nil {
			return 0, 0, nil, err
		}
		if key := basisSubjectKey(m); key != "" {
			subjectKeys[key] = basisSubjectKey(r.memory(m))
		}
	}
	for _, row := range rowsByTable["awareness"] {
		if rowString(row["kind"]) == retiredBasisKind {
			if key := subjectKeys[rowString(row["part"])]; key != "" {
				row["part"] = key
			}
		}
	}
	for _, row := range marks {
		var m memory.Memory
		json.Unmarshal([]byte(rowString(row["origin"])), &m)
		// Same rule as carryRevision: a stored key that no longer derives from
		// the stored origin (its quotation was scrubbed) is opaque and kept.
		stored := rowString(row["origin_key"])
		derived := stored == ""
		if !derived {
			key, err := originKeyOn(tx, m)
			if err != nil {
				return 0, 0, nil, err
			}
			derived = key == stored
		}
		// the user's awareness ops (1.10) are kept, their people remapped
		// (their targets are relative to the memory)
		manual := manualAwarenessOf(rowString(row["origin"]))
		for k := range manual {
			manual[k].Who = r.ref(manual[k].Who)
		}
		m = r.memory(m)
		m.ID = r.ref(m.ID)
		b, _ := json.Marshal(m)
		origin, err := withManualAwareness(string(b), manual)
		if err != nil {
			return 0, 0, nil, err
		}
		row["origin"] = origin
		// Preserve opaque keys after source purging, otherwise use canonical names.
		if derived && (m.Q != "" || m.Body != "") {
			key, err := originKeyOn(tx, m)
			if err != nil {
				return 0, 0, nil, err
			}
			row["origin_key"] = key
		}
		if _, err := insertChatRow(tx, "memory_user_marks", row, ""); err != nil {
			return 0, 0, nil, err
		}
	}
	for _, spec := range chatItemTables {
		for _, row := range rowsByTable[spec.name] {
			if spec.name == "search_refs" || (spec.name == "search_words" && rowString(row["field"]) != "mention") {
				continue
			}
			for _, col := range spec.refs {
				row[col] = chatColumnRef(&r, col, rowString(row[col]))
			}
			if spec.name == "memories" {
				var m memory.Memory
				json.Unmarshal([]byte(rowString(row["detail"])), &m)
				m = r.memory(m)
				m.ID = "M" + rowString(row["id"])
				if err := writeMemoryMirrors(tx, destination, rowInt(row["job_id"]), rowInt(row["id"]), m); err != nil {
					return 0, 0, nil, err
				}
				continue
			}
			if spec.name == "body_events" {
				row["detail"] = remapBodyEvent(rowString(row["detail"]), &r)
			}
			if spec.prefix != "" {
				if err := updateChatRow(tx, spec.name, row, "id"); err != nil {
					return 0, 0, nil, err
				}
			} else {
				omit := "id"
				if spec.name == "gen_items" || spec.name == "search_words" || spec.name == "search_refs" {
					omit = ""
				}
				id, err := insertChatRow(tx, spec.name, row, omit)
				if err != nil {
					return 0, 0, nil, err
				}
				if omit == "id" {
					rowIDs[spec.name+"/"+rowString(row["id"])] = id
				}
			}
		}
	}
	if err := copyNameReferenceRecords(tx, destination, jobs, sourceJobs, rowIDs, &r, journal, operations); err != nil {
		return 0, 0, nil, err
	}
	// Existing later child records can refer to the newly owned past.
	if materialize {
		if err := remapChatReferences(tx, destination, &r); err != nil {
			return 0, 0, nil, err
		}
	}
	return turns, mems, &r, nil
}

func updateChatRow(tx *sql.Tx, table string, row chatRow, key string) error {
	var cols []string
	for c := range row {
		if c != key {
			cols = append(cols, c)
		}
	}
	sort.Strings(cols)
	var sets []string
	var args []any
	for _, c := range cols {
		sets = append(sets, c+"=?")
		args = append(args, row[c])
	}
	args = append(args, row[key])
	_, err := tx.Exec(`UPDATE `+table+` SET `+strings.Join(sets, ",")+` WHERE `+key+`=?`, args...)
	return err
}

func deleteChatJob(tx *sql.Tx, job int64) error {
	if _, err := tx.Exec(`DELETE FROM name_ref_changes WHERE job_id=?`, job); err != nil {
		return err
	}
	// Remove only operation edges owned by this discarded job.
	if _, err := tx.Exec(`DELETE FROM name_relations WHERE id IN (SELECT relation_id FROM name_merges WHERE job_id=?)`, job); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM name_merges WHERE job_id=?`, job); err != nil {
		return err
	}
	// The replaced job's write history goes with it.
	if _, err := tx.Exec(`DELETE FROM memory_revisions WHERE job_id=?`, job); err != nil {
		return err
	}
	for _, table := range []string{"memory_was"} {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE memory_id IN (SELECT id FROM memories WHERE job_id=?)`, job); err != nil {
			return err
		}
	}
	for _, spec := range chatItemTables {
		if _, err := tx.Exec(`DELETE FROM `+spec.name+` WHERE job_id=?`, job); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`DELETE FROM gen_jobs WHERE job_id=?`, job)
	return err
}

func remapChatReferences(tx *sql.Tx, key string, r *resolver) error {
	if err := remapNameReferenceRecords(tx, key, r); err != nil {
		return err
	}
	if err := remapChatMarksAndSettings(tx, key, r); err != nil {
		return err
	}
	subjectKeys := map[string]string{}
	for _, spec := range chatItemTables {
		if len(spec.refs) == 0 || spec.name == "gen_items" {
			continue
		}
		rows, err := chatRows(tx, spec.name, `session_key=?`, key)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if spec.name == "search_words" || spec.name == "search_refs" {
				continue
			} // copied index rows were remapped above
			if spec.name == "memories" {
				var m memory.Memory
				if err := json.Unmarshal([]byte(rowString(row["detail"])), &m); err != nil {
					return err
				}
				after := r.memory(m)
				if old := basisSubjectKey(m); old != "" {
					subjectKeys[old] = basisSubjectKey(after)
				}
				if err := writeMemoryMirrors(tx, key, rowInt(row["job_id"]), rowInt(row["id"]), after); err != nil {
					return err
				}
				continue
			}
			for _, col := range spec.refs {
				row[col] = chatColumnRef(r, col, rowString(row[col]))
			}
			if spec.name == "awareness" && rowString(row["kind"]) == retiredBasisKind {
				if subject := subjectKeys[rowString(row["part"])]; subject != "" {
					row["part"] = subject
				}
			}
			if spec.name == "body_events" {
				row["detail"] = remapBodyEvent(rowString(row["detail"]), r)
			}
			if err := updateChatRow(tx, spec.name, row, "id"); err != nil {
				return err
			}
		}
	}
	for old, newID := range r.ids {
		for _, q := range []string{`UPDATE search_words SET item=? WHERE session_key=? AND item=?`, `UPDATE search_refs SET ref=? WHERE session_key=? AND ref=?`} {
			if _, err := tx.Exec(q, newID, key, old); err != nil {
				return err
			}
		}
	}
	return nil
}

// bodyEventRefs are the name ids a stored body event's detail uses.
func bodyEventRefs(detail string) []string {
	var e memory.BodyEvent
	json.Unmarshal([]byte(detail), &e)
	var refs []string
	memory.BodyReferenceSlots(&e, func(_ string, p *string) {
		if *p != "" {
			refs = append(refs, *p)
		}
	})
	return refs
}

// remapBodyEvent maps a copied body event's name ids to the copy's.
func remapBodyEvent(detail string, r *resolver) string {
	var e memory.BodyEvent
	if json.Unmarshal([]byte(detail), &e) != nil {
		return detail
	}
	memory.BodyReferenceSlots(&e, func(_ string, p *string) { *p = mapStoredReference(r, *p) })
	b, _ := json.Marshal(e)
	return string(b)
}

// copyBodyOwned copies what the user set on the body screen of chat from to
// chat to: the facts recorded there, the model seed (kept when to has one)
// and each person's settings (kept when to has them), with the copy's
// person ids. On a move a fact or setting of a person no copied turn names
// is left out: its person goes with the source.
func copyBodyOwned(tx *sql.Tx, from, to string, r *resolver, move bool) error {
	if r == nil {
		r = &resolver{ids: map[string]string{}}
	}
	// Previously copied names retain person_uid. Reuse their established
	// destination IDs on a repeat, including a copy with zero new turns.
	if err := eachOn(tx, `SELECT a.id,MIN(b.id) FROM names a JOIN names b ON b.person_uid=a.person_uid WHERE a.session_key=? AND b.session_key=? AND a.person_uid<>'' GROUP BY a.id`, []any{from, to}, func(rows *sql.Rows) error {
		var old, next int64
		if err := rows.Scan(&old, &next); err != nil {
			return err
		}
		key := fmt.Sprintf("N%d", old)
		if r.ids[key] == "" {
			r.ids[key] = fmt.Sprintf("N%d", next)
		}
		return nil
	}); err != nil {
		return err
	}
	mapped := func(who string) (string, bool) {
		if v, ok := r.ids[who]; ok && v != "" {
			return v, true
		}
		if _, persistent := detailID(who, 'N'); persistent {
			return who, false
		}
		return who, !move
	}
	facts, err := chatRows(tx, "body_events", `session_key=? AND job_id=0 ORDER BY id`, from)
	if err != nil {
		return err
	}
	for _, row := range facts {
		who, ok := mapped(rowString(row["who"]))
		if !ok {
			continue
		}
		unmapped := false
		for _, ref := range bodyEventRefs(rowString(row["detail"])) {
			if _, persistent := detailID(ref, 'N'); persistent && r.ids[ref] == "" {
				unmapped = true
				break
			}
		}
		if unmapped {
			continue
		}
		row["session_key"], row["who"] = to, who
		row["detail"] = remapBodyEvent(rowString(row["detail"]), r)
		// Repeating a partial copy must not create another copy of the same
		// user event when the destination already has it.
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM body_events WHERE session_key=? AND job_id=0 AND who=? AND kind=? AND detail=? AND day_text=?)`, to, who, row["kind"], row["detail"], row["day_text"]).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := insertChatRow(tx, "body_events", row, "id"); err != nil {
			return err
		}
	}
	settings, err := chatRows(tx, "body_settings", `session_key=?`, from)
	if err != nil {
		return err
	}
	for _, row := range settings {
		who := rowString(row["who"])
		if who != "" {
			var ok bool
			if who, ok = mapped(who); !ok {
				continue
			}
		}
		if _, err := tx.Exec(`INSERT IGNORE INTO body_settings (session_key, who, spec) VALUES (?,?,?)`, to, who, rowString(row["spec"])); err != nil {
			return err
		}
	}
	return nil
}
