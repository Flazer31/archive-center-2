package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

var (
	ErrDedupPlanChanged = errors.New("dedup_plan_changed")
	ErrNothingToMerge   = errors.New("nothing_to_merge")
)

// composeHangul composes conjoining Hangul jamo (NFD) into precomposed
// syllables (NFC), algorithmically (Unicode Standard §3.12). Other text is
// returned unchanged; no external normalization tables are needed.
func composeHangul(s string) string {
	jamo := false
	for _, r := range s {
		if r >= 0x1100 && r <= 0x11FF {
			jamo = true
			break
		}
	}
	if !jamo {
		return s
	}
	isT := func(r rune) bool { return r >= 0x11A8 && r <= 0x11C2 }
	rs := []rune(s)
	out := make([]rune, 0, len(rs))
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r >= 0x1100 && r <= 0x1112 && i+1 < len(rs) && rs[i+1] >= 0x1161 && rs[i+1] <= 0x1175 {
			syl := 0xAC00 + ((r-0x1100)*21+(rs[i+1]-0x1161))*28
			i++
			if i+1 < len(rs) && isT(rs[i+1]) {
				syl += rs[i+1] - 0x11A7
				i++
			}
			out = append(out, syl)
			continue
		}
		// a precomposed LV syllable followed by a trailing consonant
		if r >= 0xAC00 && r <= 0xD7A3 && (r-0xAC00)%28 == 0 && i+1 < len(rs) && isT(rs[i+1]) {
			out = append(out, r+rs[i+1]-0x11A7)
			i++
			continue
		}
		out = append(out, r)
	}
	return string(out)
}

// normalizeNameKey is the one case-sensitive comparison key for a name, shared
// by generation reuse, remake matching and bulk dedup: Hangul NFC and collapsed
// whitespace. Stored spelling is never rewritten with it.
func normalizeNameKey(s string) string {
	return strings.Join(strings.Fields(composeHangul(s)), " ")
}

// normalizeTypeKey compares kinds without case or surrounding space.
func normalizeTypeKey(t string) string {
	return strings.ToLower(strings.TrimSpace(composeHangul(t)))
}

type DedupItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Memories int    `json:"memories"`
}

type DedupCaseItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Memories  int    `json:"memories"`
	Inherited bool   `json:"inherited"`
}

type DedupGroup struct {
	Keep       DedupItem   `json:"keep"`
	Merges     []DedupItem `json:"merges"`
	Warnings   []string    `json:"warnings"`
	SkipReason string      `json:"skip_reason"`
}

type DedupCaseGroup struct {
	Type  string          `json:"type"`
	Items []DedupCaseItem `json:"items"`
}

type DedupSummary struct {
	GroupCount          int          `json:"group_count"`
	MergeCount          int          `json:"merge_count"`
	SkippedGroupCount   int          `json:"skipped_group_count"`
	CaseCandidateCount  int          `json:"case_candidate_count"`
	Memories            PreviewCount `json:"memories"`
	OtherSessions       PreviewCount `json:"other_sessions"`
	FlatDocuments       PreviewCount `json:"flat_documents"`
	ContextualDocuments PreviewCount `json:"contextual_documents"`
}

type DedupPreview struct {
	ExactGroups    []DedupGroup     `json:"exact_groups"`
	SkippedGroups  []DedupGroup     `json:"skipped_groups"`
	CaseCandidates []DedupCaseGroup `json:"case_candidates"`
	Summary        DedupSummary     `json:"summary"`
	PlanToken      string           `json:"plan_token"`
}

type DedupResult struct {
	OK                bool     `json:"ok"`
	MergedGroups      int      `json:"merged_groups"`
	MergedCount       int      `json:"merged_count"`
	MergeIDs          []int64  `json:"merge_ids"`
	ReindexedSessions int      `json:"reindexed_sessions"`
	Sessions          []string `json:"-"`
}

type dedupPlan struct {
	eligible, skipped []DedupGroup
	cases             []DedupCaseGroup
	token             string
	err               error // protection/conflict read failure, if any
}

// dedupMemberIDs is a canonical name with the aliases already merged into it:
// a boundary on any of them belongs to the name.
func dedupMemberIDs(n ListedName) []string { return append([]string{n.ID}, n.AliasIDs...) }

// protectedDedupWarning reports whether a group's name surfaces must not be
// shown (a protected name, or protection could not be read).
func protectedDedupWarning(warnings []string) bool {
	for _, w := range warnings {
		if w == "protected_name_change" || w == "protection_check_unavailable" {
			return true
		}
	}
	return false
}

func nameNumber(id string) int64 {
	n, _ := detailID(id, 'N')
	return n
}

func rankDedup(items []ListedName) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Memories != items[j].Memories {
			return items[i].Memories > items[j].Memories
		}
		return nameNumber(items[i].ID) < nameNumber(items[j].ID)
	})
}

func dedupItem(n ListedName) DedupItem {
	return DedupItem{ID: n.ID, Name: n.Name, Type: n.Type, Memories: n.Memories}
}

// exactDedupGroups groups owned, canonical, typed names by the shared key.
func exactDedupGroups(names []ListedName) [][]ListedName {
	byKey := map[string][]ListedName{}
	var keys []string
	for _, n := range names {
		key, kind := normalizeNameKey(n.Name), normalizeTypeKey(n.Type)
		if n.Inherited || key == "" || kind == "" || nameNumber(n.ID) == 0 {
			continue
		}
		k := key + "\x00" + kind
		if byKey[k] == nil {
			keys = append(keys, k)
		}
		byKey[k] = append(byKey[k], n)
	}
	var out [][]ListedName
	for _, k := range keys {
		if g := byKey[k]; len(g) >= 2 {
			rankDedup(g)
			out = append(out, g)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return nameNumber(out[i][0].ID) < nameNumber(out[j][0].ID) })
	return out
}

// caseDedupCandidates are names differing only in letter case: a manual
// suggestion, never merged automatically.
func caseDedupCandidates(names []ListedName) []DedupCaseGroup {
	byKey := map[string][]ListedName{}
	var keys []string
	for _, n := range names {
		key, kind := normalizeNameKey(n.Name), normalizeTypeKey(n.Type)
		if n.Inherited || key == "" || kind == "" || nameNumber(n.ID) == 0 {
			continue
		}
		k := strings.ToLower(key) + "\x00" + kind
		if byKey[k] == nil {
			keys = append(keys, k)
		}
		byKey[k] = append(byKey[k], n)
	}
	out := []DedupCaseGroup{}
	for _, k := range keys {
		g := byKey[k]
		spellings := map[string]bool{}
		for _, n := range g {
			spellings[normalizeNameKey(n.Name)] = true
		}
		if len(spellings) < 2 {
			continue
		}
		rankDedup(g)
		c := DedupCaseGroup{Type: normalizeTypeKey(g[0].Type), Items: []DedupCaseItem{}}
		for _, n := range g {
			c.Items = append(c.Items, DedupCaseItem{ID: n.ID, Name: n.Name, Type: n.Type, Memories: n.Memories, Inherited: n.Inherited})
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return nameNumber(out[i].Items[0].ID) < nameNumber(out[j].Items[0].ID) })
	return out
}

// dedupProtection reads the same protection predicate as PreviewMergeNames and
// the explicit (non user_alias) relation endpoints among the candidates.
func dedupProtection(q querier, ids []int64) (protected map[string]bool, edges [][2]string, err error) {
	protected = map[string]bool{}
	for start := 0; start < len(ids); start += 250 {
		in, args := inJobs(ids[start:min(start+250, len(ids))])
		err = eachOn(q, `SELECT n.id FROM names n WHERE n.id IN `+in+` AND EXISTS (SELECT 1 FROM awareness a WHERE a.kind IN ('unaware','hide_from') AND (a.target=CONCAT('N',n.id) OR a.target IN (SELECT CONCAT('R',r.id) FROM name_relations r WHERE r.name_ref=CONCAT('N',n.id) OR r.same_as=CONCAT('N',n.id))))`, args, func(rows *sql.Rows) error {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			protected[fmt.Sprintf("N%d", id)] = true
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		refs := []any{}
		for _, id := range ids[start:min(start+250, len(ids))] {
			refs = append(refs, fmt.Sprintf("N%d", id))
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(refs)), ",")
		err = eachOn(q, `SELECT name_ref,same_as FROM name_relations WHERE COALESCE(how,'')<>'user_alias' AND (name_ref IN (`+marks+`) OR same_as IN (`+marks+`))`, append(append([]any{}, refs...), refs...), func(rows *sql.Rows) error {
			var a, b string
			if err := rows.Scan(&a, &b); err != nil {
				return err
			}
			edges = append(edges, [2]string{a, b})
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return protected, edges, nil
}

func dedupCandidates(groups [][]ListedName) []int64 {
	var ids []int64
	for _, g := range groups {
		for _, n := range g {
			ids = append(ids, nameNumber(n.ID))
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func buildDedupPlan(q querier, names []ListedName) dedupPlan {
	p := dedupPlan{eligible: []DedupGroup{}, skipped: []DedupGroup{}, cases: []DedupCaseGroup{}}
	groups := exactDedupGroups(names)
	cases := caseDedupCandidates(names)
	byID := map[string]ListedName{}
	for _, n := range names {
		byID[n.ID] = n
	}
	// protection covers every member, every alias merged into it, and every
	// case suggestion (which must not surface a protected name either)
	check := map[int64]bool{}
	add := func(n ListedName) {
		for _, id := range dedupMemberIDs(n) {
			if k, ok := detailID(id, 'N'); ok {
				check[k] = true
			}
		}
	}
	for _, g := range groups {
		for _, n := range g {
			add(n)
		}
	}
	for _, c := range cases {
		for _, it := range c.Items {
			add(byID[it.ID])
		}
	}
	ids := make([]int64, 0, len(check))
	for id := range check {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	protected, edges, err := dedupProtection(q, ids)
	p.err = err
	isProtected := func(n ListedName) bool {
		for _, id := range dedupMemberIDs(n) {
			if protected[id] {
				return true
			}
		}
		return false
	}
	hidden := map[string]bool{} // members of a group whose surfaces stay hidden
	type tokenItem struct {
		ID       string `json:"i"`
		Name     string `json:"n"`
		Type     string `json:"t"`
		Memories int    `json:"m"`
	}
	tokenOf := func(d DedupItem) tokenItem { return tokenItem{d.ID, d.Name, d.Type, d.Memories} }
	parts := []string{}
	for _, g := range groups {
		out := DedupGroup{Keep: dedupItem(g[0]), Merges: []DedupItem{}, Warnings: []string{}}
		owner := map[string]string{} // member or merged alias ID -> member ID
		for i, n := range g {
			for _, id := range dedupMemberIDs(n) {
				owner[id] = n.ID
			}
			if i > 0 {
				out.Merges = append(out.Merges, dedupItem(n))
			}
		}
		warn := func(code string) {
			for _, w := range out.Warnings {
				if w == code {
					return
				}
			}
			out.Warnings = append(out.Warnings, code)
			if out.SkipReason == "" {
				out.SkipReason = code
			}
		}
		if err != nil {
			warn("protection_check_unavailable")
		} else {
			for _, n := range g {
				if isProtected(n) {
					warn("protected_name_change")
				}
			}
			// an explicit relation between two different members (or their
			// merged aliases); one inside a single member is not a conflict
			for _, e := range edges {
				a, b := owner[e[0]], owner[e[1]]
				if a != "" && b != "" && a != b {
					warn("explicit_relation_conflict")
				}
			}
		}
		if out.SkipReason != "" {
			if protectedDedupWarning(out.Warnings) {
				out.Keep.Name = ""
				for i := range out.Merges {
					out.Merges[i].Name = ""
				}
				for _, n := range g {
					hidden[n.ID] = true
				}
			}
			p.skipped = append(p.skipped, out)
			continue
		}
		p.eligible = append(p.eligible, out)
		items := []tokenItem{tokenOf(out.Keep)}
		for _, m := range out.Merges {
			items = append(items, tokenOf(m))
		}
		b, _ := json.Marshal(items)
		parts = append(parts, string(b))
	}
	if err == nil {
		for _, c := range cases {
			keep := true
			for _, it := range c.Items {
				if hidden[it.ID] || isProtected(byID[it.ID]) {
					keep = false
					break
				}
			}
			if keep {
				p.cases = append(p.cases, c)
			}
		}
	}
	// The affected references are part of the plan. Re-read them through
	// the same transaction that will execute the merges; stale ListedName
	// usage counts from the caller cannot hide a changed memory.
	if len(p.eligible) > 0 && p.err == nil {
		refs := map[string]bool{}
		referenceDigest := sha256.New()
		for _, g := range p.eligible {
			for _, n := range append([]DedupItem{g.Keep}, g.Merges...) {
				for _, id := range dedupMemberIDs(byID[n.ID]) {
					refs[id] = true
				}
			}
		}
		var after int64
		for {
			count := 0
			e := eachOn(q, `SELECT id,detail FROM memories WHERE id>? ORDER BY id LIMIT 100`, []any{after}, func(rows *sql.Rows) error {
				var raw string
				if err := rows.Scan(&after, &raw); err != nil {
					return err
				}
				count++
				var m memory.Memory
				if err := json.Unmarshal([]byte(raw), &m); err != nil {
					return err
				}
				memoryReferenceSlots(&m, func(path string, ref *string) {
					if refs[*ref] {
						fmt.Fprintf(referenceDigest, "%d/%s/%s\n", after, path, *ref)
					}
				})
				return nil
			})
			if e != nil {
				p.err = e
				break
			}
			if count < 100 {
				break
			}
		}
		parts = append(parts, hex.EncodeToString(referenceDigest.Sum(nil)))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	p.token = hex.EncodeToString(sum[:])
	return p
}

// PreviewDedupNames lists exact duplicate names of a chat (as ChatNames lists
// them: canonical, in its current scope) and what merging them all changes.
// It runs outside the pipeline session. Without includeCounts only the plan
// (groups, case candidates, token) is read; the affected-row counts are
// "deferred".
func (d *DB) PreviewDedupNames(chat string, scope []memory.ScopedTurn, includeCounts bool, roles ...*SpoilerRole) (DedupPreview, error) {
	role := firstSpoilerRole(roles)
	names, err := d.ChatNames(chat, scope, role)
	if err != nil {
		return DedupPreview{}, err
	}
	if role != nil {
		names = slices.DeleteFunc(names, func(n ListedName) bool { return !role.Allows(n.ID) || !role.AllowsText(n.Name) })
	}
	return d.previewDedupNames(chat, names, includeCounts, role)
}

func (d *DB) previewDedupNames(chat string, names []ListedName, includeCounts bool, roles ...*SpoilerRole) (DedupPreview, error) {
	p := buildDedupPlan(d.sql, names)
	out := DedupPreview{ExactGroups: p.eligible, SkippedGroups: p.skipped, CaseCandidates: p.cases, PlanToken: p.token}
	out.Summary.GroupCount = len(p.eligible)
	out.Summary.SkippedGroupCount = len(p.skipped)
	out.Summary.CaseCandidateCount = len(p.cases)
	pairs := map[string]string{}
	var froms []string
	for _, g := range p.eligible {
		out.Summary.MergeCount += len(g.Merges)
		for _, m := range g.Merges {
			pairs[m.ID] = g.Keep.ID
			froms = append(froms, m.ID)
		}
	}
	if !includeCounts {
		deferred := PreviewCount{Status: "deferred"}
		out.Summary.Memories, out.Summary.OtherSessions, out.Summary.FlatDocuments, out.Summary.ContextualDocuments = deferred, deferred, deferred, deferred
		return out, nil
	}
	unavailable := PreviewCount{Status: "unavailable"}
	out.Summary.Memories, out.Summary.OtherSessions, out.Summary.FlatDocuments, out.Summary.ContextualDocuments = unavailable, unavailable, unavailable, unavailable
	if len(froms) == 0 {
		out.Summary.Memories, out.Summary.OtherSessions, out.Summary.FlatDocuments, out.Summary.ContextualDocuments = previewValue(0), previewValue(0), previewValue(0), previewValue(0)
		return out, nil
	}
	role := firstSpoilerRole(roles)
	refs, refErr := d.previewReferenceMemories(pairs, role)
	if refErr == nil {
		out.Summary.Memories = previewValue(refs.matched)
	}
	if refErr == nil && refs.docsErr == nil {
		out.Summary.FlatDocuments = previewValue(refs.docs)
	}
	if role != nil {
		return out, nil // Global contextual and cross-session effects have no role projection.
	}
	if refErr == nil && refs.docsErr == nil {
		jobs := refs.jobs
		var total int64
		ok := true
		for start := 0; start < len(jobs); start += 250 {
			in, params := inJobs(jobs[start:min(start+250, len(jobs))])
			var n int64
			if err := d.sql.QueryRow(`SELECT COUNT(*) FROM memories WHERE job_id IN `+in, params...).Scan(&n); err != nil {
				ok = false
				break
			}
			total += n
		}
		if ok {
			out.Summary.ContextualDocuments = previewValue(total)
		}
	}
	if refErr == nil {
		for _, ref := range froms {
			if err := d.previewOtherReferenceJobs(ref, refs.scope); err != nil {
				refErr = err
				break
			}
		}
	}
	if refErr == nil {
		others := map[string]bool{}
		for item := range refs.scope {
			if item.session != chat {
				others[item.session] = true
			}
		}
		out.Summary.OtherSessions = previewValue(int64(len(others)))
	}
	return out, nil
}

// ApplyDedupNames merges every eligible exact group in one transaction. The
// plan is recomputed from the locked rows; a token that no longer matches is
// rejected. Each merge keeps its own name_merges row, so any single one can
// be undone with UnmergeNames. names is ChatNames read under the same chat
// operation and session.
func (d *DB) ApplyDedupNames(chat string, names []ListedName, token string) (DedupResult, error) {
	return againOnConflict(func() (DedupResult, error) { return d.applyDedupNames(chat, names, token) })
}

func (d *DB) applyDedupNames(chat string, names []ListedName, token string) (DedupResult, error) {
	defer d.beginVectorWrite()()
	defer d.invalidateKnown() // after the commit
	res := DedupResult{MergeIDs: []int64{}, Sessions: []string{}}
	tx, err := d.sql.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	ids := dedupCandidates(exactDedupGroups(names))
	candidate := map[int64]bool{}
	for _, id := range ids {
		candidate[id] = true
	}
	// lock every candidate in ascending id order, then re-read them live
	live := map[string]ListedName{}
	for start := 0; start < len(ids); start += replayLockBatch {
		part := ids[start:min(start+replayLockBatch, len(ids))]
		in, args := inJobs(part)
		err = eachOn(tx, `SELECT id,session_key,name,type FROM names WHERE id IN `+in+` ORDER BY id LIMIT 100 FOR UPDATE`, args, func(rows *sql.Rows) error {
			var id int64
			var session, name, kind string
			if err := rows.Scan(&id, &session, &name, &kind); err != nil {
				return err
			}
			if session == chat {
				live[fmt.Sprintf("N%d", id)] = ListedName{Name: name, Type: kind}
			}
			return nil
		})
		if err != nil {
			return res, err
		}
		refs := []any{}
		for _, id := range part {
			refs = append(refs, fmt.Sprintf("N%d", id))
		}
		err = eachOn(tx, `SELECT name_ref FROM name_relations WHERE how='user_alias' AND name_ref IN (`+strings.TrimSuffix(strings.Repeat("?,", len(refs)), ",")+`)`, refs, func(rows *sql.Rows) error {
			var ref string
			if err := rows.Scan(&ref); err != nil {
				return err
			}
			delete(live, ref) // merged meanwhile: no longer canonical
			return nil
		})
		if err != nil {
			return res, err
		}
	}
	current := make([]ListedName, 0, len(names))
	for _, n := range names {
		if v, ok := live[n.ID]; ok {
			n.Name, n.Type = v.Name, v.Type
		} else if candidate[nameNumber(n.ID)] {
			n.Inherited = true // gone, merged or not owned: leave out of the plan
		}
		current = append(current, n)
	}
	// Lock the live memory rows relevant to ranking or the affected plan
	// in the same bounded PK order used by replay.
	probe := &resolver{ids: map[string]string{}}
	for _, n := range current {
		if candidate[nameNumber(n.ID)] {
			for _, id := range dedupMemberIDs(n) {
				probe.ids[id] = id
			}
		}
	}
	affected, err := memoryReplayCandidates(tx, probe)
	if err != nil {
		return res, err
	}
	for _, batch := range chunkIDs(affected, replayLockBatch) {
		if err := eachOn(tx, `SELECT id FROM memories WHERE id IN (`+placeholders(len(batch))+`) ORDER BY id LIMIT 100 FOR UPDATE`, idArgs(batch), func(rows *sql.Rows) error {
			var id int64
			return rows.Scan(&id)
		}); err != nil {
			return res, err
		}
	}
	plan := buildDedupPlan(tx, current)
	if plan.err != nil {
		return res, plan.err // a store failure, not a changed plan
	}
	if plan.token != token {
		return res, ErrDedupPlanChanged
	}
	if len(plan.eligible) == 0 {
		return res, ErrNothingToMerge
	}
	// the user aliases before this batch: a slot whose origin is an older
	// alias of a merged name is attributed to that name's merge
	pre, err := userNameResolver(tx)
	if err != nil {
		return res, err
	}
	// every edge and name_merges row first, then one replay pass; each
	// rewritten slot is journaled under its own merge so any one merge can
	// be undone alone
	mergeOps := map[string]int64{}
	var last int64
	for _, g := range plan.eligible {
		for _, m := range g.Merges {
			n, err := ownName(tx, chat, m.ID)
			if err != nil {
				return res, err
			}
			op, err := insertNameMerge(tx, chat, g.Keep.ID, n)
			if err != nil {
				return res, err
			}
			mergeOps[m.ID], last = op, op
			res.MergeIDs = append(res.MergeIDs, op)
			res.MergedCount++
		}
		res.MergedGroups++
	}
	r, err := userNameResolver(tx)
	if err != nil {
		return res, err
	}
	opFor := func(origin string) int64 {
		if op, ok := mergeOps[origin]; ok {
			return op
		}
		if to, ok := pre.ids[origin]; ok {
			if op, ok := mergeOps[to]; ok {
				return op
			}
		}
		return last
	}
	changed, err := applyNameReferencesBatch(tx, 0, opFor, r)
	if err != nil {
		return res, err
	}
	if err = tx.Commit(); err != nil {
		return DedupResult{MergeIDs: []int64{}, Sessions: []string{}}, err
	}
	res.Sessions = append(res.Sessions, changed...)
	sort.Strings(res.Sessions)
	res.OK, res.ReindexedSessions = true, len(res.Sessions)
	return res, nil
}

// userAliasEdges reads the one-hop user_alias edges (EditName, MergeNames)
// reachable from the given ids. Model alias/disguise relations are never
// followed.
func userAliasEdges(tx *sql.Tx, ids []string) (map[string]string, error) {
	aliases := map[string]string{}
	seen := map[string]bool{}
	refs := ids
	for len(refs) > 0 {
		args := []any{}
		for _, id := range refs {
			if strings.HasPrefix(id, "N") && !seen[id] {
				seen[id] = true
				args = append(args, id)
			}
		}
		refs = nil
		for start := 0; start < len(args); start += 250 {
			part := args[start:min(start+250, len(args))]
			err := eachOn(tx, `SELECT name_ref,same_as FROM name_relations WHERE how='user_alias' AND name_ref IN (`+strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")+`) ORDER BY id`, part, func(rows *sql.Rows) error {
				var from, to string
				if err := rows.Scan(&from, &to); err != nil {
					return err
				}
				if from != to {
					aliases[from] = to
					refs = append(refs, to)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return aliases, nil
}

// canonicalNames rewrites each name's ID to its user_alias canonical ID, so a
// renamed or merged surface and its keeper count as one candidate. The walk is
// strictly causal: it advances one hop at a time only to a keeper in visible
// (the generating job's earlier scope) and stops before any later or
// off-scope keeper, so that job still issues the earlier ID and the merge is
// materialized afterwards with its origin journaled for UnmergeNames.
func canonicalNames(tx *sql.Tx, names []memory.KnownName, visible map[string]bool) error {
	ids := make([]string, len(names))
	for i, n := range names {
		ids[i] = n.ID
	}
	edges, err := userAliasEdges(tx, ids)
	if err != nil {
		return err
	}
	for i := range names {
		cur := names[i].ID
		visited := map[string]bool{cur: true}
		for {
			next, ok := edges[cur]
			if !ok || visited[next] || !visible[next] {
				break
			}
			if _, valid := detailID(next, 'N'); !valid {
				break
			}
			visited[next] = true
			cur = next
		}
		names[i].ID = cur
	}
	return nil
}
