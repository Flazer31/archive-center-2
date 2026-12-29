package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// Body tracking (1.0 E09/E10). Events are stored with the generation job
// that read them, like memories, so a reroll, an edit, a deletion, a copy
// or a move treats them as it treats the turn's memory; an event a user
// records (job 0) belongs to the chat.
var bodyTables = []string{
	`CREATE TABLE IF NOT EXISTS body_events (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		session_key VARCHAR(191) NOT NULL,
		job_id BIGINT NOT NULL,             -- 0: recorded by the user
		pos INT NOT NULL,
		kind VARCHAR(32) NOT NULL,
		who LONGTEXT NOT NULL,          -- N<id>
		detail LONGTEXT NOT NULL,           -- the whole event with persistent ids
		episode_id VARCHAR(64) NOT NULL DEFAULT '',
		day_text VARCHAR(500) NOT NULL DEFAULT '', -- a user record's story day
		result LONGTEXT NULL,               -- the pregnancy model's result, once computed
		KEY by_job (job_id),
		KEY by_session (session_key, id)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS body_settings (
		session_key VARCHAR(191) NOT NULL,
		who VARCHAR(191) NOT NULL,          -- N<id>; '' holds the chat's seed
		spec LONGTEXT NOT NULL,             -- body.Spec, or the seed
		PRIMARY KEY (session_key, who)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
}

// bodyKinds are the event kinds stored; any other is noted and skipped.
var bodyKinds = map[string]bool{"period_start": true, "pregnancy_confirmed": true, "pregnancy_ended": true,
	"recovery_started": true, "recovery_ended": true, "conception_exposure": true, "emergency_contraception": true, "child_named": true, "paternity_learned": true, "profile": true,
	"constitution": true, "body_load": true}

// sexWords are the words a profile's sex is read as (the model may answer
// in the story's language).
var sexWords = map[string]string{"female": "female", "f": "female", "woman": "female", "girl": "female", "여성": "female", "여자": "female", "여": "female", "암컷": "female", "女": "female", "女性": "female",
	"male": "male", "m": "male", "man": "male", "boy": "male", "남성": "male", "남자": "male", "남": "male", "수컷": "male", "男": "male", "男性": "male", "other": "other"}

// stageWords are the words a profile's stage is read as (1.8 ⑤: child |
// adult; any other word is no stage).
var stageWords = map[string]string{"child": "child", "kid": "child", "infant": "child", "baby": "child", "newborn": "child", "toddler": "child",
	"아이": "child", "아동": "child", "어린이": "child", "유아": "child", "아기": "child", "신생아": "child", "子供": "child", "子ども": "child", "幼児": "child", "赤ちゃん": "child",
	"adult": "adult", "grown": "adult", "성인": "adult", "어른": "adult", "大人": "adult", "成人": "adult"}

// bodyProfile is a person's latest recorded profile.
type bodyProfile struct{ sex, species, stage string }

// over is p updated by a later profile: each value the later one gives
// holds (AC1: the last non-empty value)
func (p bodyProfile) over(later bodyProfile) bodyProfile {
	if later.sex != "" {
		p.sex = later.sex
	}
	if later.species != "" {
		p.species = later.species
	}
	if later.stage != "" {
		p.stage = later.stage
	}
	return p
}

func (p bodyProfile) text() string {
	t := p.sex
	for _, v := range []string{p.species, p.stage} {
		if v != "" {
			t += ", " + v
		}
	}
	return strings.Trim(t, ", ")
}

// profileNow reports a profile of the story now: not a flashback, a plan or
// a hypothesis, and not dated before or after the turn (like a body
// event's scope and time).
func profileNow(e memory.BodyEvent) bool {
	return strings.TrimSpace(e.Scope) == "" && strings.TrimSpace(e.When) == ""
}

// readProfile is a stored profile's sex (normalized), species and stage
// (child | adult, else none).
func readProfile(e memory.BodyEvent) bodyProfile {
	sex := strings.ToLower(strings.TrimSpace(e.Sex))
	if w, ok := sexWords[sex]; ok {
		sex = w
	}
	return bodyProfile{sex, strings.TrimSpace(e.Species), stageWords[strings.ToLower(strings.TrimSpace(e.Stage))]}
}

// profileRow is a profile recorded under a name.
type profileRow struct {
	who string
	p   bodyProfile
}

// personProfiles are each person's profile from the profiles recorded under
// any of their names in story order (person: the name a name is read as):
// each value the last gives holds, as in AC1. A profile records what the
// person really is (the critic is told a disguise's apparent kind is not
// her species), so a later value is a correction, under whichever name
// (telling an apparent kind from a correction by the name it was recorded
// under could not be done from the stored data).
func personProfiles(rows []profileRow, person func(string) string) map[string]bodyProfile {
	out := map[string]bodyProfile{}
	for _, r := range rows {
		k := person(r.who)
		out[k] = out[k].over(r.p)
	}
	return out
}

// bodyProfiles are the current profiles of the given jobs, in story order
// (the jobs' order).
func (d *DB) bodyProfiles(jobs []int64) ([]profileRow, error) {
	return (knownRows{d.sql}).bodyProfiles(jobs)
}

func (d knownRows) bodyProfiles(jobs []int64) ([]profileRow, error) {
	if len(jobs) == 0 {
		return nil, nil
	}
	type row struct {
		job int64
		who string
		p   bodyProfile
	}
	var rows []row
	err := inJobChunksOf(jobs, min(largeBatch, inBatch), func(in string, args []any) error {
		return d.each(`SELECT job_id, who, detail FROM body_events WHERE kind='profile' AND job_id IN `+in+` ORDER BY job_id, pos`, args, func(r *sql.Rows) error {
			var x row
			var detail string
			if err := r.Scan(&x.job, &x.who, &detail); err != nil {
				return err
			}
			var e memory.BodyEvent
			if err := json.Unmarshal([]byte(detail), &e); err != nil {
				return err
			}
			if !profileNow(e) {
				return nil
			}
			x.p = readProfile(e)
			rows = append(rows, x)
			return nil
		})
	})
	place := map[int64]int{}
	for i, j := range jobs {
		place[j] = i
	}
	sort.SliceStable(rows, func(a, b int) bool { return place[rows[a].job] < place[rows[b].job] })
	var out []profileRow
	for _, x := range rows {
		out = append(out, profileRow{x.who, x.p})
	}
	return out, err
}

// bodyPeople maps each name the user merged or the jobs' relations link to
// the name the person is read as (bodySets).
func (d *DB) bodyPeople(jobs []int64) (map[string]string, error) {
	into, err := d.userAliases()
	if err != nil {
		return nil, err
	}
	links, err := d.bodyIdentities(jobs)
	if err != nil {
		return nil, err
	}
	return bodySets(into, links), nil
}

func (d knownRows) bodyPeople(jobs []int64) (map[string]string, error) {
	r, err := userNameResolver(d.db)
	if err != nil {
		return nil, err
	}
	links, err := d.bodyIdentities(jobs)
	if err != nil {
		return nil, err
	}
	return bodySets(r.ids, links), nil
}

// knownProfiles adds to each name of k the body profile of the person it
// is read as (every name of one person shows the same), from the jobs in
// story order, while body tracking is on (1.1: the model is shown what is
// recorded, so it does not record it again under another name).
func (d *DB) knownProfiles(k memory.Known, jobs []int64) (memory.Known, error) {
	return d.knownProfilesContext(context.Background(), k, jobs)
}

func (d *DB) knownProfilesContext(ctx context.Context, k memory.Known, jobs []int64) (memory.Known, error) {
	on, err := d.BodyTrackingContext(ctx)
	if err != nil || !on.Any() {
		return k, err
	}
	q := knownRows{queryWithContext{ctx, d.sql}}
	rows, err := q.bodyProfiles(jobs)
	if err != nil || len(rows) == 0 {
		return k, err
	}
	people, err := q.bodyPeople(jobs)
	if err != nil {
		return k, err
	}
	person := func(id string) string {
		if p, ok := people[id]; ok {
			return p
		}
		return id
	}
	profiles := personProfiles(rows, person)
	for i := range k.Names {
		k.Names[i].Body = profiles[person(k.Names[i].ID)].text()
	}
	return k, nil
}

// BodyTracking reads the two global switches (off until turned on).
func (d *DB) BodyTracking() (body.Toggles, error) {
	return d.BodyTrackingContext(context.Background())
}

func (d *DB) BodyTrackingContext(ctx context.Context) (body.Toggles, error) {
	var t body.Toggles
	var raw string
	err := d.sql.QueryRowContext(ctx, `SELECT value FROM settings WHERE name='body_tracking'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	return t, json.Unmarshal([]byte(raw), &t)
}

// LatestReplyMade reports whether the latest reply of a read scope (its
// last turn with a reply; the request's own input has none yet) has its
// memory made. With no reply in the scope there is nothing to wait for.
func (d *DB) LatestReplyMade(scope []memory.ScopedTurn) (bool, error) {
	made, _, err := d.latestReply(scope)
	return made, err
}

// latestReply is the read scope's latest reply (its last turn with one; the
// request's own input has none yet), whether its memory is made, and its
// source. With no reply in the scope it counts as made.
func (d *DB) latestReply(scope []memory.ScopedTurn) (bool, memory.Source, error) {
	i := latestReplyPlace(scope)
	if i < 0 {
		return true, memory.Source{}, nil
	}
	// the made job's ids only (CurrentJobs reads made memory)
	js, src, err := d.turnJobs(scope[i])
	return len(js) > 0, src, err
}

// latestReplyPlace is the place in a read scope of its last turn with a
// reply, or -1.
func latestReplyPlace(scope []memory.ScopedTurn) int {
	for i := len(scope) - 1; i >= 0; i-- {
		if !scope[i].Off && scope[i].Source.Readable() {
			return i
		}
	}
	return -1
}

// HasGrant reports whether one history turn of a chat is still asked for:
// Grants for a single turn, read by the primary key.
func (d *DB) HasGrant(session string, turn int) (bool, error) {
	return d.HasGrantContext(context.Background(), session, turn)
}

func (d *DB) HasGrantContext(ctx context.Context, session string, turn int) (bool, error) {
	var asked bool
	err := d.sql.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gen_grants WHERE session_key=? AND turn_id=?)`, session, turn).Scan(&asked)
	return asked, err
}

// SetBodyTracking keeps the two global switches for every chat.
func (d *DB) SetBodyTracking(t body.Toggles) error {
	b, _ := json.Marshal(t)
	_, err := d.sql.Exec(`INSERT INTO settings (name,value) VALUES ('body_tracking',?) ON DUPLICATE KEY UPDATE value=VALUES(value)`, string(b))
	d.invalidateKnown() // a read memory shows the profiles only while it is on (knownProfiles)
	return err
}

// saveBodyEvents stores a job's body events with persistent ids; an event
// of an unknown kind or without a person is noted, never stored.
func saveBodyEvents(tx *sql.Tx, j Job, events []memory.BodyEvent, r *resolver) ([]string, error) {
	var notes []string
	for i, e := range events {
		e.Kind = strings.TrimSpace(e.Kind)
		e.Who = r.ref(strings.TrimSpace(e.Who))
		if !bodyKinds[e.Kind] || e.Who == "" {
			notes = append(notes, "body event skipped: kind "+e.Kind+" who "+e.Who)
			continue
		}
		if e.Kind == "profile" {
			p := readProfile(e)
			e.Sex, e.Species, e.Stage = p.sex, p.species, p.stage
		}
		// a constitution or a body load the model does not read is noted,
		// never stored (the body package's tables, 1.8 ④⑧)
		switch e.Kind {
		case "constitution":
			e.Trait, e.Level = strings.ToLower(strings.TrimSpace(e.Trait)), strings.ToLower(strings.TrimSpace(e.Level))
			if !body.ValidConstitution(e.Trait, e.Level) {
				notes = append(notes, "body event skipped: constitution "+e.Trait+" "+e.Level+" who "+e.Who)
				continue
			}
		case "body_load":
			e.Load = strings.ToLower(strings.TrimSpace(e.Load))
			if !body.ValidLoad(e.Load) {
				notes = append(notes, "body event skipped: body_load "+e.Load+" who "+e.Who)
				continue
			}
		}
		e.Partners = r.list(e.Partners)
		if c := strings.TrimSpace(e.Child); c != "" {
			e.Child = r.ref(c)
		}
		if e.Paternity != nil {
			p := *e.Paternity
			p.Candidates, p.Unaware, p.Learns = r.list(p.Candidates), r.list(p.Unaware, true), r.list(p.Learns)
			e.Paternity = &p
		}
		// who knows of the pregnancy itself, as a memory's awareness is kept
		a := r.awareness(memory.Awareness{Knows: e.Knows, Unaware: e.Unaware, HideFrom: e.HideFrom})
		e.Knows, e.Unaware, e.HideFrom = a.Knows, a.Unaware, a.HideFrom
		b, _ := json.Marshal(e)
		res, err := tx.Exec(`INSERT INTO body_events (session_key, job_id, pos, kind, who, detail) VALUES (?,?,?,?,?,?)`, j.Session, j.ID, i, e.Kind, e.Who, string(b))
		if err != nil {
			return notes, err
		}
		if e.Kind == "pregnancy_confirmed" {
			id, err := res.LastInsertId()
			if err != nil {
				return notes, err
			}
			if _, err := tx.Exec(`UPDATE body_events SET episode_id=CONCAT('E-',id) WHERE id=?`, id); err != nil {
				return notes, err
			}
		}
	}
	return notes, nil
}

func init() { schemaV20 = append(schemaV20, bodyTables...) }

// bodyPerson is a person's stored settings: the model's settings and the
// model's own cycle start once chosen.
type bodyPerson struct {
	Spec      body.Spec       `json:"spec"`
	Ref       body.Day        `json:"ref"`
	Intensity *body.Intensity `json:"intensity,omitempty"`
	// Traits are the manual settings (1.8); absent in a row kept before
	Traits *body.Traits `json:"traits,omitempty"`
}

// bodySeed is the chat's model seed, made once (AC1: a random seed per
// chat, never shown).
func (d *DB) bodySeed(chatKey string) (string, error) {
	var seed string
	err := d.sql.QueryRow(`SELECT spec FROM body_settings WHERE session_key=? AND who=''`, chatKey).Scan(&seed)
	if err == nil {
		return seed, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	if _, err := d.sql.Exec(`INSERT IGNORE INTO body_settings (session_key, who, spec) VALUES (?,'',?)`, chatKey, hex.EncodeToString(b)); err != nil {
		return "", err
	}
	err = d.sql.QueryRow(`SELECT spec FROM body_settings WHERE session_key=? AND who=''`, chatKey).Scan(&seed)
	return seed, err
}

// BodySeed is the chat's model seed (made once when none is kept), for the
// draw the screen's reset and edits are read against (1.8 ⑫).
func (d *DB) BodySeed(chatKey string) (string, error) { return d.bodySeed(chatKey) }

// BodyPerson reads a person's settings (the defaults when none are kept).
func (d *DB) BodyPerson(chatKey, who string) (body.Person, error) {
	p := body.Person{Who: who, Spec: body.DefaultSpec()}
	var raw string
	err := d.sql.QueryRow(`SELECT spec FROM body_settings WHERE session_key=? AND who=?`, chatKey, who).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	return readBodyPerson(p, raw)
}

// readBodyPerson is p, the defaults, with the settings a stored row keeps.
func readBodyPerson(p body.Person, raw string) (body.Person, error) {
	v := bodyPerson{Spec: p.Spec}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return p, err
	}
	p.Spec, p.Ref, p.Intensity = v.Spec, v.Ref, v.Intensity
	if v.Traits != nil {
		p.Traits = *v.Traits
	}
	return p, nil
}

// userAliases maps every merged name to the name finally kept, read from
// the user's alias relations like the memory readers (userNameResolver:
// every chat's merges, chains of any length; undoing a merge removes its
// relation).
func (d *DB) userAliases() (map[string]string, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r, err := userNameResolver(tx)
	if err != nil {
		return nil, err
	}
	return r.ids, nil
}

// bodyPersonAs is the settings a person is read with: their own, else
// those kept under a name merged into them (the first by name), with the
// name that owns them.
func (d *DB) bodyPersonAs(chatKey, who string, canon map[string]string) (body.Person, string, error) {
	var n int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM body_settings WHERE session_key=? AND who=?`, chatKey, who).Scan(&n); err != nil {
		return body.Person{}, "", err
	}
	owner := who
	if n == 0 {
		err := d.each(`SELECT who FROM body_settings WHERE session_key=? AND who<>'' ORDER BY who`, []any{chatKey}, func(r *sql.Rows) error {
			var a string
			if err := r.Scan(&a); err != nil {
				return err
			}
			if owner == who && a != who && canon[a] == who {
				owner = a
			}
			return nil
		})
		if err != nil {
			return body.Person{}, "", err
		}
	}
	p, err := d.BodyPerson(chatKey, owner)
	p.Who = who
	return p, owner, err
}

// bodySettingRows are the settings a chat keeps, read at once: the names in
// their stored order and each row as kept (”, the chat's seed, included, as
// a lookup of one name finds it). A name is looked up without trailing
// spaces, as the database compares it.
type bodySettingRows struct {
	whos []string
	spec map[string]string
}

func (d *DB) keptBodySettings(chatKey string) (bodySettingRows, error) {
	s := bodySettingRows{spec: map[string]string{}}
	err := d.each(`SELECT who, spec FROM body_settings WHERE session_key=? ORDER BY who`, []any{chatKey}, func(r *sql.Rows) error {
		var who, raw string
		if err := r.Scan(&who, &raw); err != nil {
			return err
		}
		s.whos = append(s.whos, who)
		s.spec[strings.TrimRight(who, " ")] = raw
		return nil
	})
	return s, err
}

// personAs is bodyPersonAs from the rows already read.
func (s bodySettingRows) personAs(who string, canon map[string]string) (body.Person, string, error) {
	owner := who
	raw, kept := s.spec[strings.TrimRight(who, " ")]
	if !kept {
		for _, a := range s.whos {
			if a != "" && a != who && canon[a] == who {
				owner = a
				raw, kept = s.spec[strings.TrimRight(a, " ")]
				break
			}
		}
	}
	p := body.Person{Who: owner, Spec: body.DefaultSpec()}
	var err error
	if kept {
		p, err = readBodyPerson(p, raw)
	}
	p.Who = who
	return p, owner, err
}

// BodyOwner is the name a person's settings are kept under in a chat's
// read scope: their own, or a name merged into or linked to them (as
// BodyStates reads them), without reading or keeping a state.
// The name is first read as the name kept (1.9 W1-Fix-B, review N-04): a
// save under a merged-away name reaches the settings the screen and delivery
// read, even when that name keeps a row of its own.
func (d *DB) BodyOwner(chatKey string, scope []memory.ScopedTurn, who string) (string, error) {
	jobs, err := d.scopeJobs(scope)
	if err != nil {
		return "", err
	}
	merged, err := d.bodyPeople(jobs)
	if err != nil {
		return "", err
	}
	who = canonicalBodyID(who, merged)
	_, owner, err := d.bodyPersonAs(chatKey, who, merged)
	return owner, err
}

// scopeJobs are the current jobs of a read scope's turns (a turn set off
// left out, an attached past included), in story order.
func (d *DB) scopeJobs(scope []memory.ScopedTurn) ([]int64, error) {
	turns, _, err := d.turnJobsBatch(scope)
	if err != nil {
		return nil, err
	}
	var jobs []int64
	for i, t := range scope {
		if !t.Off {
			jobs = append(jobs, turns[i]...)
		}
	}
	return jobs, nil
}

// scopePersonIDs are the people (names of type person) the jobs record, each
// read as the name kept (merged and linked names joined), in the order first
// recorded, with the set of them (1.9 W1-Fix-B: the people a chat's read
// scope holds now; a reroll, a turn set off or a past detached takes its
// people away).
func (d *DB) scopePersonIDs(jobs []int64, merged map[string]string) ([]string, map[string]bool, error) {
	set := map[string]bool{}
	var ids []string
	if len(jobs) == 0 {
		return ids, set, nil
	}
	var people []int64
	if err := inJobChunks(jobs, func(in string, args []any) error {
		return d.each(`SELECT id,type FROM names WHERE job_id IN `+in+` ORDER BY id`, args, func(r *sql.Rows) error {
			var id int64
			var kind string
			if err := r.Scan(&id, &kind); err != nil {
				return err
			}
			if memory.PersonType(kind) {
				people = append(people, id)
			}
			return nil
		})
	}); err != nil {
		return ids, set, err
	}
	slices.Sort(people) // ORDER BY id over every batch
	for _, id := range people {
		who := "N" + strconv.FormatInt(id, 10)
		if k, ok := merged[who]; ok {
			who = k
		}
		if !set[who] {
			set[who] = true
			ids = append(ids, who)
		}
	}
	return ids, set, nil
}

func canonicalBodyID(id string, merged map[string]string) string {
	id = strings.TrimSpace(id)
	if k, ok := merged[id]; ok {
		return k
	}
	return id
}

// BodyPersonInScope reports whether the current turns name who as a person
// or in a body event, including a child named by a birth or naming event.
func (d *DB) BodyPersonInScope(_ string, scope []memory.ScopedTurn, who string) (bool, error) {
	jobs, err := d.scopeJobs(scope)
	if err != nil {
		return false, err
	}
	merged, err := d.bodyPeople(jobs)
	if err != nil {
		return false, err
	}
	who = canonicalBodyID(who, merged)
	if who == "" {
		return false, nil
	}
	people, err := d.bodyPeopleInScope(jobs, merged)
	return people[who], err
}

// bodyPeopleInScope is the shared eligibility check for enabling and applying
// manual tracking. Only turn jobs can establish eligibility.
func (d *DB) bodyPeopleInScope(jobs []int64, merged map[string]string) (map[string]bool, error) {
	_, people, err := d.scopePersonIDs(jobs, merged)
	if err != nil || len(jobs) == 0 {
		return people, err
	}
	err = inJobChunks(jobs, func(in string, args []any) error {
		return d.each(`SELECT who, kind, detail FROM body_events WHERE job_id IN `+in, args, func(r *sql.Rows) error {
			var who, kind, detail string
			if err := r.Scan(&who, &kind, &detail); err != nil {
				return err
			}
			if who = canonicalBodyID(who, merged); who != "" {
				people[who] = true
			}
			if kind == "pregnancy_ended" || kind == "child_named" {
				var e memory.BodyEvent
				if json.Unmarshal([]byte(detail), &e) == nil {
					if child := canonicalBodyID(e.Child, merged); child != "" {
						people[child] = true
					}
				}
			}
			return nil
		})
	})
	return people, err
}

// BodySettings is the settings a person of the chat is read with, merged
// names followed (the body screen shows what the state is computed with).
func (d *DB) BodySettings(chatKey, who string) (body.Person, error) {
	canon, err := d.userAliases()
	if err != nil {
		return body.Person{}, err
	}
	p, _, err := d.bodyPersonAs(chatKey, who, canon)
	return p, err
}

// TraitsGiven reports traits given rather than omitted: a value, or the pins
// given (an empty non-nil list clears the last pin, 1.8).
func TraitsGiven(t body.Traits) bool {
	return !t.IsZero() || t.Pinned != nil
}

// SetBodyPerson keeps a person's settings; the model start chosen before
// is kept unless ref is given, the intensity unless one is given, and the
// traits unless given (TraitsGiven; 1.8: a trait is reset by giving "auto"
// or another value, a pin by giving the pins without it, the last pin by
// giving no pins).
func (d *DB) SetBodyPerson(chatKey string, p body.Person) error {
	if !p.Ref.Known() || p.Intensity == nil || !TraitsGiven(p.Traits) {
		// the model start chosen, the intensity drawn and the traits set are
		// kept, ones kept under a merged name too
		old, err := d.BodySettings(chatKey, p.Who)
		if err != nil {
			return err
		}
		if !p.Ref.Known() {
			p.Ref = old.Ref
		}
		if p.Intensity == nil {
			p.Intensity = old.Intensity
		}
		if !TraitsGiven(p.Traits) {
			p.Traits = old.Traits
		}
	}
	v := bodyPerson{Spec: p.Spec, Ref: p.Ref, Intensity: p.Intensity}
	if !p.Traits.IsZero() {
		t := p.Traits
		v.Traits = &t
	}
	b, _ := json.Marshal(v)
	_, err := d.sql.Exec(`INSERT INTO body_settings (session_key, who, spec) VALUES (?,?,?) ON DUPLICATE KEY UPDATE spec=VALUES(spec)`, chatKey, p.Who, string(b))
	return err
}

// SetBodyAutomatic keeps only the automatic fields of a person's settings
// (M-92): the model start chosen now (ref, when known) and the intensity
// drawn (drawn, when none is kept yet). The row is read and written in one
// transaction as it is now, so the cycle settings, traits and an intensity
// a manual edit saved while the settings screen was open are never
// overwritten by what this read began with. base (its Who the name that
// owns the settings) is written whole only when no row is kept.
func (d *DB) SetBodyAutomatic(chatKey string, base body.Person, ref body.Day, drawn *body.Intensity) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	v := bodyPerson{Spec: base.Spec, Ref: base.Ref, Intensity: base.Intensity}
	if !base.Traits.IsZero() {
		t := base.Traits
		v.Traits = &t
	}
	var raw string
	err = tx.QueryRow(`SELECT spec FROM body_settings WHERE session_key=? AND who=? FOR UPDATE`, chatKey, base.Who).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	default:
		kept := bodyPerson{Spec: body.DefaultSpec()}
		if err := json.Unmarshal([]byte(raw), &kept); err != nil {
			return err
		}
		v = kept
	}
	if ref.Known() {
		v.Ref = ref
	}
	if drawn != nil && (v.Intensity == nil || v.Intensity.Recovery == 0) {
		v.Intensity = drawn
	}
	b, _ := json.Marshal(v)
	if _, err := tx.Exec(`INSERT INTO body_settings (session_key, who, spec) VALUES (?,?,?) ON DUPLICATE KEY UPDATE spec=VALUES(spec)`, chatKey, base.Who, string(b)); err != nil {
		return err
	}
	return tx.Commit()
}

// manualTracking are the names a chat keeps settings with tracking on under
// (the screen's choice, 1.9), sorted; a row with tracking empty, auto or off
// adds no one.
func (d *DB) manualTracking(chatKey string) ([]string, error) {
	var out []string
	err := d.each(`SELECT who, spec FROM body_settings WHERE session_key=? AND who<>'' ORDER BY who`, []any{chatKey}, func(r *sql.Rows) error {
		var who, raw string
		if err := r.Scan(&who, &raw); err != nil {
			return err
		}
		var v bodyPerson
		if json.Unmarshal([]byte(raw), &v) == nil && v.Traits != nil && v.Traits.Tracking == "on" {
			out = append(out, who)
		}
		return nil
	})
	return out, err
}

// BodyCandidate is a person of the chat the body screen can add to tracking.
type BodyCandidate struct {
	Who  string `json:"who"`
	Name string `json:"name"`
}

// UntrackedBodyPeople are the people (names of type person) the current jobs
// of a chat's read scope record, read as the name kept (merged and linked
// names joined, as BodyStates reads them), except those listed (the people
// the body screen shows), in the order first recorded (1.9: a person the
// critic gave no body fact or profile can be added by hand). A person whose
// latest profile states a child is not offered (1.9 W1-Fix-B, review N3 /
// N-05): adding her would turn her tracking on in one click.
func (d *DB) UntrackedBodyPeople(chatKey string, scope []memory.ScopedTurn, listed []string) ([]BodyCandidate, error) {
	out := []BodyCandidate{}
	jobs, err := d.scopeJobs(scope)
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return out, nil
	}
	merged, err := d.bodyPeople(jobs)
	if err != nil {
		return nil, err
	}
	canon := func(id string) string {
		if k, ok := merged[id]; ok {
			return k
		}
		return id
	}
	seen := map[string]bool{}
	for _, id := range listed {
		seen[canon(id)] = true
	}
	rows, err := d.bodyProfiles(jobs)
	if err != nil {
		return nil, err
	}
	profile := personProfiles(rows, canon)
	all, _, err := d.scopePersonIDs(jobs, merged)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, who := range all {
		if !seen[who] && profile[who].stage != "child" {
			ids = append(ids, who)
		}
	}
	names, err := d.NamesByID(ids)
	if err != nil {
		return nil, err
	}
	for _, who := range ids {
		n := names[who]
		if n == "" {
			n = who
		}
		out = append(out, BodyCandidate{who, n})
	}
	return out, nil
}

// BodyStates reads the body of every person with a body event in a chat's
// read scope (its turns' current jobs, an attached past included, and the
// events the user recorded), and of every person the screen turned tracking
// on for (1.9: with no fact of her own too), on the story's latest known day. Each event's
// day is on the stored days (body.EventDay: its turn's day, a calendar date
// or days before or after it); a result frozen on a day read the old way
// keeps that day. A model start chosen and pregnancy results
// computed here are kept, so later reads give the same story.
func (d *DB) BodyStates(chatKey string, scope []memory.ScopedTurn) ([]body.State, error) {
	return d.bodyStates(chatKey, scope, false)
}

// BodyScreenStates are BodyStates for the body screen (1.8 S6 #1): a person
// not tracked as a child with no fact of her own, and a child born in the
// story with no row of her own, are listed too (excluded, her settings
// read, nothing drawn or kept), so the screen can turn her tracking on or
// back. Delivery reads BodyStates, which leaves them out.
func (d *DB) BodyScreenStates(chatKey string, scope []memory.ScopedTurn) ([]body.State, error) {
	return d.bodyStates(chatKey, scope, true)
}

func (d *DB) bodyStates(chatKey string, scope []memory.ScopedTurn, includeExcluded bool) ([]body.State, error) {
	on, err := d.BodyTracking()
	if err != nil || !on.Any() {
		return nil, err
	}
	scopeDates := map[int64]string{}
	var jobs []int64
	var first int64
	started := false
	// the chat turn (1-based, among the turns read) each job is of: a
	// person's first turn is counted from her own first record, never from
	// the chat's first turn (1.10; read for a newborn's namesake)
	jobTurn := map[int64]int{}
	// the scope place of each job: the scene clock reads the made turns'
	// dates by place, as delivery does (1.11)
	jobPlace := map[int64]int{}
	turnNow := 0
	turnJobs, turnSources, err := d.turnJobsBatch(scope)
	if err != nil {
		return nil, err
	}
	for i, t := range scope {
		if t.Off {
			continue
		}
		turnNow++
		js, src := turnJobs[i], turnSources[i]
		if !started && len(js) > 0 {
			first = js[0]
		}
		started = true
		for _, j := range js {
			scopeDates[j] = memory.DateText(src.Dates)
			jobs = append(jobs, j)
			jobTurn[j] = turnNow
			jobPlace[j] = i
		}
	}
	// the latest reply, as latestReply reads it, from the same lookup
	made, latest := true, memory.Source{}
	if i := latestReplyPlace(scope); i >= 0 {
		made, latest = len(turnJobs[i]) > 0, turnSources[i]
	}
	pending := !made
	var dates map[int64]string
	now := body.Day{}
	if len(jobs) > 0 {
		if _, dates, err = d.jobDates(jobs, nil, scopeDates, first); err != nil {
			return nil, err
		}
		for _, j := range jobs {
			if day := turnSceneDay(dates[j]); day.Known() { // the one scene clock (M-41)
				now = day
			}
		}
	}
	// The scene's day is delivery's scene clock (1.11): the user's
	// unanswered turn naming its day in its header or OOC note, else a
	// pending reply's date variable or date header, else the latest made
	// day. A date a turn only mentions (a flashback, a quotation, prose) no
	// longer moves it. An earlier day never rewinds the day already reached,
	// and a calendar date in a chat counted in Days is read with the turn
	// once its memory is made.
	madeDates := make(map[int]string, len(jobPlace))
	for j, p := range jobPlace {
		madeDates[p] = dates[j]
	}
	if pending {
		// a chat counted in Days: the reply not made yet gives its Day as before
		if day := body.DayOf(memory.DateText(latest.Dates)); day.Known() && day.Axis != "calendar" && (!now.Known() || (day.Same(now) && day.N >= now.N)) {
			now = day
		}
	}
	if clock := sceneClockFromJobs(scope, 0, madeDates); !clock.day.IsZero() {
		if day := body.DayOf(memory.DayText(clock.day)); day.Known() && (!now.Known() || (day.Same(now) && day.N >= now.N)) {
			now = day
		}
	}
	type row struct {
		rec     body.Record
		who     string
		job     int64
		profile *bodyProfile // a profile: no body event, the person's sex and species
		// side: a constitution or a body load (1.8 ④⑧), no body event: read
		// into the person's observations only, never a fact, never tracking
		side               bool
		trait, level, load string
	}
	var rows []row
	// story order: the turns' order in the read scope (job ids are not:
	// a remade turn or an attached past gets later ids); an awareness row is
	// dated by its job's place (1.7), a fact recorded here by none (0)
	place := map[int64]int{}
	for i, j := range jobs {
		place[j] = i
	}
	turnOf := func(job int64) int {
		if p, ok := place[job]; ok && job != 0 {
			return p + 1
		}
		return 0
	}
	// a row of another chat (an attached past) is read, never written: its
	// results are that chat's to keep
	foreign := map[int64]bool{}
	read := func(q string, args []any, dayOf func(job int64, dayText string) body.Day) error {
		return d.each(q, args, func(r *sql.Rows) error {
			var id, job int64
			var session, detail, dayText string
			var result sql.NullString
			if err := r.Scan(&id, &session, &job, &detail, &dayText, &result); err != nil {
				return err
			}
			if session != chatKey {
				foreign[id] = true
			}
			var e memory.BodyEvent
			if err := json.Unmarshal([]byte(detail), &e); err != nil {
				return err
			}
			rec := body.Record{ID: id, User: job == 0, Kind: e.Kind, When: e.When, Scope: e.Scope, Visibility: e.Visibility, Q: e.Q, Partners: e.Partners}
			if x := e.Exposure; x != nil {
				rec.Exposure = body.ExposureInput{Classification: x.Classification, Compatibility: x.Compatibility, Contraception: x.Contraception, Method: x.Method}
			}
			if p := e.Paternity; p != nil {
				rec.Paternity, rec.Candidates, rec.Unaware, rec.Learns = p.Status, p.Candidates, p.Unaware, p.Learns
			}
			rec.Outcome, rec.Child = e.Outcome, e.Child
			rec.Aware = eventAwareness(e, turnOf(job))
			// the critic's time is read against the turn's stored day; a
			// fact recorded here is on its own day
			rec.Day = body.EventDay(e.When, dayOf(job, dayText))
			if result.Valid {
				var x body.Exposure
				if json.Unmarshal([]byte(result.String), &x) == nil {
					rec.Result = &x
					// a result frozen on the day the event was read on before
					// (a story's "day N" as given) keeps that day: a kept
					// result is never moved or drawn again
					if was := body.DayOf(e.When); was.Same(rec.Day) && was.N == x.ExposureDay {
						rec.Day = was
					}
				}
			}
			x := row{rec: rec, who: e.Who, job: job, side: e.Kind == "constitution" || e.Kind == "body_load", trait: e.Trait, level: e.Level, load: e.Load}
			if e.Kind == "profile" {
				if !profileNow(e) {
					return nil // a planned, hypothetical or later profile is not the body now
				}
				p := readProfile(e)
				x.profile = &p
			}
			rows = append(rows, x)
			return nil
		})
	}
	if len(jobs) > 0 {
		// a job's rows are read by one statement, in pos order; the story
		// order of the jobs is restored below
		if err := inJobChunks(jobs, func(in string, args []any) error {
			return read(`SELECT id, session_key, job_id, detail, day_text, result FROM body_events WHERE job_id IN `+in+` ORDER BY job_id, pos`, args,
				func(job int64, _ string) body.Day { return turnSceneDay(dates[job]) })
		}); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(rows, func(a, b int) bool { return place[rows[a].job] < place[rows[b].job] })
	// merged names (the user's alias relations, as the memory readers read
	// them, an attached past's included): a person, a partner and a parent
	// candidate are read as the name kept, so one person's facts are one
	// state (1.1); undoing a merge reads them apart again
	// one person under several names is one body (1.1; AC1 kept a card per
	// id): the identity relations the turns in the read scope record
	// (alias, true name, disguise; a reroll or an edit takes its turn's
	// away), with the user's merges, join names into one person. Read
	// before the pregnancy awareness, so a memory about her merged name is hers.
	merged, err := d.bodyPeople(jobs)
	if err != nil {
		return nil, err
	}
	canon := func(id string) string {
		return canonicalBodyID(id, merged)
	}
	// a pregnancy confirmed in a turn also takes the awareness the turns
	// record on that turn's memories of the pregnancy (1.7 RP2: the critic
	// may write who knows on the memory, not the body event; a later turn's
	// knows on the same memory tells it)
	if err := d.pregnancyAwareness(jobs, turnOf, canon, func(job int64, who string, add []body.Aware) {
		for i := range rows {
			if rows[i].job == job && rows[i].rec.Kind == "pregnancy_confirmed" && rows[i].profile == nil && (who == "" || canon(rows[i].who) == who) {
				rows[i].rec.Aware = addAware(rows[i].rec.Aware, add)
			}
		}
	}); err != nil {
		return nil, err
	}
	turnRows := len(rows)
	if err := read(`SELECT id, session_key, job_id, detail, day_text, result FROM body_events WHERE session_key=? AND job_id=0 ORDER BY id`, []any{chatKey},
		func(_ int64, dayText string) body.Day { return body.DayOf(dayText) }); err != nil {
		return nil, err
	}
	// a fact recorded here goes where its day falls among the turns' facts
	// (after the last one on or before it; at the end when not comparable);
	// a constitution, a body load or a profile is no fact and places none
	recorded := append([]row(nil), rows[turnRows:]...)
	rows = rows[:turnRows]
	for _, u := range recorded {
		at := len(rows)
		for i, r := range rows {
			if !r.side && r.profile == nil && r.rec.Day.Same(u.rec.Day) && r.rec.Day.N > u.rec.Day.N {
				at = i
				break
			}
		}
		rows = append(rows[:at], append([]row{u}, rows[at:]...)...)
	}
	// the people the user turned tracking on for (1.9): tracked with no fact
	// or profile of their own
	manual, err := d.manualTracking(chatKey)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 && len(manual) == 0 {
		return nil, nil
	}
	seed, err := d.bodySeed(chatKey)
	if err != nil {
		return nil, err
	}
	// everyone's settings, read once: nothing of this read is kept before
	// the last of them is resolved (SetBodyAutomatic reads the row again)
	settings, err := d.keptBodySettings(chatKey)
	if err != nil {
		return nil, err
	}
	canonList := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			if c := canon(id); !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
		return out
	}
	var profiles []profileRow
	for _, r := range rows {
		if r.profile != nil {
			profiles = append(profiles, profileRow{r.who, *r.profile})
		}
	}
	profile := personProfiles(profiles, canon)
	for i := range rows {
		rows[i].who = canon(rows[i].who)
		rows[i].rec.Partners = canonList(rows[i].rec.Partners)
		rows[i].rec.Candidates = canonList(rows[i].rec.Candidates)
		rows[i].rec.Unaware = canonList(rows[i].rec.Unaware)
		rows[i].rec.Learns = canonList(rows[i].rec.Learns)
		if aw := rows[i].rec.Aware; len(aw) > 0 {
			joined := make([]body.Aware, len(aw))
			for k, a := range aw {
				a.Who = canon(a.Who)
				joined[k] = a
			}
			rows[i].rec.Aware = addAware(nil, joined)
		}
		if rows[i].rec.Child != "" {
			rows[i].rec.Child = canon(rows[i].rec.Child)
		}
	}
	// within a turn, a person's name or learning written just before her
	// birth or pregnancy confirmation is read after it: the birth or the
	// pregnancy it is about is in place whatever order the critic wrote them
	// in. It moves past that one record of hers only, never past another of
	// her events (a loss after it ends the pregnancy it was about); other
	// people's records keep their places. A person is her merged names: read
	// after the names are joined.
	for i := 0; i < len(rows); {
		j := i
		for j < len(rows) && rows[j].job == rows[i].job {
			j++
		}
		byWho := map[string][]int{} // each person's places in the turn
		for k := i; k < j; k++ {
			byWho[rows[k].who] = append(byWho[rows[k].who], k)
		}
		for _, at := range byWho {
			var order, wait []row
			for _, k := range at {
				switch r := rows[k].rec; {
				case rows[k].profile != nil || rows[k].side:
					order = append(order, rows[k]) // no body event: passed over
				case r.Kind == "child_named" || r.Kind == "paternity_learned":
					wait = append(wait, rows[k])
				case r.Kind == "pregnancy_confirmed" || (r.Kind == "pregnancy_ended" && r.Outcome == "birth"):
					order = append(append(order, rows[k]), wait...)
					wait = nil
				default:
					order = append(append(order, wait...), rows[k])
					wait = nil
				}
			}
			order = append(order, wait...)
			for n, k := range at {
				rows[k] = order[n]
			}
		}
		i = j
	}
	// a person is tracked with a body event, or as a woman by her latest
	// profile (1.1, AC1: every woman, any species, with no event); repeated
	// profiles are one person's, each value the last in story order gives
	// holds
	var order []string
	byWho := map[string][]body.Record{}
	tracked := map[string]bool{}
	// the story's constitution and body load observations of each person
	// (1.8 ④⑧): of the story now and reached, the latest level of a trait
	// in story order; read only, never a fact, never tracking her
	obs := map[string]map[string]string{}
	obsTurn := map[string]map[string]int{} // the turn of each (the screen's source, 1.8 ⑫)
	loads := map[string][]body.Load{}
	// the chat turn of each person's first row in the read scope (a profile,
	// an observation or a fact; a fact recorded here has no turn), 1.10
	firstTurn := map[string]int{}
	for _, r := range rows {
		if at := jobTurn[r.job]; r.job != 0 && at > 0 && (firstTurn[r.who] == 0 || at < firstTurn[r.who]) {
			firstTurn[r.who] = at
		}
	}
	for _, r := range rows {
		if r.side {
			if strings.TrimSpace(r.rec.Scope) != "" || (r.rec.Day.Known() && r.rec.Day.Same(now) && r.rec.Day.N > now.N) {
				continue
			}
			switch {
			case r.rec.Kind == "constitution" && body.ValidConstitution(r.trait, r.level):
				if obs[r.who] == nil {
					obs[r.who], obsTurn[r.who] = map[string]string{}, map[string]int{}
				}
				obs[r.who][r.trait], obsTurn[r.who][r.trait] = r.level, turnOf(r.job)
			case r.rec.Kind == "body_load" && body.ValidLoad(r.load):
				loads[r.who] = append(loads[r.who], body.Load{Day: r.rec.Day, Kind: r.load})
			}
			continue
		}
		if _, ok := byWho[r.who]; !ok {
			order = append(order, r.who)
			byWho[r.who] = nil
		}
		if r.profile != nil {
			continue
		}
		tracked[r.who] = true
		byWho[r.who] = append(byWho[r.who], r.rec)
	}
	// a person added on the screen (tracking on, 1.9) is a candidate though
	// the story records nothing of her body yet, while she is a person of the
	// read scope now (1.9 W1-Fix-B, review B-04): a reroll, a turn set off or
	// a past detached takes her away; her settings are kept, so the scope
	// holding her again restores her. A child born in the scope counts too.
	added := map[string]bool{}
	var present map[string]bool
	if len(manual) > 0 {
		if present, err = d.bodyPeopleInScope(jobs, merged); err != nil {
			return nil, err
		}
	}
	for _, who := range manual {
		who = canon(who)
		if !present[who] {
			continue
		}
		added[who] = true
		if _, ok := byWho[who]; !ok {
			order = append(order, who)
			byWho[who] = nil
		}
	}
	// two phases (1.8 ⑤): every candidate is first read on her observed
	// facts only (no cycle, no pregnancy model, nothing drawn or kept); only
	// then, with the children known, are the people tracked modeled and
	// kept: a child is never modeled and her model start, intensity and
	// results are never written
	type assessed struct {
		who, owner string
		p          body.Person // as kept: the intensity not drawn yet
		st         body.State  // her observed facts only
	}
	var cands []assessed
	for _, who := range order {
		if !tracked[who] && profile[who].sex != "female" && !added[who] {
			continue
		}
		// settings kept under a merged-away name serve the name kept when it
		// has none of its own; a model start chosen is kept with them
		p, owner, err := settings.personAs(who, merged)
		if err != nil {
			return nil, err
		}
		if !tracked[who] && profile[who].sex != "female" && p.Traits.Tracking != "on" {
			continue // added only by a merged name's row her own settings turn off
		}
		facts := p
		facts.Ref, facts.Intensity = body.Day{}, nil
		st, _, _ := assessBody(body.Toggles{}, seed, facts, byWho[who], now)
		cands = append(cands, assessed{who, owner, p, st})
	}
	// the children born in the story now (current scope, reached, named
	// later included; names joined), dated or not (D2: no age unblocks them)
	born := map[string]bool{}
	for _, c := range cands {
		for _, b := range c.st.Births {
			if b.Child != "" {
				born[b.Child] = true
			}
		}
	}
	// a person the critic kept apart from a born child though she is the
	// child by name and time (1.10, S4-P10: "하늬" named before the birth of
	// "백하늬") is that child: excluded as a born child is (read only when
	// the story records a birth: bodyNewbornNamesakes reads nothing else)
	{
		var evs []bodyTurnEvent
		for _, r := range rows {
			if r.side || r.profile != nil || strings.TrimSpace(r.rec.Scope) != "" ||
				(r.rec.Day.Same(now) && r.rec.Day.N > now.N) {
				continue
			}
			evs = append(evs, bodyTurnEvent{who: r.who, kind: r.rec.Kind, outcome: r.rec.Outcome, child: r.rec.Child, turn: jobTurn[r.job], day: r.rec.Day})
		}
		stage, trackingOn := map[string]string{}, map[string]bool{}
		var candidates []string
		for _, c := range cands {
			if born[c.who] {
				continue
			}
			candidates = append(candidates, c.who)
			stage[c.who] = profile[c.who].stage
			trackingOn[c.who] = c.p.Traits.Tracking == "on"
		}
		if len(candidates) > 0 {
			namesakes, err := d.bodyNewbornNamesakes(jobs, jobTurn, canon, evs, firstTurn, stage, trackingOn, candidates)
			if err != nil {
				return nil, err
			}
			for who := range namesakes {
				born[who] = true
			}
		}
	}
	if includeExcluded {
		// the screen: a child born with no row of her own is listed too
		listed := map[string]bool{}
		for _, c := range cands {
			listed[c.who] = true
		}
		var kids []string
		for who := range born {
			if !listed[who] {
				kids = append(kids, who)
			}
		}
		sort.Strings(kids)
		for _, who := range kids {
			p, owner, err := settings.personAs(who, merged)
			if err != nil {
				return nil, err
			}
			facts := p
			facts.Ref, facts.Intensity = body.Day{}, nil
			st, _, _ := assessBody(body.Toggles{}, seed, facts, nil, now)
			cands = append(cands, assessed{who, owner, p, st})
		}
	}
	var out []body.State
	for _, c := range cands {
		who, owner, p := c.who, c.owner, c.p
		if childNow(p.Traits.Tracking, profile[who].stage, born[who], byWho[who], now) {
			if !tracked[who] && !includeExcluded {
				continue // no fact of her own: no state at all (delivery)
			}
			// her observed facts only (the first phase's read): no cycle, no
			// pregnancy model, no tendency; a model start kept before (1.7) is
			// left as kept and not read (A4), nothing is drawn or kept
			st := c.st
			st.Tendency, st.Excluded = nil, true
			st.Owner, st.Species, st.Joined = owner, profile[who].species, joinedOf(merged, who)
			st.Pending = pending
			readP := p
			readP.Observed = obs[who]
			r := body.Read(seed, owner, readP, obsTurn[who])
			st.Read = &r
			out = append(out, st)
			continue
		}
		// a person's intensity is drawn once from the chat's seed
		// (random) and kept with the settings that own it
		drawn := p.Intensity == nil || p.Intensity.Recovery == 0
		p = withIntensity(p, seed, owner)
		// read with the story's observations (1.8 D4: a pin, else the
		// story, else the draw of the owner's settings); the settings kept
		// are p, never written with what the story observed
		readP := p
		readP.Observed, readP.Loads = obs[who], loads[who]
		// the screen shows what is read and delivered (1.8 ⑫ T12)
		reading := body.Read(seed, owner, readP, obsTurn[who])
		eff := body.EffectiveIntensity(seed, owner, readP)
		readP.Intensity = &eff
		st, ref, frozen := assessBody(on, seed, readP, byWho[who], now)
		st.Owner, st.Species, st.Joined = owner, profile[who].species, joinedOf(merged, who)
		st.Read = &reading
		if ref.Known() || drawn {
			// only the automatic fields are written, on the row as it is
			// now: a manual edit saved meanwhile is kept (M-92)
			kept := p
			kept.Who = owner
			var intensity *body.Intensity
			if drawn {
				intensity = p.Intensity
			}
			if err := d.SetBodyAutomatic(chatKey, kept, ref, intensity); err != nil {
				return nil, err
			}
		}
		for id, x := range frozen {
			if foreign[id] {
				continue
			}
			b, _ := json.Marshal(x)
			// a result kept once is kept; one kept without a draw by a rule
			// that no longer holds (body.Redrawn) is replaced by what it is
			// read as now
			if _, err := d.sql.Exec(`UPDATE body_events SET result=? WHERE id=? AND (result IS NULL OR JSON_VALUE(result,'$.reason') IN (`+redrawnIn+`))`, string(b), id); err != nil {
				return nil, err
			}
		}
		st.Pending = pending
		// nothing of her body observed yet (no body fact, constitution or
		// load of the story) and not tracked on the screen: delivery holds
		// back her calculated cycle and tendency however long she has been
		// in the story (1.11 PRECODE #12: from the second turn on, 1.10 sent
		// "period now" and cramps of casual women the story never showed);
		// the screen reads her whole. Tracking on is the screen's own
		// setting only: the model start and intensity kept above are not.
		// only a fact the story has reached now lifts it (M-90): a flashback,
		// a plan or a hypothesis, or a fact dated after now, does not
		reached := slices.ContainsFunc(byWho[who], func(r body.Record) bool {
			return strings.TrimSpace(r.Scope) == "" && (!r.Day.Same(now) || r.Day.N <= now.N)
		})
		st.FirstEncounter = !includeExcluded && !added[who] && p.Traits.Tracking != "on" &&
			!reached && len(obs[who]) == 0 && len(loads[who]) == 0
		out = append(out, st)
	}
	return out, nil
}

// redrawnIn is body.Redrawn as an SQL list of quoted reasons, sorted: a
// result kept with one of them is replaced by what it is read as now (1.8
// adds infertility_trait_or_observed and postpartum_cycle_paused). The
// reasons are the package's own constants, never user text.
var redrawnIn = func() string {
	var rs []string
	for r := range body.Redrawn {
		rs = append(rs, "'"+r+"'")
	}
	slices.Sort(rs)
	return strings.Join(rs, ",")
}()

// assessBody is body.Assess, the one BodyStates reads with (a test records
// which people are modeled).
var assessBody = body.Assess

// withIntensity is p with its intensity drawn from the chat's seed when none
// is kept (or one kept before the recovery speed: only it is drawn,
// 1.1.0-test.6); nothing is kept here.
func withIntensity(p body.Person, seed, owner string) body.Person {
	if p.Intensity != nil && p.Intensity.Recovery != 0 {
		return p
	}
	in := body.DrawIntensity(seed, owner)
	if p.Intensity != nil {
		kept := *p.Intensity
		kept.Recovery = in.Recovery
		in = kept
	}
	p.Intensity = &in
	return p
}

// joinedOf are the other names read as who, sorted.
func joinedOf(merged map[string]string, who string) []string {
	var out []string
	for id, k := range merged {
		if k == who && id != who {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// childNow reports a person not tracked as a child (1.8 ⑤): the screen's
// tracking decides when set (off: never tracked; on: always); else a
// profile's stage child excludes her whatever she shows (A2), adult tracks
// her; else a child born in the story is excluded until her own period
// start or pregnancy confirmation of the story now is reached. No number
// of days unblocks her (D2).
func childNow(tracking, stage string, born bool, recs []body.Record, now body.Day) bool {
	switch {
	case tracking == "off":
		return true
	case tracking == "on":
		return false
	case stage == "child":
		return true
	case stage == "adult" || !born:
		return false
	}
	for _, r := range recs {
		if (r.Kind == "period_start" || r.Kind == "pregnancy_confirmed") && r.Scope == "" && (!r.Day.Same(now) || r.Day.N <= now.N) {
			return false
		}
	}
	return true
}

// bodyTurnEvent is a story body event of the read scope (no profile, no
// constitution or body load, no recollection), as a birth's span is read
// from: its person and child (canonical ids), kind and outcome, and its turn
// (1-based among the turns read, off turns skipped; 0: a fact recorded here).
type bodyTurnEvent struct {
	who, kind, outcome, child string
	turn                      int
	day                       body.Day
}

// bodyBirthSpan is one birth of the story: the child, her mother, the turn
// of the birth and the first pregnancy confirmation since the previous
// pregnancy ended, falling back to the latest exposure in that interval.
type bodyBirthSpan struct {
	child, mother            string
	birthTurn, pregnancyTurn int
}

// ownReproKinds are the events that show a person's own reproductive body:
// a person with one is never read as a newborn (1.10).
var ownReproKinds = map[string]bool{"period_start": true, "pregnancy_confirmed": true, "conception_exposure": true,
	"pregnancy_ended": true, "recovery_started": true, "recovery_ended": true}

// bodyBirthSpans finds named births with known turns. A later naming can
// claim an unnamed birth once, preferring the named birth day when known.
func bodyBirthSpans(evs []bodyTurnEvent) []bodyBirthSpan {
	type key struct{ mother, child string }
	named := map[key]bool{}
	var births []bodyTurnEvent
	for _, e := range evs {
		if e.kind == "pregnancy_ended" && e.outcome == "birth" && e.who != "" && e.child != e.who {
			births = append(births, e)
			if e.child != "" {
				named[key{e.who, e.child}] = true
			}
		}
	}
	sort.SliceStable(births, func(i, j int) bool { return births[i].turn < births[j].turn })
	unnamed := map[string][]int{} // a mother's births without a child, in births' order
	for i, b := range births {
		if b.child == "" {
			unnamed[b.who] = append(unnamed[b.who], i)
		}
	}
	for _, e := range evs {
		k := key{e.who, e.child}
		if e.kind != "child_named" || e.child == "" || e.child == e.who || named[k] {
			continue
		}
		target := -1
		for _, i := range unnamed[e.who] {
			b := births[i]
			if b.child != "" || (e.turn > 0 && (b.turn == 0 || b.turn > e.turn)) {
				continue // named by an earlier child_named, or a birth after it
			}
			if e.day.Known() && b.day == e.day {
				target = i
				break
			}
			if !b.day.Same(e.day) || b.day.N <= e.day.N {
				target = i
			}
		}
		if target >= 0 {
			births[target].child = e.child
			named[k] = true
		}
	}
	// the known turns, ascending, of what each mother's spans are read from;
	// an event with no turn is in no interval
	type motherTurns struct{ ends, confirms, exposures []int }
	history := map[string]*motherTurns{}
	for _, b := range births {
		if history[b.who] == nil {
			history[b.who] = &motherTurns{}
		}
	}
	for _, e := range evs {
		h := history[e.who]
		if h == nil || e.turn <= 0 {
			continue
		}
		switch e.kind {
		case "pregnancy_ended":
			h.ends = append(h.ends, e.turn)
		case "pregnancy_confirmed":
			h.confirms = append(h.confirms, e.turn)
		case "conception_exposure":
			h.exposures = append(h.exposures, e.turn)
		}
	}
	for _, h := range history {
		slices.Sort(h.ends)
		slices.Sort(h.confirms)
		slices.Sort(h.exposures)
	}
	var out []bodyBirthSpan
	emitted := map[key]bool{}
	for _, b := range births {
		k := key{b.who, b.child}
		birth := b.turn
		if b.child == "" || birth <= 0 || emitted[k] {
			continue
		}
		emitted[k] = true
		h := history[k.mother]
		prevEnd := 0 // the last pregnancy ended before the birth's turn
		if i, _ := slices.BinarySearch(h.ends, birth); i > 0 {
			prevEnd = h.ends[i-1]
		}
		// in (prevEnd, birth]: the earliest confirmation, else the latest
		// exposure, else none (0)
		pregnancy := 0
		if i, _ := slices.BinarySearch(h.confirms, prevEnd+1); i < len(h.confirms) && h.confirms[i] <= birth {
			pregnancy = h.confirms[i]
		} else if i, _ := slices.BinarySearch(h.exposures, birth+1); i > 0 && h.exposures[i-1] > prevEnd {
			pregnancy = h.exposures[i-1]
		}
		out = append(out, bodyBirthSpan{child: k.child, mother: k.mother, birthTurn: birth, pregnancyTurn: pregnancy})
	}
	return out
}

// bodyNamesakeFacts are what newbornNamesakes reads of each person
// (canonical ids): her name, the first turn she appears on (0: unknown),
// her latest profile stage, whether she has an event of her own
// reproductive body, and whether the screen turned her tracking on.
type bodyNamesakeFacts struct {
	names      map[string]string
	firstTurn  map[string]int
	stage      map[string]string
	repro      map[string]bool
	trackingOn map[string]bool
}

// newbornNamesakes are the people read as a child born in the story though
// the critic kept her apart from the birth's child (1.10, RP v3 S4-P10: the
// unborn daughter named "하늬" during the pregnancy, then born as "백하늬"
// under another id): her name g (2 runes or more) is the child's name after
// a 1-2 rune surname, she first appears once the mother's pregnancy is
// recorded (else at the birth) or later, her profile is not an adult's, she
// has no reproductive event of her own and the screen has not turned her
// tracking on. A person of the story before the pregnancy, with an unknown
// first turn, or with another name is never one.
func newbornNamesakes(spans []bodyBirthSpan, candidates []string, f bodyNamesakeFacts) map[string]bool {
	out := map[string]bool{}
	children := map[string]bool{}
	for _, b := range spans {
		children[b.child] = true
	}
	for _, who := range candidates {
		if who == "" || children[who] || out[who] {
			continue
		}
		g := strings.TrimSpace(f.names[who])
		runes := utf8.RuneCountInString(g)
		first := f.firstTurn[who]
		if runes < 2 || first <= 0 || f.stage[who] == "adult" || f.repro[who] || f.trackingOn[who] {
			continue
		}
		for _, b := range spans {
			if who == b.mother {
				continue
			}
			name := strings.TrimSpace(f.names[b.child])
			if prefix := utf8.RuneCountInString(name) - runes; (prefix != 1 && prefix != 2) || !strings.HasSuffix(name, g) {
				continue
			}
			earliest := b.pregnancyTurn
			if earliest <= 0 {
				earliest = b.birthTurn
			}
			if earliest > 0 && first >= earliest {
				out[who] = true
				break
			}
		}
	}
	return out
}

// bodyNewbornNamesakes reads what newbornNamesakes needs of the read scope
// (jobs, each job's turn): the people's names and the turn each first
// appears on (her name's turn, her first body row's in firstTurn, her first
// event's), and returns them; candidates nil reads every person named in
// the scope. Delivery, the screen and the body scan share it.
func (d *DB) bodyNewbornNamesakes(jobs []int64, jobTurn map[int64]int, canon func(string) string, evs []bodyTurnEvent,
	firstTurn map[string]int, stage map[string]string, trackingOn map[string]bool, candidates []string) (map[string]bool, error) {
	spans := bodyBirthSpans(evs)
	if len(spans) == 0 {
		return nil, nil
	}
	names := map[string]string{}
	first := map[string]int{}
	earlier := func(who string, turn int) {
		if turn > 0 && (first[who] == 0 || turn < first[who]) {
			first[who] = turn
		}
	}
	for who, turn := range firstTurn {
		earlier(who, turn)
	}
	for _, e := range evs {
		earlier(e.who, e.turn)
	}
	named := map[string]bool{}
	if len(jobs) > 0 {
		// each row stands for itself (a name's own label, the earliest turn),
		// so the order of the batches changes nothing
		err := inJobChunks(jobs, func(in string, args []any) error {
			return d.each(`SELECT id, job_id, name FROM names WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
				var id, job int64
				var name string
				if err := rows.Scan(&id, &job, &name); err != nil {
					return err
				}
				raw := "N" + strconv.FormatInt(id, 10)
				who := canon(raw)
				named[who] = true
				if who == raw {
					names[who] = name
				}
				earlier(who, jobTurn[job])
				return nil
			})
		})
		if err != nil {
			return nil, err
		}
	}
	if candidates == nil {
		for who := range named {
			candidates = append(candidates, who)
		}
		sort.Strings(candidates)
	}
	var missing []string
	for _, b := range spans {
		if _, ok := names[b.child]; !ok {
			missing = append(missing, b.child)
		}
	}
	for _, who := range candidates {
		if _, ok := names[who]; !ok {
			missing = append(missing, who)
		}
	}
	if len(missing) > 0 {
		got, err := d.NamesByID(missing)
		if err != nil {
			return nil, err
		}
		for id, name := range got {
			if _, ok := names[id]; !ok {
				names[id] = name
			}
		}
	}
	repro := map[string]bool{}
	for _, e := range evs {
		if ownReproKinds[e.kind] {
			repro[e.who] = true
		}
	}
	return newbornNamesakes(spans, candidates, bodyNamesakeFacts{names: names, firstTurn: first, stage: stage, repro: repro, trackingOn: trackingOn}), nil
}

// eventAwareness is who a body event shows knowing, not knowing or to be
// kept from the pregnancy itself, dated on the event's turn (1.7).
func eventAwareness(e memory.BodyEvent, turn int) []body.Aware {
	var out []body.Aware
	for _, k := range e.Knows {
		if IsFullKnowledge(memory.KnownAwareness{Kind: "knows", Knows: k}) {
			out = append(out, body.Aware{Kind: "knows", Who: strings.TrimSpace(k.Who), Turn: turn})
		}
	}
	for _, w := range e.Unaware {
		out = append(out, body.Aware{Kind: "unaware", Who: strings.TrimSpace(w), Turn: turn})
	}
	for _, w := range e.HideFrom {
		out = append(out, body.Aware{Kind: "hide_from", Who: strings.TrimSpace(w), Turn: turn})
	}
	return addAware(nil, out)
}

// addAware appends the rows of add not already in to (the same kind, person
// and turn read once); a row without a person is left out.
func addAware(to, add []body.Aware) []body.Aware {
	for _, a := range add {
		if a.Who != "" && !slices.Contains(to, a) {
			to = append(to, a)
		}
	}
	return to
}

// pregnancyTerms mark a memory about a pregnancy (case-insensitive).
var pregnancyTerms = []string{"임신", "회임", "태아", "pregnan"}

// pregnancyAwareness finds, for each of the jobs that confirm a pregnancy,
// the memories that job made about a pregnancy (a pregnancy term in the
// body) and gives the awareness rows any of the jobs record on them (or on
// the event they are at): knows, unaware and hide_from, each dated on its
// job's turn, in story order. A later turn's row on the same memory is
// given too, so telling someone later reaches the pregnancy it was kept
// about (1.7 RP2-P1/P2). A memory belongs to a confirmed woman only when
// its about is her (or one part of a joint about) or its body names her on
// a name boundary (mentionsBodyName); one confirmation or several, the same
// rule. A job that confirms more than one gives each of them her memories
// with who set; a job that confirms one gives hers with who empty.
//
// Persons are read as their merged names (canon). A memory of the job about
// someone else, about no one, or naming only a longer name that starts with
// hers is not hers: it never tells anyone of her pregnancy.
func (d *DB) pregnancyAwareness(jobs []int64, turnOf func(int64) int, canon func(string) string, give func(job int64, who string, rows []body.Aware)) error {
	if len(jobs) == 0 {
		return nil
	}
	var confirming []int64
	whos := map[int64][]string{} // a confirming job -> the persons it confirms
	if err := inJobChunks(jobs, func(in string, args []any) error {
		return d.each(`SELECT job_id, who FROM body_events WHERE kind='pregnancy_confirmed' AND job_id IN `+in+` ORDER BY job_id, pos`, args, func(r *sql.Rows) error {
			var j int64
			var who string
			if err := r.Scan(&j, &who); err != nil {
				return err
			}
			if _, ok := whos[j]; !ok {
				confirming = append(confirming, j)
				whos[j] = nil
			}
			if who = canon(who); who != "" && !slices.Contains(whos[j], who) {
				whos[j] = append(whos[j], who)
			}
			return nil
		})
	}); err != nil || len(confirming) == 0 {
		return err
	}
	slices.Sort(confirming) // ORDER BY job_id over every batch
	// the stored names of the persons the jobs confirm
	stored := map[string]string{} // a person -> her name's id as NamesByID gives it
	var ask []string
	for _, j := range confirming {
		for _, who := range whos[j] {
			if _, ok := stored[who]; ok || !strings.HasPrefix(who, "N") {
				continue
			}
			id, err := strconv.ParseInt(who[1:], 10, 64)
			if err != nil {
				continue
			}
			stored[who] = "N" + strconv.FormatInt(id, 10)
			ask = append(ask, stored[who])
		}
	}
	names, err := d.NamesByID(ask)
	if err != nil {
		return err
	}
	named := map[string]string{}
	for who, id := range stored {
		named[who] = strings.ToLower(strings.TrimSpace(names[id]))
	}
	// every name the read jobs introduce: a longer name starting where a
	// woman's name is found is that other name, not hers
	var allNames []string
	listed := map[string]bool{}
	if err := inJobChunks(jobs, func(in string, args []any) error {
		return d.each(`SELECT name FROM names WHERE job_id IN `+in, args, func(r *sql.Rows) error {
			var n string
			if err := r.Scan(&n); err != nil {
				return err
			}
			if n = strings.ToLower(strings.TrimSpace(n)); n != "" && !listed[n] {
				listed[n] = true
				allNames = append(allNames, n)
			}
			return nil
		})
	}); err != nil {
		return err
	}
	// the memory is hers: about is her (or one part of a joint about), or
	// the body names her on a name boundary
	//
	// M-15: an observer's memory of another person's pregnancy ("미나는
	// 소라의 임신을 안다", about 미나) is not the observer's, even when the
	// job confirms her too: the pregnancy the text attributes to another
	// name is that one's (the awareness reader's rule,
	// pregnancyAttributedElsewhere), so who knows of it never becomes her
	// own pregnancy's knowledge.
	hers := func(about, text, who string) bool {
		if !aboutMatches(about, who, canon) && (named[who] == "" || !mentionsBodyName(text, named[who], allNames)) {
			return false
		}
		if named[who] == "" {
			return true
		}
		names := map[string][]string{who: {named[who]}}
		for _, n := range allNames {
			if n != named[who] && utf8.RuneCountInString(n) >= 2 {
				names["name:"+n] = []string{n}
			}
		}
		return !pregnancyAttributedElsewhere(text, who, "", names)
	}
	type key struct {
		job int64  // the confirming job
		who string // the person, when the job confirms more than one
	}
	owner := map[string][]key{} // a memory (or the event it is at) -> its pregnancies
	addOwner := func(target string, keys []key) {
		for _, k := range keys {
			if !slices.Contains(owner[target], k) {
				owner[target] = append(owner[target], k)
			}
		}
	}
	type ownRow struct {
		keys []key
		at   string // the event the memory is at
	}
	var memoryIDs []int64
	var own []ownRow
	if err := inJobChunks(confirming, func(in string, args []any) error {
		return d.each(`SELECT id, job_id, about, body, detail FROM memories WHERE job_id IN `+in+` ORDER BY id`, args, func(r *sql.Rows) error {
			var id, job int64
			var about, text, detail string
			if err := r.Scan(&id, &job, &about, &text, &detail); err != nil {
				return err
			}
			low := strings.ToLower(text)
			if !slices.ContainsFunc(pregnancyTerms, func(t string) bool { return strings.Contains(low, t) }) {
				return nil
			}
			var keys []key
			switch len(whos[job]) {
			case 0:
				keys = []key{{job, ""}} // no person read: the job's pregnancy, as before
			case 1:
				// the one confirmed woman owns it only by about or by her name
				if !hers(about, text, whos[job][0]) {
					return nil
				}
				keys = []key{{job, ""}}
			default:
				for _, who := range whos[job] {
					if hers(about, text, who) {
						keys = append(keys, key{job, who})
					}
				}
			}
			if len(keys) == 0 {
				return nil // about none of them by name: given to no one
			}
			row := ownRow{keys: keys}
			var m struct {
				At string `json:"at"`
			}
			if json.Unmarshal([]byte(detail), &m) == nil {
				// an effect's event is the event itself; an event shared by two
				// confirmations gives each of them its rows
				row.at, _, _ = strings.Cut(strings.TrimSpace(m.At), ".")
			}
			memoryIDs, own = append(memoryIDs, id), append(own, row)
			return nil
		})
	}); err != nil || len(own) == 0 {
		return err
	}
	sortByID(memoryIDs, own)
	for i, row := range own {
		addOwner("M"+strconv.FormatInt(memoryIDs[i], 10), row.keys)
		if row.at != "" {
			addOwner(row.at, row.keys)
		}
	}
	targets := make([]string, 0, len(owner))
	for t := range owner {
		targets = append(targets, t)
	}
	type awareRow struct {
		job               int64
		target, kind, who string
	}
	var awareIDs []int64
	var awareRows []awareRow
	if err := inJobChunks(jobs, func(in string, args []any) error {
		for part := range slices.Chunk(targets, inBatch) {
			with := append([]any(nil), args...)
			for _, t := range part {
				with = append(with, t)
			}
			q := `SELECT id, job_id, target, kind, who, via, extent FROM awareness WHERE kind IN ('knows','unaware','hide_from') AND job_id IN ` + in +
				` AND target IN (` + placeholders(len(part)) + `) ORDER BY id`
			if err := d.each(q, with, func(r *sql.Rows) error {
				var id int64
				var x awareRow
				var via, extent string
				if err := r.Scan(&id, &x.job, &x.target, &x.kind, &x.who, &via, &extent); err != nil {
					return err
				}
				if x.kind == "knows" && !IsFullKnowledge(memory.KnownAwareness{Kind: x.kind, Knows: memory.Knows{Via: via, Extent: extent}}) {
					return nil
				}
				awareIDs, awareRows = append(awareIDs, id), append(awareRows, x)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	sortByID(awareIDs, awareRows)
	type found struct {
		k key
		a body.Aware
	}
	var all []found
	for i, x := range awareRows {
		if i > 0 && awareIDs[i] == awareIDs[i-1] {
			continue // one row two batches' targets matched
		}
		for _, k := range owner[x.target] {
			all = append(all, found{k, body.Aware{Kind: x.kind, Who: strings.TrimSpace(x.who), Turn: turnOf(x.job)}})
		}
	}
	sort.SliceStable(all, func(a, b int) bool { return all[a].a.Turn < all[b].a.Turn })
	byKey := map[key][]body.Aware{}
	for _, f := range all {
		byKey[f.k] = append(byKey[f.k], f.a)
	}
	for _, j := range confirming {
		if rows := byKey[key{j, ""}]; len(rows) > 0 {
			give(j, "", rows)
		}
		for _, who := range whos[j] {
			if rows := byKey[key{j, who}]; len(rows) > 0 {
				give(j, who, rows)
			}
		}
	}
	return nil
}

// aboutMatches reports whether a memory's about is who: the merged about is
// who, or one merged part of a joint about (a+b, a,b) is.
func aboutMatches(about, who string, canon func(string) string) bool {
	if who == "" || strings.TrimSpace(about) == "" {
		return false
	}
	if canon(strings.TrimSpace(about)) == who {
		return true
	}
	for _, part := range memory.AboutMembers(about) { // the one split (M-09)
		if part != "" && canon(part) == who {
			return true
		}
	}
	return false
}

// koreanParticles may follow a name directly ("리나가", "소연의", "Ana가"),
// honorifics ("리나씨의") and the 이 a consonant-final name takes ("소연이가").
// Particles stack ("리나와의", "리나께서는"); a chain counts only when a word
// boundary follows it ("수도 임신" names 수, "수도권" does not).
var koreanParticles = []string{
	"은", "는", "이", "가", "을", "를", "의", "와", "과", "도", "에", "에겐", "에게", "에게서",
	"한테", "한텐", "한테서", "께", "께서", "에서", "로", "으로", "만", "부터", "까지",
	"처럼", "보다", "랑", "이랑", "야", "아", "씨", "님", "라고", "이라고", "였다", "이었다"}

// koreanParticleAt reports whether rest starts with a chain of Korean
// particles (at most four) that ends on a word boundary (the end, or no
// letter or digit after it).
func koreanParticleAt(rest string) bool {
	return koreanParticleAtDepth(rest, 0)
}

func koreanParticleAtDepth(rest string, depth int) bool {
	return slices.ContainsFunc(koreanParticles, func(p string) bool {
		if !strings.HasPrefix(rest, p) {
			return false
		}
		after := rest[len(p):]
		r, n := utf8.DecodeRuneInString(after)
		if n == 0 || !(unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return true
		}
		return depth < 3 && koreanParticleAtDepth(after, depth+1)
	})
}

// mentionsBodyName reports whether text names name on a name boundary
// (case-insensitive): no letter or digit just before it; after it, the end,
// a non-letter or a Korean particle ending on a word boundary (for a Hangul,
// Latin or digit name alike: "Ana가", "리나씨의"); otherwise a name ending in
// a Hangul syllable, another alphabetic letter or a digit needs no letter or
// digit after it (so "Ana" is not in "Anastasia" but is in "Ana's"), while a
// Han or kana name needs no boundary. An occurrence where a longer name of
// allNames starts is that name, not this one ("리" is not in "리나가" when
// 리나 is a person of the chat).
func mentionsBodyName(text, name string, allNames []string) bool {
	text, name = strings.ToLower(text), strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(name)
	hangul := unicode.Is(unicode.Hangul, last)
	strict := !hangul && (unicode.IsDigit(last) || (unicode.IsLetter(last) && !unicode.In(last, unicode.Han, unicode.Hiragana, unicode.Katakana)))
	letter := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; from < len(text); {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		i += from
		from = i + len(name)
		if prev, n := utf8.DecodeLastRuneInString(text[:i]); n > 0 && letter(prev) {
			continue
		}
		if slices.ContainsFunc(allNames, func(o string) bool {
			o = strings.ToLower(strings.TrimSpace(o))
			return len(o) > len(name) && strings.HasPrefix(text[i:], o)
		}) {
			continue
		}
		rest := text[from:]
		next, n := utf8.DecodeRuneInString(rest)
		switch {
		case n == 0 || !letter(next):
			return true
		case (hangul || strict) && unicode.Is(unicode.Hangul, next):
			if koreanParticleAt(rest) {
				return true
			}
		case hangul:
			// a Hangul name followed by another script's letter: not a boundary
		case !strict:
			return true // a Han or kana name: no word boundary after it
		}
	}
	return false
}

// bodyLink is an identity relation between two names: name is the same
// person as same (how: alias | true_name | disguise).
type bodyLink struct{ name, same, how string }

// bodyIdentities are the identity relations (alias, true name, disguise)
// the given jobs record between stored names. A relation kept from someone
// (hide_from or unaware, as delivery reads a secret) joins nothing: the
// body lines would show the link.
func (d *DB) bodyIdentities(jobs []int64) ([]bodyLink, error) {
	return (knownRows{d.sql}).bodyIdentities(jobs)
}

func (d knownRows) bodyIdentities(jobs []int64) ([]bodyLink, error) {
	var out []bodyLink
	if len(jobs) == 0 {
		return out, nil
	}
	type batch struct {
		in   string
		args []any
	}
	var batches []batch
	if err := inJobChunks(jobs, func(in string, args []any) error {
		batches = append(batches, batch{in, args})
		return nil
	}); err != nil {
		return nil, err
	}
	// the names as the relation recorded them: a user merge rewrites both
	// to the name kept (the merge itself joins them, bodySets), which would
	// lose which name was the disguise
	origin := func(path string) string {
		return `COALESCE((SELECT c.origin_ref FROM name_ref_changes c WHERE c.row_table='name_relations' AND c.row_id=r.id AND c.path='` + path + `' ORDER BY c.id DESC LIMIT 1),r.` + path + `)`
	}
	var ids []int64
	for _, b := range batches {
		all := append(append([]any(nil), b.args...), b.args...)
		if err := d.each(`SELECT r.id, `+origin("name_ref")+`, `+origin("same_as")+`, LOWER(TRIM(r.how)) FROM name_relations r WHERE LOWER(TRIM(r.how)) IN ('alias','true_name','disguise') AND r.job_id IN `+b.in+
			` AND NOT EXISTS (SELECT 1 FROM awareness a WHERE a.target=CONCAT('R',r.id) AND a.kind IN ('hide_from','unaware') AND a.job_id IN `+b.in+`) ORDER BY r.id`, all, func(r *sql.Rows) error {
			var id int64
			var l bodyLink
			if err := r.Scan(&id, &l.name, &l.same, &l.how); err != nil {
				return err
			}
			if strings.HasPrefix(l.same, "N") && l.name != l.same {
				ids, out = append(ids, id), append(out, l) // else not resolved to a stored name
			}
			return nil
		}); err != nil {
			return out, err
		}
	}
	if len(batches) < 2 || len(out) == 0 {
		return out, nil
	}
	// a batch saw only its own jobs' awareness: a relation another batch's
	// job keeps from someone joins nothing either
	targets := make([]string, len(ids))
	for i, id := range ids {
		targets[i] = "R" + strconv.FormatInt(id, 10)
	}
	hidden := map[string]bool{}
	for _, b := range batches {
		for part := range slices.Chunk(targets, inBatch) {
			all := append([]any(nil), b.args...)
			for _, t := range part {
				all = append(all, t)
			}
			if err := d.each(`SELECT target FROM awareness WHERE kind IN ('hide_from','unaware') AND job_id IN `+b.in+
				` AND target IN (`+placeholders(len(part))+`)`, all, func(r *sql.Rows) error {
				var t string
				if err := r.Scan(&t); err != nil {
					return err
				}
				hidden[strings.TrimRight(t, " ")] = true // SQL compares without the trailing spaces
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	var keptIDs []int64
	var kept []bodyLink
	for i, l := range out {
		if !hidden[targets[i]] {
			keptIDs, kept = append(keptIDs, ids[i]), append(kept, l)
		}
	}
	sortByID(keptIDs, kept)
	return kept, nil
}

// bodySets joins names into people: every name a merge or a relation
// connects, in any direction or chain, is one person, read as one name — a
// name the user kept, else a true name given, else a name an alias or a
// disguise is the same as and that is no alias or disguise itself (the
// end of a chain), else the earliest name. Each joined name maps to it.
func bodySets(into map[string]string, links []bodyLink) map[string]string {
	parent := map[string]string{}
	var find func(string) string
	find = func(a string) string {
		if p, ok := parent[a]; ok && p != a {
			r := find(p)
			parent[a] = r
			return r
		}
		parent[a] = a
		return a
	}
	join := func(a, b string) { parent[find(a)] = find(b) }
	rank := map[string]int{}
	up := func(id string, r int) { rank[id] = max(rank[id], r) }
	for a, b := range into {
		if b == "" {
			continue
		}
		join(a, b)
		if _, merged := into[b]; !merged {
			up(b, 3)
		}
	}
	other := map[string]bool{} // names that are an alias or a disguise
	for _, l := range links {
		if l.how != "true_name" {
			other[l.name] = true
		}
	}
	for _, l := range links {
		join(l.name, l.same)
		if l.how == "true_name" {
			up(l.name, 2)
		} else if !other[l.same] {
			up(l.same, 1)
		}
	}
	num := func(id string) int64 {
		n, err := strconv.ParseInt(strings.TrimPrefix(id, "N"), 10, 64)
		if err != nil {
			return math.MaxInt64
		}
		return n
	}
	best := map[string]string{}
	for id := range parent {
		root := find(id)
		b, ok := best[root]
		if !ok || rank[id] > rank[b] || rank[id] == rank[b] && (num(id) < num(b) || num(id) == num(b) && id < b) {
			best[root] = id
		}
	}
	out := map[string]string{}
	for id := range parent {
		out[id] = best[find(id)]
	}
	return out
}

// ErrBodyFact is a recorded fact of an unknown kind or without a day.
var ErrBodyFact = errors.New("invalid_body_fact")

// userKinds are the facts a user records (AC1: no exposure by hand).
var userKinds = map[string]bool{"period_start": true, "pregnancy_confirmed": true, "pregnancy_ended": true, "recovery_started": true, "recovery_ended": true, "emergency_contraception": true}

// RecordBodyFact keeps a fact the user records for a person of the chat,
// on a story day ("2026/01/02" or "Day 12").
func (d *DB) RecordBodyFact(chatKey, who, kind, day string) (int64, error) {
	if !userKinds[kind] || !body.DayOf(day).Known() {
		return 0, ErrBodyFact
	}
	if ok, err := d.bodyFactPersonVisible(chatKey, who); err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrBodyFact
	}
	b, _ := json.Marshal(memory.BodyEvent{Kind: kind, Who: who, Visibility: "private"})
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO body_events (session_key, job_id, pos, kind, who, detail, day_text) VALUES (?,0,0,?,?,?,?)`, chatKey, kind, who, string(b), body.DayOf(day).Text())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if kind == "pregnancy_confirmed" {
		if _, err := tx.Exec(`UPDATE body_events SET episode_id=CONCAT('E-',id) WHERE id=?`, id); err != nil {
			return 0, err
		}
	}
	err = tx.Commit()
	d.invalidateKnown() // also when the commit's outcome is not known
	return id, err
}

// bodyFactChats are the chats whose people a chat sees: itself, the chats its
// attached past reads (session_past) and the chat it branched from or copies
// (session_branch), followed through those chats too.
func (d *DB) bodyFactChats(chatKey string) (map[string]bool, error) {
	seen := map[string]bool{chatKey: true}
	queue := []string{chatKey}
	for len(queue) > 0 && len(seen) < 1000 {
		key := queue[0]
		queue = queue[1:]
		next := []string{}
		if err := d.each(`SELECT from_chat, COALESCE(source_chat,''), COALESCE(own_chat,'') FROM session_past WHERE session_key=?`, []any{key}, func(rows *sql.Rows) error {
			var a, b, c string
			if err := rows.Scan(&a, &b, &c); err != nil {
				return err
			}
			next = append(next, a, b, c)
			return nil
		}); err != nil {
			return nil, err
		}
		if err := d.each(`SELECT parent_chat, COALESCE(copies_chat,'') FROM session_branch WHERE session_key=?`, []any{key}, func(rows *sql.Rows) error {
			var a, b string
			if err := rows.Scan(&a, &b); err != nil {
				return err
			}
			next = append(next, a, b)
			return nil
		}); err != nil {
			return nil, err
		}
		for _, k := range next {
			if k != "" && !seen[k] {
				seen[k] = true
				queue = append(queue, k)
			}
		}
	}
	return seen, nil
}

// bodyFactPersonVisible reports whether a person a user records a fact for
// belongs to the chat (D2-7): a name of the chat or of a chat it reads, one
// merged with such a name, or a person the chat already keeps body records or
// settings for. A stored name of an unrelated chat is refused; a who that
// names no stored person is left as before.
func (d *DB) bodyFactPersonVisible(chatKey, who string) (bool, error) {
	who = strings.TrimSpace(who)
	n, isName := detailID(who, 'N')
	if !isName {
		return true, nil
	}
	var owner string
	err := d.sql.QueryRow(`SELECT session_key FROM names WHERE id=?`, n).Scan(&owner)
	if err == sql.ErrNoRows {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	chats, err := d.bodyFactChats(chatKey)
	if err != nil {
		return false, err
	}
	if chats[owner] {
		return true, nil
	}
	var kept int
	if err := d.sql.QueryRow(`SELECT (SELECT COUNT(*) FROM body_events WHERE session_key=? AND who=?)+(SELECT COUNT(*) FROM body_settings WHERE session_key=? AND who=?)`, chatKey, who, chatKey, who).Scan(&kept); err != nil {
		return false, err
	}
	if kept > 0 {
		return true, nil
	}
	// a name merged with one of the chat's (user_alias, either way)
	canon, err := d.userAliases()
	if err != nil {
		return false, err
	}
	root := canonicalBodyID(who, canon)
	group := []any{}
	for id := range canon {
		if canonicalBodyID(id, canon) == root && id != who {
			if k, ok := detailID(id, 'N'); ok {
				group = append(group, k)
			}
		}
	}
	if k, ok := detailID(root, 'N'); ok && root != who {
		group = append(group, k)
	}
	for start := 0; start < len(group); start += 250 {
		part := group[start:min(start+250, len(group))]
		found := false
		if err := d.each(`SELECT session_key FROM names WHERE id IN (`+placeholders(len(part))+`)`, part, func(rows *sql.Rows) error {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			found = found || chats[s]
			return nil
		}); err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// DeleteBodyFact removes a fact the user recorded in the chat; a fact read
// from a turn is not one of them (it changes with its turn).
func (d *DB) DeleteBodyFact(chatKey string, id int64) (int64, error) {
	res, err := d.sql.Exec(`DELETE FROM body_events WHERE id=? AND session_key=? AND job_id=0`, id, chatKey)
	d.invalidateKnown() // also when the outcome is not known
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
