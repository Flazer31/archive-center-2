package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// BodyScanTurn contains only local, completed evidence. Text keeps the
// cleaned source rows separate so a quote cannot cross a message boundary.
type BodyScanTurn struct {
	Number int
	JobID  int64
	Text   []string
}

// BodyScanPerson is one canonical candidate. Appearances retains the original
// IDs under which the person appeared, even when those names are merged.
type BodyScanPerson struct {
	Who         string
	Aliases     map[string]string
	Appearances map[int64][]string
	Facts       []BodyScanFact
}

type BodyScanFact struct {
	Turn int
	Text string
}

type BodyScanPlan struct {
	People      []BodyScanPerson
	Turns       []BodyScanTurn
	PersonNames map[string][]string
}

type ScannedBodyProfile struct {
	JobID int64
	// An unstaged row can depend on a verified child row on another turn.
	ChildJobID                                       int64
	Who, Canonical, Name, Sex, Species, Stage, Quote string
}

type BodyScanSaved struct {
	ProfilesSaved int      `json:"profiles_saved"`
	Added         []string `json:"added"`
}

var ErrBodyScanTrackingOff = errors.New("body tracking is off")

// NormalizeScannedBodySex uses the same vocabulary as the profile reader.
func NormalizeScannedBodySex(s string) string {
	return sexWords[strings.ToLower(strings.TrimSpace(s))]
}

// scannedProfileEvent is the profile a scan stores over the stored profile
// (existing) and what this save already stored (prior), or false when it
// adds nothing. A recorded profile with a sex is only refined: a child stage
// it lacks, or a species it lacks (a non-human kind the text names, N3); its
// sex and any species it has stay. A species not yet known is new too, so
// a non-human kind given with a sex already known is not dropped.
func scannedProfileEvent(existing, prior bodyProfile, event memory.BodyEvent) (memory.BodyEvent, bool) {
	if existing.stage == "child" {
		return event, false
	}
	if existing.sex != "" {
		child := event.Stage == "child" && existing.stage == ""
		species := existing.species == "" && strings.TrimSpace(event.Species) != ""
		if !child && !species {
			return event, false
		}
		event.Sex = ""
		if !child {
			event.Stage = ""
		}
		if !species {
			event.Species = ""
		}
	}
	// A species is new only when this save has none yet: a second profile
	// for the same person naming another kind does not replace the first.
	if prior.species != "" {
		event.Species = ""
	}
	species := strings.TrimSpace(event.Species)
	if (event.Sex == "" || event.Sex == prior.sex) && (event.Stage == "" || event.Stage == prior.stage) &&
		species == "" {
		return event, false
	}
	return event, true
}

type bodyScanScope struct {
	jobs  []int64
	dates map[int64]string
	local []BodyScanTurn
	// turn is each job's turn, 1-based among the turns read (off turns
	// skipped), as BodyStates counts them
	turn map[int64]int
}

func (d *DB) bodyScanScope(chatKey string, scope []memory.ScopedTurn, includeText bool) (bodyScanScope, error) {
	out := bodyScanScope{dates: map[int64]string{}, turn: map[int64]int{}}
	read := 0
	for i, turn := range scope {
		if turn.Off {
			continue
		}
		read++
		jobs, src, err := d.turnJobs(turn)
		if err != nil {
			return out, err
		}
		for _, id := range jobs {
			out.jobs = append(out.jobs, id)
			out.dates[id] = memory.DateText(src.Dates)
			out.turn[id] = read
			// turnJobs verifies session_key and state against the source.
			if id <= 0 || turn.Past || src.Session != chatKey {
				continue
			}
			ev := BodyScanTurn{Number: i + 1, JobID: id}
			if includeText {
				clean := memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(src))
				for _, m := range clean.Members {
					ev.Text = append(ev.Text, m.Data)
				}
				for _, r := range clean.Responses {
					ev.Text = append(ev.Text, r.Data)
				}
			}
			out.local = append(out.local, ev)
		}
	}
	return out, nil
}

type bodyScanEligibility struct {
	merged   map[string]string
	profiles map[string]bodyProfile
	blocked  map[string]bool
}

func (s bodyScanEligibility) eligible(who string) bool {
	return who != "" && !s.blocked[who] && s.profiles[who].sex == "" && s.profiles[who].stage != "child"
}

func (d *DB) bodyScanEligibility(tx *sql.Tx, chatKey string, scope bodyScanScope) (bodyScanEligibility, error) {
	var out bodyScanEligibility
	// bodyPeople uses these same two readers. Resolve the aliases on the
	// caller's transaction so merges, profiles and settings share the snapshot.
	r, err := userNameResolver(tx)
	if err != nil {
		return out, err
	}
	links, err := d.bodyIdentities(scope.jobs)
	if err != nil {
		return out, err
	}
	out.merged = bodySets(r.ids, links)
	canon := func(id string) string { return canonicalBodyID(id, out.merged) }
	profiles, err := d.bodyProfiles(scope.jobs)
	if err != nil {
		return out, err
	}
	out.profiles = personProfiles(profiles, canon)
	out.blocked = map[string]bool{}

	// Follow the screen's settings owner, including a merged-away name
	// which owns the settings when the canonical ID has no row.
	seen := map[string]bool{}
	err = d.each(`SELECT who FROM body_settings WHERE session_key=? AND who<>'' ORDER BY who`, []any{chatKey}, func(rows *sql.Rows) error {
		var who string
		if err := rows.Scan(&who); err != nil {
			return err
		}
		seen[canon(who)] = true
		return nil
	})
	if err != nil {
		return out, err
	}
	trackingOn := map[string]bool{}
	for who := range seen {
		p, _, err := d.bodyPersonAs(chatKey, who, out.merged)
		if err != nil {
			return out, err
		}
		out.blocked[who] = p.Traits.Tracking == "on" || p.Traits.Tracking == "off"
		trackingOn[who] = p.Traits.Tracking == "on"
	}
	return out, d.bodyScanEvents(chatKey, scope, canon, out.blocked, out.profiles, trackingOn)
}

// Read observed births with the existing model disabled. A child_named
// record alone is insufficient: it must resolve to an observed birth. A
// person read as a born child by name and time (newbornNamesakes, shared
// with BodyStates) is blocked as the child is.
func (d *DB) bodyScanEvents(chatKey string, scope bodyScanScope, canon func(string) string, blocked map[string]bool, profiles map[string]bodyProfile, trackingOn map[string]bool) error {
	in, args := inJobs(scope.jobs)
	args = append(args, chatKey)
	type scanRecord struct {
		job                int64
		who, when, dayText string
		record             body.Record
	}
	var records []scanRecord
	hasBirthRecord := false
	err := d.each(`SELECT job_id, who, kind, detail, day_text FROM body_events
		WHERE kind<>'profile' AND (job_id IN `+in+` OR (job_id=0 AND session_key=?))
		ORDER BY job_id, pos, id`, args, func(rows *sql.Rows) error {
		var x scanRecord
		var kind, raw string
		if err := rows.Scan(&x.job, &x.who, &kind, &raw, &x.dayText); err != nil {
			return err
		}
		x.who = canon(x.who)
		var e memory.BodyEvent
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			if kind == "pregnancy_ended" || kind == "child_named" {
				return err
			}
			blocked[x.who] = true // unreadable: kept blocked, as before
			return nil
		}
		// Only story tracking blocks a scan: a constitution, a body load or a
		// recollection (scoped flashback) says nothing about who is tracked.
		flashback := strings.TrimSpace(e.Scope) != ""
		if kind != "constitution" && kind != "body_load" && !flashback {
			blocked[x.who] = true
			x.when = e.When
			x.record = body.Record{Kind: kind, Outcome: e.Outcome, Child: canon(e.Child)}
			records = append(records, x)
			hasBirthRecord = hasBirthRecord || kind == "child_named" || (kind == "pregnancy_ended" && e.Outcome == "birth")
		}
		return nil
	})
	if err != nil || !hasBirthRecord || len(scope.jobs) == 0 {
		return err
	}
	_, dates, err := d.jobDates(scope.jobs, nil, scope.dates, scope.jobs[0])
	if err != nil {
		return err
	}
	place := map[int64]int{0: len(scope.jobs)}
	var now body.Day
	for i, id := range scope.jobs {
		place[id] = i
		if day := body.DayOf(dates[id]); day.Known() {
			now = day
		}
	}
	var evs []bodyTurnEvent
	var births []scanRecord
	sort.SliceStable(records, func(i, j int) bool { return place[records[i].job] < place[records[j].job] })
	for _, x := range records {
		day := dates[x.job]
		if x.job == 0 {
			day = x.dayText
		}
		x.record.Day = body.EventDay(x.when, body.DayOf(day))
		if x.record.Day.Same(now) && x.record.Day.N > now.N {
			continue
		}
		evs = append(evs, bodyTurnEvent{who: x.who, kind: x.record.Kind, outcome: x.record.Outcome,
			child: x.record.Child, turn: scope.turn[x.job], day: x.record.Day})
		if x.record.Kind == "child_named" || (x.record.Kind == "pregnancy_ended" && x.record.Outcome == "birth") {
			births = append(births, x)
		}
	}
	stage := map[string]string{}
	for who, p := range profiles {
		stage[who] = p.stage
	}
	namesakes, err := d.bodyNewbornNamesakes(scope.jobs, scope.turn, canon, evs, nil, stage, trackingOn, nil)
	if err != nil {
		return err
	}
	for who := range namesakes {
		blocked[who] = true
	}
	sort.SliceStable(births, func(i, j int) bool {
		a, b := births[i], births[j]
		if a.job != b.job {
			return place[a.job] < place[b.job]
		}
		return a.record.Kind == "pregnancy_ended" && b.record.Kind == "child_named"
	})
	byMother := map[string][]body.Record{}
	for _, x := range births {
		byMother[x.who] = append(byMother[x.who], x.record)
	}
	for who, recs := range byMother {
		st, _, _ := body.Assess(body.Toggles{}, "", body.Person{Who: who, Spec: body.DefaultSpec()}, recs, now)
		for _, b := range st.Births {
			if b.Child != "" {
				blocked[b.Child] = true
			}
		}
	}
	return nil
}

// BodyScanPlan reads a consistent snapshot without invoking the body model's
// persistence path. Attached turns affect eligibility but supply no prompt text.
func (d *DB) BodyScanPlan(ctx context.Context, chatKey string, scope []memory.ScopedTurn) (BodyScanPlan, error) {
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return BodyScanPlan{}, err
	}
	defer tx.Rollback()
	read := &DB{sql: snapshotSQL{tx: tx}}
	s, err := read.bodyScanScope(chatKey, scope, true)
	if err != nil || len(s.local) == 0 {
		return BodyScanPlan{}, err
	}
	rules, err := read.bodyScanEligibility(tx, chatKey, s)
	if err != nil {
		return BodyScanPlan{}, err
	}
	return read.bodyScanEvidence(s, rules)
}

func scanQuoteInRows(q string, rows []string) bool {
	q = strings.Join(strings.Fields(q), " ")
	if q == "" {
		return false
	}
	for _, row := range rows {
		if strings.Contains(strings.Join(strings.Fields(row), " "), q) {
			return true
		}
	}
	return false
}

func (d *DB) bodyScanEvidence(scope bodyScanScope, rules bodyScanEligibility) (BodyScanPlan, error) {
	turns := scope.local
	var jobs []int64
	local := map[int64]BodyScanTurn{}
	for _, t := range turns {
		jobs = append(jobs, t.JobID)
		local[t.JobID] = t
	}
	items, err := d.ItemsOf(jobs)
	if err != nil {
		return BodyScanPlan{}, err
	}
	names, err := d.bodyScanNames(scope.jobs)
	if err != nil {
		return BodyScanPlan{}, err
	}
	present := bodyScanPresent(names, local, items, rules.merged)
	out := BodyScanPlan{Turns: turns, PersonNames: map[string][]string{}}
	index := map[string]int{}
	owner := map[string]string{}
	for _, n := range names {
		who := canonicalBodyID(n.ID, rules.merged)
		out.PersonNames[who] = append(out.PersonNames[who], n.Name)
		if !present[who] || !rules.eligible(who) {
			continue
		}
		i, ok := index[who]
		if !ok {
			i = len(out.People)
			index[who] = i
			out.People = append(out.People, BodyScanPerson{Who: who, Aliases: map[string]string{}, Appearances: map[int64][]string{}})
		}
		p := &out.People[i]
		owner[n.ID] = who
		p.Aliases[n.ID] = n.Name
		if _, ok := local[n.Job]; ok {
			p.Appearances[n.Job] = append(p.Appearances[n.Job], n.ID)
		}
	}
	for _, m := range items.Mentions {
		if who, ok := owner[m.Target]; ok {
			p := &out.People[index[who]]
			p.Appearances[m.Job] = append(p.Appearances[m.Job], m.Target)
		}
	}
	for _, m := range items.Memories {
		for _, id := range memory.NameRefs(m.Memory) {
			who, ok := owner[id]
			if !ok {
				continue
			}
			p := &out.People[index[who]]
			p.Appearances[m.Job] = append(p.Appearances[m.Job], id)
			switch strings.TrimSpace(m.Mode) {
			case "정체", "관계", "identity", "relation", "relationship":
				// The observed quote supplies the fact without importing
				// generated prose that may have read hidden reasoning.
				if t := local[m.Job]; scanQuoteInRows(m.Q, t.Text) {
					p.Facts = append(p.Facts, BodyScanFact{Turn: t.Number, Text: m.Mode + ": " + m.Q})
				}
			}
		}
	}
	for _, rel := range items.Relations {
		t := local[rel.Job]
		if !scanQuoteInRows(rel.Q, t.Text) {
			continue
		}
		for _, id := range []string{rel.Name, rel.SameAs} {
			if who, ok := owner[id]; ok {
				p := &out.People[index[who]]
				p.Facts = append(p.Facts, BodyScanFact{Turn: t.Number, Text: "관계: " + rel.Q})
			}
		}
	}
	return out, nil
}

func (d *DB) bodyScanNames(jobs []int64) ([]StoredName, error) {
	var names []StoredName
	in, args := inJobs(jobs)
	err := d.each(`SELECT id, job_id, name FROM names WHERE job_id IN `+in+`
		AND LOWER(TRIM(type))='person' ORDER BY id`, args, func(rows *sql.Rows) error {
		var n StoredName
		var id int64
		if err := rows.Scan(&id, &n.Job, &n.Name); err != nil {
			return err
		}
		n.ID = "N" + strconv.FormatInt(id, 10)
		names = append(names, n)
		return nil
	})
	return names, err
}

// A text match cannot bring an identity into local scope. References count
// only when their person is still defined somewhere in the live read scope.
func bodyScanPresent(names []StoredName, local map[int64]BodyScanTurn, items Items, merged map[string]string) map[string]bool {
	known, present := map[string]bool{}, map[string]bool{}
	for _, n := range names {
		known[n.ID] = true
		if _, ok := local[n.Job]; ok {
			present[canonicalBodyID(n.ID, merged)] = true
		}
	}
	add := func(id string) {
		if known[id] {
			present[canonicalBodyID(id, merged)] = true
		}
	}
	for _, m := range items.Mentions {
		add(m.Target)
	}
	for _, m := range items.Memories {
		for _, id := range memory.NameRefs(m.Memory) {
			add(id)
		}
	}
	return present
}

// SaveScannedBodyProfiles rechecks eligibility and source jobs on one
// transaction. The settings row serializes scans even across handlers.
func (d *DB) SaveScannedBodyProfiles(ctx context.Context, chatKey string, scope []memory.ScopedTurn, profiles []ScannedBodyProfile) (BodyScanSaved, error) {
	if len(profiles) == 0 {
		return BodyScanSaved{Added: []string{}}, nil
	}
	return againOnConflict(func() (BodyScanSaved, error) {
		return d.saveScannedBodyProfiles(ctx, chatKey, scope, profiles)
	})
}

func (d *DB) saveScannedBodyProfiles(ctx context.Context, chatKey string, scope []memory.ScopedTurn, profiles []ScannedBodyProfile) (BodyScanSaved, error) {
	out := BodyScanSaved{Added: []string{}}
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE name='body_tracking' FOR UPDATE`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrBodyScanTrackingOff
	}
	if err != nil {
		return out, err
	}
	var toggles body.Toggles
	if err := json.Unmarshal([]byte(raw), &toggles); err != nil {
		return out, err
	}
	if !toggles.Any() {
		return out, ErrBodyScanTrackingOff
	}

	// Lock the lifecycle and jobs before taking the consistent read:
	// observations and generation commits cannot replace a supporting
	// source or add a newer competing profile during the save.
	if err := lockBodyScanRows(tx, chatKey, scope); err != nil {
		return out, err
	}
	read := &DB{sql: snapshotSQL{tx: tx}}
	s, err := read.bodyScanScope(chatKey, scope, false)
	if err != nil {
		return out, err
	}
	persisted, found, err := loadSessionOn(tx, chatKey)
	if err != nil || !found {
		return out, err
	}
	current, err := read.bodyScanScope(chatKey, memory.ScopeOf(persisted), false)
	if err != nil {
		return out, err
	}
	// A turn may have arrived after the pipeline lock was released. Its
	// completed job can already contain a correction. Skip this save if
	// the transaction sees a job outside the refreshed pipeline snapshot.
	snapshotJobs := map[int64]bool{}
	for _, id := range s.jobs {
		snapshotJobs[id] = true
	}
	for _, id := range current.jobs {
		if !snapshotJobs[id] {
			return out, nil
		}
	}
	snapshotLocal := map[int64]bool{}
	for _, t := range s.local {
		snapshotLocal[t.JobID] = true
	}
	local := map[int64]BodyScanTurn{}
	var liveLocalJobs []int64
	for _, t := range current.local {
		if snapshotLocal[t.JobID] {
			local[t.JobID] = t
			liveLocalJobs = append(liveLocalJobs, t.JobID)
		}
	}
	rules, err := read.bodyScanEligibility(tx, chatKey, current)
	if err != nil {
		return out, err
	}
	names, err := read.bodyScanNames(current.jobs)
	if err != nil {
		return out, err
	}
	items, err := read.ItemsOf(liveLocalJobs)
	if err != nil {
		return out, err
	}
	present := bodyScanPresent(names, local, items, rules.merged)
	canon := func(id string) string { return canonicalBodyID(id, rules.merged) }
	ordered := append([]ScannedBodyProfile(nil), profiles...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return local[ordered[i].JobID].Number < local[ordered[j].JobID].Number
	})
	seen := map[string]bodyProfile{}
	savedNames := map[string]ScannedBodyProfile{}
	var savedPeople []string
	for _, p := range ordered {
		who := canon(p.Who)
		if _, ok := local[p.JobID]; !ok || who != p.Canonical || !present[who] || rules.blocked[who] {
			continue
		}
		if p.ChildJobID != 0 {
			if _, ok := local[p.ChildJobID]; !ok {
				continue
			}
		}
		event := memory.BodyEvent{Kind: "profile", Who: p.Who, Sex: NormalizeScannedBodySex(p.Sex), Species: p.Species, Stage: stageWords[p.Stage], Q: p.Quote}
		if event.Sex == "" && event.Stage != "child" {
			continue
		}
		existing := rules.profiles[who]
		prior, ok := seen[who]
		if !ok {
			prior = existing
		}
		event, ok = scannedProfileEvent(existing, prior, event)
		if !ok {
			continue
		}
		detail, err := json.Marshal(event)
		if err != nil {
			return out, err
		}
		var pos int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(pos), -1)+1 FROM body_events WHERE job_id=?`,
			p.JobID).Scan(&pos); err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO body_events(session_key, job_id, pos, kind, who, detail)
			VALUES (?, ?, ?, 'profile', ?, ?)`, chatKey, p.JobID, pos, p.Who, string(detail)); err != nil {
			return out, err
		}
		out.ProfilesSaved++
		seen[who] = prior.over(readProfile(event))
		if _, ok := savedNames[who]; !ok {
			savedPeople = append(savedPeople, who)
		}
		savedNames[who] = p
	}
	if out.ProfilesSaved > 0 {
		rows, err := read.bodyProfiles(current.jobs)
		if err != nil {
			return out, err
		}
		final := personProfiles(rows, canon)
		for _, who := range savedPeople {
			if final[who].sex != "female" || final[who].stage == "child" {
				continue
			}
			p := savedNames[who]
			names, err := read.NamesByID([]string{who, p.Who})
			if err != nil {
				return out, err
			}
			for _, name := range []string{names[who], names[p.Who], p.Name} {
				if strings.TrimSpace(name) != "" {
					out.Added = append(out.Added, name)
					break
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return BodyScanSaved{}, err
	}
	return out, nil
}

func lockBodyScanRows(tx *sql.Tx, chatKey string, scope []memory.ScopedTurn) error {
	discard := func(*sql.Rows) error { return nil }
	for _, q := range []string{
		`SELECT turn_id FROM logical_turns WHERE session_key=? FOR UPDATE`,
		`SELECT pos FROM session_past WHERE session_key=? FOR UPDATE`,
		`SELECT who FROM body_settings WHERE session_key=? FOR UPDATE`,
	} {
		if err := eachOn(tx, q, []any{chatKey}, discard); err != nil {
			return err
		}
	}
	var args []any
	seen := map[string]bool{}
	add := func(src memory.Source) {
		key := src.Key()
		if !seen[key] {
			seen[key] = true
			args = append(args, src.Session, src.Turn, key)
		}
	}
	for _, t := range scope {
		if !t.Off {
			add(t.Source)
			add(t.OwnSource())
		}
	}
	for start := 0; start < len(args); start += 750 {
		end := min(start+750, len(args))
		tuples := strings.TrimSuffix(strings.Repeat("(?,?,?),", (end-start)/3), ",")
		if err := eachOn(tx, `SELECT job_id FROM gen_jobs WHERE (session_key,turn_id,source_key) IN (`+tuples+`) FOR UPDATE`, args[start:end], discard); err != nil {
			return err
		}
	}
	return nil
}
