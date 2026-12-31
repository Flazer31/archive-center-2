package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// PreviewCount distinguishes a failed read from an observed zero. SQL errors
// are deliberately not returned to management clients (they can contain data).
type PreviewCount struct {
	Count  *int64 `json:"count"`
	Status string `json:"status"`
}

type PreviewName struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

type NameMergePreview struct {
	Keep     PreviewName             `json:"keep"`
	Merge    PreviewName             `json:"merge"`
	Counts   map[string]PreviewCount `json:"counts"`
	Warnings []string                `json:"warnings"`
}

func previewValue(n int64) PreviewCount { return PreviewCount{Count: &n, Status: "available"} }

// PreviewMergeNames is advisory only. It neither enters a pipeline session nor
// changes the merge contract. Global IDs mean child-owned references move too;
// equal spelling in an unrelated chat does not. Only the two supplied IDs and
// their stored kinds are exposed: no name surfaces, quotes, relationship
// endpoints, chat IDs or memory bodies (including protected ones) leave here.
func (d *DB) PreviewMergeNames(chat, keep, merge string, roles ...*SpoilerRole) (NameMergePreview, error) {
	role := firstSpoilerRole(roles)
	out := NameMergePreview{Keep: PreviewName{ID: keep}, Merge: PreviewName{ID: merge}, Counts: map[string]PreviewCount{}, Warnings: []string{}}
	for _, n := range []*PreviewName{&out.Keep, &out.Merge} {
		id, ok := detailID(n.ID, 'N')
		if !ok {
			return out, ErrNameNotFound
		}
		var name string
		err := d.sql.QueryRow(`SELECT type,name FROM names WHERE id=? AND session_key=?`, id, chat).Scan(&n.Type, &name)
		if err == sql.ErrNoRows {
			return out, ErrNameNotFound
		}
		if err != nil {
			return out, err
		}
		if !role.Allows(n.ID) || !role.AllowsText(name) {
			return out, ErrNameNotFound
		}
	}
	count := func(key, query string, args ...any) {
		var n int64
		if keep == merge {
			out.Counts[key] = previewValue(0)
			return
		}
		if err := d.sql.QueryRow(query, args...).Scan(&n); err != nil {
			out.Counts[key] = PreviewCount{Status: "unavailable"}
		} else {
			out.Counts[key] = previewValue(n)
		}
	}
	refs := referencePreview{kinds: map[string]int64{}, scope: map[referenceJob]bool{}}
	var refErr error
	if keep != merge {
		refs, refErr = d.previewReferenceMemories(map[string]string{merge: keep}, role)
	}
	for _, kind := range []string{"event", "fact", "view"} {
		out.Counts["memories_"+kind] = previewValue(refs.kinds[kind])
	}
	out.Counts["memories"], out.Counts["effects"] = previewValue(refs.matched), previewValue(refs.effects)
	if refErr != nil {
		for _, key := range []string{"memories", "memories_event", "memories_fact", "memories_view", "effects"} {
			out.Counts[key] = PreviewCount{Status: "unavailable"}
		}
	}
	if role != nil {
		// Global rewrite totals can include rows from concealed memories or other chats.
		global := PreviewCount{Status: "unavailable"}
		if keep == merge {
			global = previewValue(0)
		}
		for _, key := range []string{"links", "awareness", "relations", "user_aliases", "mentions", "memory_was", "search_refs", "search_words",
			"sessions", "jobs", "other_sessions", "other_jobs", "same_name_others", "protected_names", "contextual_documents",
			"documents_changed", "flat_documents", "embedding_jobs"} {
			out.Counts[key] = global
		}
		if refErr == nil && refs.docsErr == nil {
			out.Counts["documents_changed"], out.Counts["flat_documents"] = previewValue(refs.docs), previewValue(refs.docs)
		}
		// These counts concern only the two admitted names.
		count("user_aliases_added", `SELECT 1`)
		count("same_name_pair", `SELECT COUNT(*) FROM names a JOIN names b ON b.id=? WHERE a.id=? AND a.name=b.name`, strings.TrimPrefix(merge, "N"), strings.TrimPrefix(keep, "N"))
		out.addPairWarnings()
		return out, nil
	}
	count("links", `SELECT COUNT(*) FROM links WHERE from_ref=? OR to_ref=?`, merge, merge)
	count("awareness", `SELECT COUNT(*) FROM awareness WHERE target=? OR who=? OR from_who=? OR ref=?`, merge, merge, merge, merge)
	count("relations", `SELECT COUNT(*) FROM name_relations WHERE name_ref=? OR same_as=?`, merge, merge)
	count("user_aliases", `SELECT COUNT(*) FROM name_relations WHERE how='user_alias' AND (name_ref=? OR same_as=?)`, merge, merge)
	if keep == merge {
		out.Counts["user_aliases_added"] = previewValue(0)
	} else {
		out.Counts["user_aliases_added"] = previewValue(1)
	}
	count("mentions", `SELECT COUNT(*) FROM mentions WHERE target=?`, merge)
	count("memory_was", `SELECT COUNT(*) FROM memory_was WHERE target=?`, merge)
	count("search_refs", `SELECT COUNT(*) FROM search_refs WHERE ref=?`, merge)
	count("search_words", `SELECT COUNT(*) FROM search_words WHERE item=?`, merge)
	scopeErr := refErr
	if keep != merge && scopeErr == nil {
		scopeErr = d.previewOtherReferenceJobs(merge, refs.scope)
	}
	sessions, jobsAll, otherSessions, otherJobs := map[string]bool{}, map[int64]bool{}, map[string]bool{}, map[int64]bool{}
	for item := range refs.scope {
		sessions[item.session], jobsAll[item.job] = true, true
		if item.session != chat {
			otherSessions[item.session], otherJobs[item.job] = true, true
		}
	}
	for key, value := range map[string]int{"sessions": len(sessions), "jobs": len(jobsAll), "other_sessions": len(otherSessions), "other_jobs": len(otherJobs)} {
		out.Counts[key] = previewValue(int64(value))
		if scopeErr != nil {
			out.Counts[key] = PreviewCount{Status: "unavailable"}
		}
	}
	// Warnings disclose no surfaces or identity assertions, including disguise.
	count("same_name_others", `SELECT COUNT(*) FROM names n JOIN names a ON a.id=? JOIN names b ON b.id=? WHERE n.session_key=? AND n.id<>a.id AND n.id<>b.id AND (n.name=a.name OR n.name=b.name)`, strings.TrimPrefix(keep, "N"), strings.TrimPrefix(merge, "N"), chat)
	count("same_name_pair", `SELECT COUNT(*) FROM names a JOIN names b ON b.id=? WHERE a.id=? AND a.name=b.name`, strings.TrimPrefix(merge, "N"), strings.TrimPrefix(keep, "N"))
	if v := out.Counts["same_name_others"]; v.Count != nil && *v.Count > 0 {
		out.Warnings = append(out.Warnings, "same_name_other_targets")
	}
	out.addPairWarnings()
	count("protected_names", `SELECT COUNT(DISTINCT n.id) FROM names n WHERE n.id IN (?,?) AND EXISTS (SELECT 1 FROM awareness a WHERE a.kind IN ('unaware','hide_from') AND (a.target=CONCAT('N',n.id) OR a.target IN (SELECT CONCAT('R',r.id) FROM name_relations r WHERE r.name_ref=CONCAT('N',n.id) OR r.same_as=CONCAT('N',n.id))))`, strings.TrimPrefix(keep, "N"), strings.TrimPrefix(merge, "N"))
	if v := out.Counts["protected_names"]; v.Count != nil && *v.Count > 0 {
		out.Warnings = append(out.Warnings, "protected_name_change")
	}
	for _, key := range []string{"documents_changed", "embedding_jobs", "flat_documents", "contextual_documents"} {
		out.Counts[key] = PreviewCount{Status: "unavailable"}
	}
	if keep == merge {
		for _, key := range []string{"documents_changed", "embedding_jobs", "flat_documents", "contextual_documents"} {
			out.Counts[key] = previewValue(0)
		}
	} else if refErr == nil && refs.docsErr == nil {
		docs, jobs := refs.docs, refs.jobs
		out.Counts["documents_changed"], out.Counts["flat_documents"] = previewValue(docs), previewValue(docs)
		out.Counts["embedding_jobs"] = previewValue(int64(len(jobs)))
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
			out.Counts["contextual_documents"] = previewValue(total)
		}
	}
	return out, nil
}

func (out *NameMergePreview) addPairWarnings() {
	if v := out.Counts["same_name_pair"]; v.Count != nil && *v.Count > 0 {
		out.Warnings = append(out.Warnings, "same_name_distinct_ids")
	}
	if out.Keep.ID != out.Merge.ID && out.Keep.Type != "" && out.Merge.Type != "" && !referenceNameTypeEqual(out.Keep.Type, out.Merge.Type) {
		out.Warnings = append(out.Warnings, "different_types")
	}
}

// referencePreview reads the same typed coordinates as merge replay. Only
// one PK page of details is retained, together with counts and job/session
// identities for the preview.
type referencePreview struct {
	matched, effects, docs int64
	kinds                  map[string]int64
	jobs                   []int64
	scope                  map[referenceJob]bool
	docsErr                error
}

type referenceJob struct {
	session string
	job     int64
}

// The SQL predicate is only a coarse candidate filter. Typed slot traversal
// is the authority, including leading-zero legacy IDs and compound subjects.
// Unrelated bodies never cross the preview's database connection.
func referenceCandidateFilter(pairs map[string]string) (string, []any) {
	var patterns []string
	for ref := range pairs {
		if id, ok := detailID(canonicalRecordID(ref), 'N'); ok {
			patterns = append(patterns, "N0*"+fmt.Sprint(id))
		}
	}
	sort.Strings(patterns)
	var where []string
	var args []any
	for _, chunk := range chunkStrings(patterns, replayTableRefs) {
		where = append(where, "detail REGEXP ?")
		args = append(args, strings.Join(chunk, "|"))
	}
	if len(where) == 0 {
		return "FALSE", nil
	}
	return "(" + strings.Join(where, " OR ") + ")", args
}

func (d *DB) previewReferenceMemories(pairs map[string]string, roles ...*SpoilerRole) (referencePreview, error) {
	role := firstSpoilerRole(roles)
	out := referencePreview{kinds: map[string]int64{}, scope: map[referenceJob]bool{}}
	r := resolver{ids: pairs}
	seen := map[int64]bool{}
	var after int64
	filter, filterArgs := referenceCandidateFilter(pairs)
	for {
		rows, err := d.sql.Query("SELECT id,job_id,detail,session_key FROM memories WHERE id>? AND "+filter+" ORDER BY id LIMIT 100", append([]any{after}, filterArgs...)...)
		if err != nil {
			return out, err
		}
		type row struct {
			id, job int64
			session string
			m       memory.Memory
		}
		var page []row
		count := 0
		for rows.Next() {
			var v row
			var raw sql.NullString
			if err := rows.Scan(&v.id, &v.job, &raw, &v.session); err != nil {
				rows.Close()
				return out, err
			}
			count++
			after = v.id
			if !raw.Valid || json.Unmarshal([]byte(raw.String), &v.m) != nil {
				continue
			}
			if role != nil {
				id := fmt.Sprintf("M%d", v.id)
				if !role.AllowsMemoryDetail(MemoryDetail{ID: id, Memory: v.m}) {
					continue
				}
				v.m.Effects, _ = role.projectPriorEffects(id, v.m.Effects)
			}
			if memoryHoldsAlias(&v.m, &r) {
				page = append(page, v)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		refsBySession := map[string][]string{}
		for _, v := range page {
			memoryReferenceSlots(&v.m, func(_ string, ref *string) {
				refsBySession[v.session] = append(refsBySession[v.session], *ref, mapStoredReference(&r, *ref))
			})
		}
		namesBySession := map[string]map[string]string{}
		for session, refs := range refsBySession {
			if out.docsErr != nil {
				break
			}
			names, err := scopedDocumentNamesOn(d.sql, session, refs)
			if err != nil {
				out.docsErr = err
				break
			}
			namesBySession[session] = names
		}
		for _, v := range page {
			out.matched++
			out.kinds[v.m.Kind]++
			out.scope[referenceJob{v.session, v.job}] = true
			effects := map[string]bool{}
			memoryReferenceSlots(&v.m, func(path string, ref *string) {
				if _, ok := pairs[*ref]; ok && strings.HasPrefix(path, "effects.") {
					slot, _, _ := strings.Cut(strings.TrimPrefix(path, "effects."), ".")
					effects[slot] = true
				}
			})
			out.effects += int64(len(effects))
			if out.docsErr == nil && memory.DocText(memory.KnownMemory{Memory: v.m}, namesBySession[v.session]) != memory.DocText(memory.KnownMemory{Memory: r.memory(v.m)}, namesBySession[v.session]) {
				out.docs++
				if !seen[v.job] {
					seen[v.job] = true
					out.jobs = append(out.jobs, v.job)
				}
			}
		}
		if count < 100 {
			return out, nil
		}
	}
}

// previewOtherReferenceJobs adds rows outside memory detail, which have
// independent owners. Body event JSON uses the same typed visitor as replay.
func (d *DB) previewOtherReferenceJobs(ref string, scope map[referenceJob]bool) error {
	query := "SELECT session_key,job_id FROM name_relations WHERE name_ref=? OR same_as=?" +
		" UNION SELECT session_key,job_id FROM mentions WHERE target=?" +
		" UNION SELECT session_key,job_id FROM awareness WHERE target=? OR who=? OR from_who=? OR ref=?" +
		" UNION SELECT session_key,job_id FROM links WHERE from_ref=? OR to_ref=?" +
		" UNION SELECT m.session_key,m.job_id FROM memory_was w JOIN memories m ON m.id=w.memory_id WHERE w.target=?" +
		" UNION SELECT session_key,job_id FROM search_refs WHERE ref=?" +
		" UNION SELECT session_key,job_id FROM search_words WHERE item=?"
	args := make([]any, 12)
	for i := range args {
		args[i] = ref
	}
	if err := d.each(query, args, func(rows *sql.Rows) error {
		var item referenceJob
		if err := rows.Scan(&item.session, &item.job); err != nil {
			return err
		}
		scope[item] = true
		return nil
	}); err != nil {
		return err
	}
	return lifecycleRegistry().each(func(e Extension) error {
		if e.previewNameReferences == nil {
			return nil
		}
		return e.previewNameReferences(d, ref, scope)
	})
}
