package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// The chat list: every chat the backend has a record of, named as the host
// names it, most recent first.

var chatSchema = []string{
	// a chat's names in the host, sent by the plugin with its snapshots
	`CREATE TABLE IF NOT EXISTS chat_labels (
		session_key VARCHAR(191) NOT NULL PRIMARY KEY,
		char_name VARCHAR(500) NOT NULL DEFAULT '',
		chat_name VARCHAR(500) NOT NULL DEFAULT '',
		updated_at DATETIME(6) NOT NULL
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
}

const chatActivity = `SELECT chat_id AS chat, MAX(received_at) AS last_at FROM raw_observations WHERE chat_id IS NOT NULL GROUP BY chat_id
	UNION ALL SELECT chat_id2 AS chat, MAX(received_at) AS last_at FROM raw_observations WHERE chat_id2 IS NOT NULL GROUP BY chat_id2`

const branchPoint = `COALESCE((SELECT MIN(m.turn_id) FROM turn_members m WHERE m.session_key=b.parent_chat AND m.member_key=b.parent_message),
	(SELECT MIN(a.turn_id) FROM response_rows a WHERE a.session_key=b.parent_chat AND a.row_key=b.parent_message),0)`

func (d *DB) BranchPoint(parent, message string) (int, error) {
	var id int
	err := d.sql.QueryRow(`SELECT `+branchPoint+` FROM (SELECT ? AS parent_chat, ? AS parent_message) b`, parent, message).Scan(&id)
	return id, err
}

// ChatActivity is shared by the list, comparison and Worldline. A secondary
// observation is activity for the chat it observed too.
func (d *DB) ChatActivity(chat string) (*time.Time, error) {
	return chatActivityOn(d.sql, strings.TrimPrefix(chat, "chat:"))
}

func chatActivityOn(q interface {
	QueryRow(string, ...any) *sql.Row
}, chat string) (*time.Time, error) {
	var last sql.NullTime
	err := q.QueryRow(`SELECT MAX(last_at) FROM (SELECT MAX(received_at) AS last_at FROM raw_observations WHERE chat_id=? UNION ALL SELECT MAX(received_at) AS last_at FROM raw_observations WHERE chat_id2=?) activity`, chat, chat).Scan(&last)
	if err != nil || !last.Valid {
		return nil, err
	}
	return &last.Time, nil
}

func init() { schemaV20 = append(schemaV20, chatSchema...) }

// SetChatLabel keeps a chat's names; an empty one keeps the name known.
func (d *DB) SetChatLabel(session, charName, chatName string) error {
	_, err := d.sql.Exec(`INSERT INTO chat_labels (session_key, char_name, chat_name, updated_at) VALUES (?,?,?,?)
		ON DUPLICATE KEY UPDATE char_name=IF(VALUES(char_name)='', char_name, VALUES(char_name)),
		chat_name=IF(VALUES(chat_name)='', chat_name, VALUES(chat_name)), updated_at=VALUES(updated_at)`,
		session, charName, chatName, time.Now().UTC())
	return err
}

// ChatInfo is one chat of the list.
type ChatInfo struct {
	Key         string
	CharName    string
	ChatName    string
	Turns       int            // turns the host still has (not inactive)
	Memories    map[string]int // by kind (event, fact, view), as ChatMemories reads them
	Names       int
	SecretCount int
	Sparkline   []int
	LastAt      time.Time // the last observation of the chat
	// a branch: the chat it was made from and the parent turn it leaves at
	// (0 when that turn is not known)
	ParentKey  string
	ParentTurn int
}

// ChatList reads the chat list using a consistent snapshot.
func (d *DB) ChatList() ([]ChatInfo, error) {
	return d.ChatListContext(context.Background())
}

func (d *DB) ChatListContext(ctx context.Context) ([]ChatInfo, error) {
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Consume each result before issuing the next query, even on a one-connection pool.
	each := func(query string, args []any, scan func(*sql.Rows) error) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}

	out := []ChatInfo{}
	var sessions []lifecycle.Session
	chatIdxByKey := map[string]int{}
	err = each(`WITH chat_counts AS (
		SELECT session_key,SUM(inactive=0) AS turns FROM logical_turns GROUP BY session_key
	), name_counts AS (
		SELECT session_key,COUNT(*) AS names FROM names GROUP BY session_key
	), activity AS (
		SELECT chat,MAX(last_at) AS last_at FROM (`+chatActivity+`) observed GROUP BY chat
	)
	SELECT c.session_key,c.turns,COALESCE(l.char_name,''),COALESCE(l.chat_name,''),COALESCE(n.names,0),
		COALESCE(b.parent_chat,''),COALESCE(b.parent_message,''),COALESCE(b.copies_chat,''),COALESCE(b.copies_message,''),
		`+branchPoint+`,a.last_at
	FROM chat_counts c
	LEFT JOIN chat_labels l ON l.session_key=c.session_key
	LEFT JOIN name_counts n ON n.session_key=c.session_key
	LEFT JOIN session_branch b ON b.session_key=c.session_key
	LEFT JOIN activity a ON CONCAT('chat:',a.chat)=c.session_key
	ORDER BY c.session_key`, nil, func(rows *sql.Rows) error {
		c := ChatInfo{Memories: map[string]int{}, Sparkline: []int{}}
		var s lifecycle.Session
		var last sql.NullTime
		if err := rows.Scan(&c.Key, &c.Turns, &c.CharName, &c.ChatName, &c.Names,
			&s.BranchOf[0], &s.BranchOf[1], &s.CopiesOf[0], &s.CopiesOf[1], &c.ParentTurn, &last); err != nil {
			return err
		}
		s.Key = c.Key
		c.ParentKey = s.BranchOf[0]
		c.LastAt = last.Time
		chatIdxByKey[c.Key] = len(out)
		out = append(out, c)
		sessions = append(sessions, s)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	// Retain completed sources with zero memories: an inherited source with
	// an empty completed job still takes precedence over the child's own job.
	bySource := map[string]map[string]int{}
	sourceJobs := map[string][]int64{}
	hasLegacyEmptyKind := false
	err = each(`SELECT g.job_id,g.source_key,COALESCE(m.kind,''),COUNT(m.id)
		FROM gen_jobs g FORCE INDEX (gen_jobs_state_source)
		LEFT JOIN memories m FORCE INDEX (memories_job_kind) ON m.job_id=g.job_id
		WHERE g.state='done' GROUP BY g.job_id,g.source_key,m.kind
		ORDER BY g.job_id,m.kind`, nil, func(rows *sql.Rows) error {
		var job int64
		var key, kind string
		var count int
		if err := rows.Scan(&job, &key, &kind, &count); err != nil {
			return err
		}
		if bySource[key] == nil {
			bySource[key] = map[string]int{}
		}
		jobs := sourceJobs[key]
		if len(jobs) == 0 || jobs[len(jobs)-1] != job {
			sourceJobs[key] = append(jobs, job)
		}
		if count > 0 {
			if kind == "" {
				hasLegacyEmptyKind = true
			} else {
				bySource[key][kind] += count
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if hasLegacyEmptyKind {
		err = each(`SELECT g.source_key,m.detail FROM gen_jobs g JOIN memories m ON m.job_id=g.job_id
			WHERE g.state='done' AND m.kind=''`, nil, func(rows *sql.Rows) error {
			var key, detail string
			if err := rows.Scan(&key, &detail); err != nil {
				return err
			}
			var m memory.Memory
			if detail != "" {
				if err := json.Unmarshal([]byte(detail), &m); err != nil {
					return err
				}
				m.Mode = memory.NormalizeMemoryMode(m.Mode)
				m.Slot = memory.NormalizeMemorySlot(m.Slot)
				memory.InferMemoryKind(&m)
			}
			bySource[key][m.Kind]++
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	secretJobs := map[int64]bool{}
	err = each(`SELECT DISTINCT g.job_id FROM gen_jobs g JOIN awareness a ON a.job_id=g.job_id
		WHERE g.state='done' AND a.kind IN ('unaware','hide_from','retired_basis')`, nil, func(rows *sql.Rows) error {
		var job int64
		if err := rows.Scan(&job); err != nil {
			return err
		}
		secretJobs[job] = true
		return nil
	})
	if err != nil {
		return nil, err
	}

	type turnKey struct {
		chat string
		id   int
	}
	turns := map[turnKey]*lifecycle.Turn{}
	err = each(`SELECT session_key,turn_id FROM logical_turns
		WHERE inactive=0 AND greeting=0 AND off=0 ORDER BY session_key,turn_id`, nil, func(rows *sql.Rows) error {
		var key turnKey
		if err := rows.Scan(&key.chat, &key.id); err != nil {
			return err
		}
		t := &lifecycle.Turn{ID: key.id}
		turns[key] = t
		s := &sessions[chatIdxByKey[key.chat]]
		s.Turns = append(s.Turns, t)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Use a full range on the non-null session key to make MariaDB walk
	// the turn-order index instead of filesorting the transcript rows.
	err = each(`SELECT m.session_key,m.turn_id,m.member_key,m.data,m.state
		FROM turn_members m FORCE INDEX (by_turn)
		STRAIGHT_JOIN logical_turns t ON t.session_key=m.session_key AND t.turn_id=m.turn_id
		WHERE m.session_key>='' AND t.inactive=0 AND t.greeting=0 AND t.off=0 ORDER BY m.session_key,m.turn_id,m.ord`, nil, func(rows *sql.Rows) error {
		var key turnKey
		var state string
		m := &lifecycle.Member{}
		if err := rows.Scan(&key.chat, &key.id, &m.Key, &m.Data, &state); err != nil {
			return err
		}
		decodeMemberState(m, state)
		t := turns[key]
		t.Members = append(t.Members, m)
		return nil
	})
	if err != nil {
		return nil, err
	}
	type branchCopyKey struct {
		own, parent string
	}
	copyKeys := make([]map[int]branchCopyKey, len(sessions))
	err = each(`SELECT b.session_key,b.turn_id,b.own_key,b.source
		FROM branch_copies b FORCE INDEX (PRIMARY) STRAIGHT_JOIN logical_turns t ON t.session_key=b.session_key AND t.turn_id=b.turn_id
		WHERE b.session_key>='' AND t.inactive=0 AND t.greeting=0 AND t.off=0 ORDER BY b.session_key,b.turn_id`, nil, func(rows *sql.Rows) error {
		var key turnKey
		var ownKey string
		var rawSource sql.RawBytes
		if err := rows.Scan(&key.chat, &key.id, &ownKey, &rawSource); err != nil {
			return err
		}
		var src memory.Source
		if json.Unmarshal(rawSource, &src) == nil {
			i := chatIdxByKey[key.chat]
			if copyKeys[i] == nil {
				copyKeys[i] = map[int]branchCopyKey{}
			}
			copyKeys[i][key.id] = branchCopyKey{own: ownKey, parent: src.Key()}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	type turnJobs struct {
		turnID int
		jobIDs []int64
	}
	chatJobs := make([][]turnJobs, len(out))
	chatNeedsAudience := make([]bool, len(out))
	audienceIDs := map[int64]bool{}
	// The sessions and their turns are ordered by the same keys as the response
	// query. Hash and release each turn before retaining the next turn's revisions.
	chatIdx, turnIdx := 0, 0
	seen := map[string]bool{}
	flushTurn := func(i, j int) error {
		chat := &out[i]
		s := &sessions[i]
		turn := s.Turns[j]
		if err := ctx.Err(); err != nil {
			return err
		}
		// Match memory.Own's recorded-copy rule using only the stored hashes.
		ck, ok := copyKeys[i][turn.ID]
		recorded := s.CopiesOf[0] != "" && s.CopiesOf == s.BranchOf
		inherited := ok && recorded && ck.own == memory.WholeSourceOf(s.Key, turn).Key()
		if inherited {
			for _, r := range turn.Responses {
				if r.State == lifecycle.Active && r.Off {
					inherited = false
					break
				}
			}
			for _, m := range turn.Members {
				if m.State == lifecycle.Active && m.Off {
					inherited = false
					break
				}
			}
		}
		key := ck.parent
		if _, found := bySource[key]; !inherited || !found {
			key = memory.SourceOf(s.Key, turn).Key()
		}
		activity := 1
		if !seen[key] {
			seen[key] = true
			for kind, n := range bySource[key] {
				chat.Memories[kind] += n
				activity += n
			}
			if jobs := sourceJobs[key]; len(jobs) > 0 {
				chatJobs[i] = append(chatJobs[i], turnJobs{turn.ID, jobs})
				for _, job := range jobs {
					if secretJobs[job] {
						chatNeedsAudience[i] = true
					}
				}
			}
		}
		turn.Members, turn.Responses = nil, nil
		delete(copyKeys[i], turn.ID)
		chat.Sparkline = append(chat.Sparkline, activity)
		if len(chat.Sparkline) > 10 {
			chat.Sparkline = chat.Sparkline[1:]
		}
		return nil
	}
	// Finish chats (including ones with no eligible turns) and reset per-chat
	// source deduplication as the cursor crosses each session boundary.
	advanceChat := func() {
		for chatIdx < len(sessions) && turnIdx == len(sessions[chatIdx].Turns) {
			if chatNeedsAudience[chatIdx] {
				for _, scope := range chatJobs[chatIdx] {
					for _, job := range scope.jobIDs {
						audienceIDs[job] = true
					}
				}
			}
			chatIdx++
			turnIdx = 0
			clear(seen)
		}
	}
	advanceChat()
	advanceTurn := func() error {
		if err := flushTurn(chatIdx, turnIdx); err != nil {
			return err
		}
		turnIdx++
		advanceChat()
		return nil
	}
	err = each(`SELECT r.session_key,r.turn_id,r.row_key,r.state,r.generation_id,r.off,
		v.seq,COALESCE(v.data,''),COALESCE(v.generation_id,'')
		FROM response_rows r FORCE INDEX (by_turn)
		STRAIGHT_JOIN logical_turns t ON t.session_key=r.session_key AND t.turn_id=r.turn_id
		LEFT JOIN revisions v ON v.session_key=r.session_key AND v.row_key=r.row_key
			AND v.seq=(SELECT MAX(x.seq) FROM revisions x WHERE x.session_key=r.session_key AND x.row_key=r.row_key)
		WHERE r.session_key>='' AND t.inactive=0 AND t.greeting=0 AND t.off=0 ORDER BY r.session_key,r.turn_id,r.ord`, nil, func(rows *sql.Rows) error {
		var key turnKey
		var revision lifecycle.Revision
		var seq sql.NullInt64
		// Borrow the current row's data until the previous turn is released.
		var data sql.RawBytes
		var state string
		r := &lifecycle.ResponseRow{}
		if err := rows.Scan(&key.chat, &key.id, &r.Key, &state, &r.Gen, &r.Off,
			&seq, &data, &revision.GenerationID); err != nil {
			return err
		}
		targetChatIdx, ok := chatIdxByKey[key.chat]
		if !ok {
			return fmt.Errorf("response row outside ordered turn scope: %s/%d", key.chat, key.id)
		}
		for chatIdx < len(sessions) && (chatIdx < targetChatIdx ||
			(chatIdx == targetChatIdx && sessions[chatIdx].Turns[turnIdx].ID < key.id)) {
			if err := advanceTurn(); err != nil {
				return err
			}
		}
		if chatIdx == len(sessions) || chatIdx != targetChatIdx || sessions[chatIdx].Turns[turnIdx].ID != key.id {
			return fmt.Errorf("response row outside ordered turn scope: %s/%d", key.chat, key.id)
		}
		r.State = lifecycle.RowState(state)
		if seq.Valid {
			revision.Seq = int(seq.Int64)
			revision.Data = string(data)
			r.Revisions = []lifecycle.Revision{revision}
		}
		t := sessions[chatIdx].Turns[turnIdx]
		t.Responses = append(t.Responses, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Include trailing turns without responses, even when the query was empty.
	for chatIdx < len(sessions) {
		if err := advanceTurn(); err != nil {
			return nil, err
		}
	}

	audienceJobIDs := make([]int64, 0, len(audienceIDs))
	for id := range audienceIDs {
		audienceJobIDs = append(audienceJobIDs, id)
	}
	slices.Sort(audienceJobIDs)
	audienceByJob := map[int64]*memory.Known{}
	for _, id := range audienceJobIDs {
		audienceByJob[id] = &memory.Known{}
	}
	for start := 0; start < len(audienceJobIDs); start += 500 {
		in, args := inJobs(audienceJobIDs[start:min(start+500, len(audienceJobIDs))])
		err = each(`SELECT id,job_id,origin_job,detail FROM memories WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var id int64
			var detail string
			var m memory.KnownMemory
			if err := rows.Scan(&id, &m.Job, &m.OriginJob, &detail); err != nil {
				return err
			}
			m.ID = fmt.Sprintf("M%d", id)
			if err := json.Unmarshal([]byte(detail), &m.Memory); err != nil {
				return err
			}
			m.Mode = memory.NormalizeMemoryMode(m.Mode)
			m.Slot = memory.NormalizeMemorySlot(m.Slot)
			memory.InferMemoryKind(&m.Memory)
			k := audienceByJob[m.Job]
			k.Memories = append(k.Memories, m)
			return nil
		})
		if err != nil {
			return nil, err
		}
		err = each(`SELECT job_id,target,kind,who,via,from_who,extent,part,ref,q FROM awareness WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var job int64
			var a memory.KnownAwareness
			if err := rows.Scan(&job, &a.Target, &a.Kind, &a.Who, &a.Via, &a.From, &a.Extent, &a.Part, &a.Ref, &a.Q); err != nil {
				return err
			}
			k := audienceByJob[job]
			k.Awareness = append(k.Awareness, a)
			return nil
		})
		if err != nil {
			return nil, err
		}
		err = each(`SELECT id,job_id,name,type,person_uid FROM names WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var id, job int64
			var n memory.KnownName
			if err := rows.Scan(&id, &job, &n.Name, &n.Type, &n.PersonUID); err != nil {
				return err
			}
			n.ID = fmt.Sprintf("N%d", id)
			k := audienceByJob[job]
			k.Names = append(k.Names, n)
			return nil
		})
		if err != nil {
			return nil, err
		}
		err = each(`SELECT id,job_id,name_ref,same_as,how,q FROM name_relations WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var id, job int64
			var r memory.KnownRelation
			if err := rows.Scan(&id, &job, &r.Name, &r.SameAs, &r.How, &r.Q); err != nil {
				return err
			}
			r.ID = fmt.Sprintf("R%d", id)
			k := audienceByJob[job]
			k.Relations = append(k.Relations, r)
			return nil
		})
		if err != nil {
			return nil, err
		}
		err = each(`SELECT id,job_id,from_ref,rel,to_ref FROM links WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var id, job int64
			var l memory.KnownLink
			if err := rows.Scan(&id, &job, &l.From, &l.Rel, &l.To); err != nil {
				return err
			}
			l.ID = fmt.Sprintf("L%d", id)
			k := audienceByJob[job]
			k.Links = append(k.Links, l)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	for i := range out {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !chatNeedsAudience[i] {
			continue
		}
		var audience memory.Known
		for _, scope := range chatJobs[i] {
			for _, job := range scope.jobIDs {
				k := audienceByJob[job]
				for _, m := range k.Memories {
					m.Turn = scope.turnID
					audience.Memories = append(audience.Memories, m)
				}
				for _, a := range k.Awareness {
					a.Turn = scope.turnID
					audience.Awareness = append(audience.Awareness, a)
				}
				for _, n := range k.Names {
					n.Turn = scope.turnID
					audience.Names = append(audience.Names, n)
				}
				for _, r := range k.Relations {
					r.Turn = scope.turnID
					audience.Relations = append(audience.Relations, r)
				}
				for _, l := range k.Links {
					l.Turn = scope.turnID
					audience.Links = append(audience.Links, l)
				}
			}
		}
		book := NewAwarenessBook(audience)
		for _, m := range audience.Memories {
			if book.RecordProtection(m.ID, AwarenessPlacement{}).Protected() {
				out[i].SecretCount++
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return newer(out[i], out[j]) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func newer(a, b ChatInfo) bool {
	if !a.LastAt.Equal(b.LastAt) {
		return a.LastAt.After(b.LastAt)
	}
	return a.Key < b.Key
}

// ComparePage controls only preview transport, never the read/selection scope.
type ComparePage struct {
	TurnAfter   int
	MemoryAfter int64
	Limit       int
}

type ChatComparison struct {
	SessionKey    string           `json:"session_key"`
	ChatID        string           `json:"chat_id"`
	CharName      string           `json:"char_name"`
	ChatName      string           `json:"chat_name"`
	Turns         int              `json:"turns"`
	Memories      map[string]int   `json:"memories"`
	Names         int              `json:"names"`
	LastAt        *time.Time       `json:"last_at"`
	BranchOf      map[string]any   `json:"branch_of"`
	Originals     []map[string]any `json:"originals"`
	MemoryPreview []map[string]any `json:"memory_preview"`
	NextTurn      *int             `json:"next_turn_after"`
	NextMemory    *int64           `json:"next_memory_after"`
}

// CompareChats reads exactly the two requested chats at one committed state.
// No pipeline/worker is involved. Snippets are limited separately by PK pages
// and 500 Unicode characters per body. A role filters rows before counting.
func (d *DB) CompareChats(ctx context.Context, left, right string, pages [2]ComparePage, roles ...[2]*SpoilerRole) ([2]ChatComparison, error) {
	var selected [2]*SpoilerRole
	if len(roles) > 0 {
		selected = roles[0]
	}
	return d.compareChats(ctx, left, right, pages, selected, false)
}

// CompareChatsForSavedRoles reads the saved roles and both chats in one snapshot.
func (d *DB) CompareChatsForSavedRoles(ctx context.Context, left, right string, pages [2]ComparePage) ([2]ChatComparison, error) {
	return d.compareChats(ctx, left, right, pages, [2]*SpoilerRole{}, true)
}

func (d *DB) compareChats(ctx context.Context, left, right string, pages [2]ComparePage, selected [2]*SpoilerRole, savedRoles bool) ([2]ChatComparison, error) {
	var out [2]ChatComparison
	r, err := d.beginChatRead(ctx, left)
	if err != nil {
		return out, err
	}
	defer r.tx.Rollback()
	reader := &DB{sql: snapshotSQL{r.tx}}
	if savedRoles {
		savedRoles, err = reader.AwarenessViewsEnabled(ctx)
		if err != nil {
			return out, err
		}
	}
	for i, chat := range []string{left, right} {
		r.chat = chat
		if savedRoles {
			selected[i], err = r.compareSavedRole(ctx, reader)
			if err != nil {
				return out, err
			}
		}
		out[i], err = r.compare(ctx, pages[i], selected[i])
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (r *chatRead) compareSavedRole(ctx context.Context, reader *DB) (*SpoilerRole, error) {
	refs, err := reader.SpoilerPlayerRefs(ctx, r.chat)
	if err != nil || len(refs) == 0 {
		return nil, err
	}
	snapshot, err := awarenessSnapshotOn(r.tx, r.chat)
	if err != nil {
		return nil, err
	}
	return NewSpoilerRole(snapshot.Evaluator, refs), nil
}

func (r *chatRead) compare(ctx context.Context, p ComparePage, role *SpoilerRole) (ChatComparison, error) {
	v := ChatComparison{SessionKey: r.chat, ChatID: strings.TrimPrefix(r.chat, "chat:"), Memories: map[string]int{"event": 0, "fact": 0, "view": 0, "total": 0}, Originals: []map[string]any{}, MemoryPreview: []map[string]any{}}
	var exists int
	err := r.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM logical_turns WHERE session_key=?) OR EXISTS(SELECT 1 FROM chat_labels WHERE session_key=?)`, r.chat, r.chat).Scan(&exists)
	if err != nil {
		return v, err
	}
	if exists == 0 {
		return v, ErrChatNotFound
	}
	err = r.tx.QueryRow(`SELECT COUNT(*) FROM logical_turns WHERE session_key=? AND NOT inactive`, r.chat).Scan(&v.Turns)
	if err != nil {
		return v, err
	}
	err = r.tx.QueryRow(`SELECT char_name,chat_name FROM chat_labels WHERE session_key=?`, r.chat).Scan(&v.CharName, &v.ChatName)
	if err != nil && err != sql.ErrNoRows {
		return v, err
	}
	v.LastAt, err = chatActivityOn(r.tx, v.ChatID)
	if err != nil {
		return v, err
	}
	var parent, message string
	var turn int
	err = r.tx.QueryRow(`SELECT b.parent_chat,b.parent_message,`+branchPoint+` FROM session_branch b WHERE b.session_key=?`, r.chat).Scan(&parent, &message, &turn)
	if err != nil && err != sql.ErrNoRows {
		return v, err
	}
	if err == nil {
		v.BranchOf = map[string]any{"session_key": parent, "chat_id": strings.TrimPrefix(parent, "chat:"), "message_key": message, "turn_id": turn}
	}
	jobs, local, err := r.jobs()
	if err != nil {
		return v, err
	}
	if p.Limit <= 0 || p.Limit > 100 {
		p.Limit = 10
	}
	var page []previewMemory
	if role != nil {
		err = r.compareRoleNames(ctx, jobs, &v, role)
		if err == nil {
			page, err = r.compareRoleMemories(ctx, p, &v, role)
		}
	} else {
		err = r.compareCounts(jobs, &v)
		if err == nil {
			page, err = r.previewMemories(jobs, p.MemoryAfter, p.Limit+1)
		}
	}
	if err != nil {
		return v, err
	}
	if err := r.compareOriginals(ctx, p, &v, role); err != nil {
		return v, err
	}
	for _, m := range page {
		if len(v.MemoryPreview) == p.Limit {
			last := v.MemoryPreview[len(v.MemoryPreview)-1]["pk"].(int64)
			v.NextMemory = &last
			break
		}
		v.MemoryPreview = append(v.MemoryPreview, map[string]any{"pk": m.id, "id": fmt.Sprintf("M%d", m.id), "job_id": m.job, "source_session": m.session, "turn_id": local[m.job], "kind": m.kind, "body": m.body, "secret": m.secret, "inherited": m.session != r.chat})
	}
	return v, nil
}

func (r *chatRead) compareCounts(jobs []int64, v *ChatComparison) error {
	return inJobChunks(jobs, func(in string, args []any) error {
		if e := eachOn(r.tx, `SELECT kind,COUNT(*) FROM memories WHERE job_id IN `+in+` GROUP BY kind`, args, func(rows *sql.Rows) error {
			var k string
			var n int
			if e := rows.Scan(&k, &n); e != nil {
				return e
			}
			v.Memories[k] += n
			v.Memories["total"] += n
			return nil
		}); e != nil {
			return e
		}
		var names int
		if e := r.tx.QueryRow(`SELECT COUNT(*) FROM names WHERE job_id IN `+in, args...).Scan(&names); e != nil {
			return e
		}
		v.Names += names
		return nil
	})
}

func (r *chatRead) compareRoleNames(ctx context.Context, jobs []int64, v *ChatComparison, role *SpoilerRole) error {
	return inJobChunks(jobs, func(in string, args []any) error {
		return eachOnContext(ctx, r.tx, `SELECT id,name FROM names WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
			var id int64
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				return err
			}
			if role.Allows(fmt.Sprintf("N%d", id)) && role.AllowsText(name) {
				v.Names++
			}
			return nil
		})
	})
}

func (r *chatRead) compareRoleMemories(ctx context.Context, p ComparePage, v *ChatComparison, role *SpoilerRole) ([]previewMemory, error) {
	var page []previewMemory
	// Totals and the next cursor use the same visibility check on full records.
	err := eachOnContext(ctx, r.tx, chatReadCTE()+`SELECT m.id,m.job_id,m.session_key,m.kind,m.detail,
	 EXISTS(SELECT 1 FROM awareness a WHERE a.job_id IN (SELECT job_id FROM scope)
	 AND a.kind IN ('unaware','hide_from') AND (a.target=CONCAT('M',m.id) OR a.target LIKE CONCAT('M',m.id,'.%')))
	 FROM memories m WHERE m.job_id IN (SELECT job_id FROM scope) ORDER BY m.id`, []any{r.chat, r.chat}, func(rows *sql.Rows) error {
		var m previewMemory
		var raw []byte
		if err := rows.Scan(&m.id, &m.job, &m.session, &m.kind, &raw, &m.secret); err != nil {
			return err
		}
		id := fmt.Sprintf("M%d", m.id)
		var stored memory.Memory
		if json.Unmarshal(raw, &stored) != nil || !role.AllowsMemoryDetail(MemoryDetail{ID: id, Memory: stored, Secret: m.secret}) {
			return nil
		}
		v.Memories[m.kind]++
		v.Memories["total"]++
		if m.id > p.MemoryAfter && len(page) <= p.Limit {
			m.body, m.secret = compareSnippet(stored.Body), role.ProjectedMemorySecret(id)
			page = append(page, m)
		}
		return nil
	})
	return page, err
}

func compareSnippet(text string) string {
	runes := []rune(text)
	return string(runes[:min(500, len(runes))])
}

func (r *chatRead) compareOriginals(ctx context.Context, p ComparePage, v *ChatComparison, role *SpoilerRole) error {
	type original struct {
		id              int
		job             int64
		confirmed, off  bool
		input, response string
	}
	input, response := "LEFT(m.data,500)", "LEFT(v.data,500)"
	prefix, job, join, scoped := "", "0", "", ""
	var scopeArgs []any
	batch := p.Limit + 1
	if role != nil {
		input, response = "m.data", "v.data"
		prefix, job, join = chatReadCTE(), "s.job_id", " JOIN scope s ON s.turn_id=t.turn_id"
		scoped = " AND NOT t.greeting AND NOT t.off AND s.job_id IS NOT NULL"
		scopeArgs = []any{r.chat, r.chat}
		batch = max(batch, sourceReadBatch)
	}
	query := prefix + `SELECT t.turn_id,t.confirmed,t.off,` + job + `,
	 COALESCE((SELECT ` + input + ` FROM turn_members m WHERE m.session_key=t.session_key AND m.turn_id=t.turn_id AND m.state='active' ORDER BY m.ord LIMIT 1),''),
	 COALESCE((SELECT ` + response + ` FROM response_rows a JOIN revisions v ON v.session_key=a.session_key AND v.row_key=a.row_key AND v.seq=(SELECT MAX(x.seq) FROM revisions x WHERE x.session_key=a.session_key AND x.row_key=a.row_key) WHERE a.session_key=t.session_key AND a.turn_id=t.turn_id AND a.state='active' AND NOT a.off AND v.data<>'' AND (a.generation_id='' OR v.generation_id='' OR a.generation_id=v.generation_id) ORDER BY a.ord LIMIT 1),'')
	 FROM logical_turns t` + join + ` WHERE t.session_key=? AND t.turn_id>? AND NOT t.inactive` + scoped + ` ORDER BY t.turn_id LIMIT ?`
	for after := p.TurnAfter; ; {
		var page []original
		err := eachOnContext(ctx, r.tx, query, append(scopeArgs, r.chat, after, batch), func(rows *sql.Rows) error {
			var o original
			if err := rows.Scan(&o.id, &o.confirmed, &o.off, &o.job, &o.input, &o.response); err != nil {
				return err
			}
			page = append(page, o)
			return nil
		})
		if err != nil {
			return err
		}
		for _, o := range page {
			after = o.id
			if role != nil {
				if !role.AllowsText(o.input) || !role.AllowsText(o.response) {
					continue
				}
				hidden, err := propJobProtected(ctx, r.tx, o.job, false, role, role.evaluator)
				if err != nil {
					return err
				}
				if hidden {
					continue
				}
				props, err := readProps(ctx, r.tx, r.chat, o.id)
				if err != nil {
					return err
				}
				if slices.ContainsFunc(props, func(p Prop) bool { return !role.allowsProp(p) }) {
					continue
				}
				o.input, o.response = compareSnippet(o.input), compareSnippet(o.response)
			}
			if len(v.Originals) == p.Limit {
				last := v.Originals[len(v.Originals)-1]["turn_id"].(int)
				v.NextTurn = &last
				return nil
			}
			v.Originals = append(v.Originals, map[string]any{"turn_id": o.id, "confirmed": o.confirmed, "off": o.off, "input": o.input, "response": o.response})
		}
		if len(page) < batch {
			return nil
		}
	}
}

type previewMemory struct {
	id, job             int64
	session, kind, body string
	secret              bool
}

// previewMemories reads the first limit memories of the jobs after a row id,
// in row order. A memory is secret when any of the jobs keeps someone unaware
// of it, whichever statement read the memory itself.
func (r *chatRead) previewMemories(jobs []int64, after int64, limit int) ([]previewMemory, error) {
	var page []previewMemory
	if len(jobs) <= inBatch {
		in, args := inJobs(jobs)
		err := eachOn(r.tx, `SELECT m.id,m.job_id,m.session_key,m.kind,LEFT(m.body,500),
	 EXISTS(SELECT 1 FROM awareness a WHERE a.job_id IN `+in+` AND a.kind IN ('unaware','hide_from') AND (a.target=CONCAT('M',m.id) OR a.target LIKE CONCAT('M',m.id,'.%')))
	 FROM memories m WHERE m.job_id IN `+in+` AND m.id>? ORDER BY m.id LIMIT ?`, append(append(append([]any{}, args...), args...), after, limit), func(rows *sql.Rows) error {
			var m previewMemory
			if e := rows.Scan(&m.id, &m.job, &m.session, &m.kind, &m.body, &m.secret); e != nil {
				return e
			}
			page = append(page, m)
			return nil
		})
		return page, err
	}
	var ids []int64
	err := inJobChunks(jobs, func(in string, args []any) error {
		return eachOn(r.tx, `SELECT m.id,m.job_id,m.session_key,m.kind,LEFT(m.body,500)
	 FROM memories m WHERE m.job_id IN `+in+` AND m.id>? ORDER BY m.id LIMIT ?`, append(args, after, limit), func(rows *sql.Rows) error {
			var m previewMemory
			if e := rows.Scan(&m.id, &m.job, &m.session, &m.kind, &m.body); e != nil {
				return e
			}
			page = append(page, m)
			ids = append(ids, m.id)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sortByID(ids, page)
	page = page[:min(limit, len(page))]
	if len(page) == 0 {
		return page, nil
	}
	at := make(map[string]int, len(page))
	var targets []any
	for i, m := range page {
		id := fmt.Sprintf("M%d", m.id)
		at[id] = i
		targets = append(targets, id, id+".%")
	}
	err = inJobChunks(jobs, func(in string, args []any) error {
		return eachOn(r.tx, `SELECT DISTINCT target FROM awareness WHERE job_id IN `+in+` AND kind IN ('unaware','hide_from') AND (`+strings.TrimSuffix(strings.Repeat("target=? OR target LIKE ? OR ", len(page)), " OR ")+`)`, append(args, targets...), func(rows *sql.Rows) error {
			var target string
			if e := rows.Scan(&target); e != nil {
				return e
			}
			id, _, _ := strings.Cut(strings.TrimRight(target, " "), ".")
			if i, ok := at[id]; ok {
				page[i].secret = true
			}
			return nil
		})
	})
	return page, err
}
