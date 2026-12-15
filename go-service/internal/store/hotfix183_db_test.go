package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// A replaced job's write history is removed with it.
func TestHotfixDeleteChatJobRevisions(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"Alice waits.", "Bob arrives."}}, "next")
	j, _, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Alice"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Alice keeps a diary."}]}`)
	revisions := func() int {
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM memory_revisions WHERE job_id=?`, j.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if revisions() == 0 {
		t.Fatal("precondition: the saved job has no write history")
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteChatJob(tx, j.ID); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := revisions(); n != 0 {
		t.Fatalf("%d write history rows outlived their job", n)
	}
}

// A source turn whose job failed never replaces the destination's completed
// generation during branch materialization.
func TestHotfixCopySkipsUnfinishedSourceJob(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"Alice waits.", "Bob arrives."}}, "next")
	from := turnSource(s, 0)
	source, _, _ := a24Save(t, db, from, `{"entities":[{"id":"n1","name":"Alice"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Alice keeps a diary."}]}`)
	if _, err := db.sql.Exec(`UPDATE gen_jobs SET state='failed' WHERE job_id=?`, source.ID); err != nil {
		t.Fatal(err)
	}
	to := from
	to.Session = "chat:B"
	kept, _, _ := a24Save(t, db, to, `{"entities":[{"id":"n1","name":"Bob"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Bob keeps a ledger."}]}`)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	turns, _, _, err := copyChatJobs(tx, []chatCopy{{from: from, to: to}}, false, true)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var state, body string
	if err := db.sql.QueryRow(`SELECT g.state, m.body FROM gen_jobs g JOIN memories m ON m.job_id=g.job_id WHERE g.job_id=?`, kept.ID).Scan(&state, &body); err != nil {
		t.Fatalf("the destination's generation was replaced: %v", err)
	}
	if turns != 0 || state != "done" || body != "Bob keeps a ledger." {
		t.Fatalf("copied %d turns; destination %s %q", turns, state, body)
	}
}

// A remake that no longer records a grant does not inherit the old one.
func TestHotfixRemakeDropsRetractedKnows(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:retract")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	raw := `{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Bob","type":"person"},{"id":"n3","name":"Carol","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Alice hides a key.","q":"key evidence"%s}]}`
	_, old := detailSave(t, db, src, fmt.Sprintf(raw, `,"knows":[{"who":"n2"}],"allow_to":["n2"],"hide_from":["n3"]`))
	id := old.Memories[0].ID
	// A later turn depends on the fact, so the remake keeps its identity.
	detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[3]), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","body":"Carol suspects a key","basis":{"ref":%q,"via":"experience"}}]}`, id))
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	j, now := detailSave(t, db, src, fmt.Sprintf(raw, `,"hide_from":["n3"]`))
	if len(now.Memories) != 1 || now.Memories[0].ID != id {
		t.Fatalf("remake changed the fact's identity: %+v", now.Memories)
	}
	var grants, hidden int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=? AND kind IN ('knows','allow_to')`, j.ID, id).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=? AND kind='hide_from'`, j.ID, id).Scan(&hidden); err != nil {
		t.Fatal(err)
	}
	if grants != 0 || hidden != 1 {
		t.Fatalf("remake awareness: %d grants carried, %d boundaries", grants, hidden)
	}
}

// Memories of the confirmation job itself that are not the woman's (about
// another person, about no one, or naming a longer name that starts with
// hers) never tell their audience of her pregnancy, on that turn or when a
// later turn writes knows on them; a later knows on her own memory does.
// Split into top-level tests: testDB derives the database name from t.Name(),
// and a subtest name's "/" breaks MariaDB CREATE DATABASE.
func TestHotfixPregnancyUnrelatedMemoryLatin(t *testing.T) {
	hotfixPregnancyUnrelatedMemory(t, hotfixPregnancyCase{"latin", "Ana", "Anastasia", "Ana's pregnancy", "Anastasia visited the pregnancy clinic"})
}

func TestHotfixPregnancyUnrelatedMemoryHangul(t *testing.T) {
	hotfixPregnancyUnrelatedMemory(t, hotfixPregnancyCase{"hangul", "리", "리나", "리의 임신", "리나의 임신 클리닉"})
	// a particle prefix followed by a letter ("수도권") is not her name
	hotfixPregnancyUnrelatedMemory(t, hotfixPregnancyCase{"hangul-particle", "수", "수지", "수의 임신", "수도권 임신 클리닉"})
}

type hotfixPregnancyCase struct {
	name, woman, longer, own, overlap string
}

func hotfixPregnancyUnrelatedMemory(t *testing.T, tc hotfixPregnancyCase) {
	t.Helper()
	{
		{
			db := testDB(t)
			if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
				t.Fatal(err)
			}
			chat := "chat:hotfix-clinic-" + tc.name
			t1 := p17Turn(chat, 1, "2026/03/01")
			// one job: her private confirmation, her own memory (no audience
			// yet) and three unrelated pregnancy-term memories Bob knows
			_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"`+tc.woman+`"},{"id":"n2","name":"Bob"},{"id":"n3","name":"캐롤"},{"id":"n4","name":"`+tc.longer+`"}],`+
				`"memories":[{"id":"m1","kind":"fact","about":"n1","body":"`+tc.own+`","q":"scene"},`+
				`{"id":"m2","kind":"fact","about":"n3","body":"캐롤의 임신 클리닉","knows":[{"who":"n2"}],"q":"scene"},`+
				`{"id":"m3","kind":"event","body":"임신 클리닉이 개원했다","knows":[{"who":"n2"}],"q":"scene"},`+
				`{"id":"m4","kind":"fact","body":"`+tc.overlap+`","knows":[{"who":"n2"}],"q":"scene"}],`+
				`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","q":"scene"}]}`)
			_, ids := p17Names(it)
			if ids[tc.woman] == "" || ids["Bob"] == "" || ids["캐롤"] == "" || len(it.Memories) != 4 {
				t.Fatalf("saved T1: %+v", it)
			}
			byBody := map[string]string{}
			for _, m := range it.Memories {
				byBody[m.Body] = m.ID
			}
			own := byBody[tc.own]
			unrelated := []string{byBody["캐롤의 임신 클리닉"], byBody["임신 클리닉이 개원했다"], byBody[tc.overlap]}
			if own == "" || slices.Contains(unrelated, "") {
				t.Fatalf("saved memories: %+v", it.Memories)
			}
			woman := func(scope ...memory.Source) *body.Pregnancy {
				t.Helper()
				var turns []memory.ScopedTurn
				for _, s := range scope {
					turns = append(turns, memory.ScopedTurn{Source: s, Confirmed: true})
				}
				states, err := db.BodyStates(chat, turns)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range states {
					if s.Who == ids[tc.woman] && s.Pregnancy != nil {
						return s.Pregnancy
					}
				}
				t.Fatalf("no pregnancy for %s: %+v", tc.woman, states)
				return nil
			}
			if p := woman(t1); slices.Contains(p.KnownBy, ids["Bob"]) {
				t.Fatalf("Bob learned of the pregnancy from same-job unrelated memories: %+v", p)
			}
			// a later turn tells Bob each unrelated memory again
			var refs []string
			for _, id := range unrelated {
				refs = append(refs, `{"ref":"`+id+`","knows":[{"who":"`+ids["Bob"]+`"}],"q":"scene"}`)
			}
			t3 := p17Turn(chat, 3, "2026/03/03")
			a24Save(t, db, t3, `{"memories":[`+strings.Join(refs, ",")+`]}`)
			if p := woman(t1, t3); slices.Contains(p.KnownBy, ids["Bob"]) {
				t.Fatalf("Bob learned of the pregnancy from a later knows on unrelated memories: %+v", p)
			}
			// Control: a later knows on her own memory does tell Bob.
			t4 := p17Turn(chat, 4, "2026/03/04")
			a24Save(t, db, t4, `{"memories":[{"ref":"`+own+`","knows":[{"who":"`+ids["Bob"]+`"}],"q":"scene"}]}`)
			if p := woman(t1, t3, t4); !slices.Contains(p.KnownBy, ids["Bob"]) {
				t.Fatalf("control: her own memory did not tell Bob: %+v", p)
			}
		}
	}
}

// The name boundary of a pregnancy memory's owner.
func TestHotfixMentionsBodyName(t *testing.T) {
	for _, tc := range []struct {
		text, name string
		all        []string
		want       bool
	}{
		{"Ana's pregnancy", "Ana", nil, true},
		{"the clinic saw ana, then left", "Ana", nil, true},
		{"Anastasia visited the pregnancy clinic", "Ana", nil, false},
		{"Diana's pregnancy", "Ana", nil, false},
		{"Anastasia and Ana", "Ana", []string{"anastasia"}, true},
		{"소연의 회임", "소연", nil, true},
		{"태호는 지은의 임신을 모른다", "지은", nil, true},
		{"리나가 임신했다", "리나", []string{"리", "리나"}, true},
		{"리나의 임신 클리닉", "리", []string{"리", "리나"}, false},
		{"리의 임신", "리", []string{"리", "리나"}, true},
		{"아리의 임신", "리", nil, false},
		{"리이가 임신", "리", []string{"리이"}, false},
		// a consonant-final name's 이 chains with the particle after it
		{"리이가 임신", "리", nil, true},
		{"소연이가 임신했다", "소연", nil, true},
		{"소연이는 임신했다", "소연", nil, true},
		{"소연이의 임신", "소연", nil, true},
		{"지민이도 임신", "지민", nil, true},
		{"리나와의 임신", "리나", nil, true},
		{"리나에게서 임신 소식", "리나", nil, true},
		{"리나만의 임신 비밀", "리나", nil, true},
		{"리나에겐 임신이 비밀", "리나", nil, true},
		{"리나께서는 임신 중", "리나", nil, true},
		{"리나랑은 임신 얘기", "리나", nil, true},
		{"수에게서 임신 소식", "수", nil, true},
		{"수도권 임신 클리닉", "수", nil, false},
		{"수도 임신했다", "수", nil, true},
		{"Ana가 임신했다", "Ana", nil, true},
		{"Bob은 Alice의 임신을 모른다", "Alice", nil, true},
		{"Ana란드의 임신", "Ana", nil, false},
		{"리나씨의 임신", "리나", nil, true},
		{"", "Ana", nil, false},
		{"Ana", "", nil, false},
	} {
		if got := mentionsBodyName(tc.text, tc.name, tc.all); got != tc.want {
			t.Errorf("mentionsBodyName(%q, %q, %v) = %v, want %v", tc.text, tc.name, tc.all, got, tc.want)
		}
	}
}

// A pending turn (no reply made yet) that mentions an earlier date on the
// same axis never rewinds the story's day: the body state and the
// pregnancy boundaries of the read stay on the day already reached.
func TestHotfixPendingDateNoRewind(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:hotfix-rewind"
	t1 := p17Turn(chat, 1, "2026/03/10")
	j, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"Alice"},{"id":"n2","name":"Bob"}],`+
		`"memories":[{"id":"m1","kind":"view","owner":"n2","about":"n1","aspect":"belief","body":"Bob thinks Alice is tired","q":"scene"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","hide_from":["n2"],"q":"scene"}]}`)
	_, ids := p17Names(it)
	reached := body.DayOf(memory.DateText(t1.Dates))
	if !reached.Known() {
		t.Fatalf("fixture: T1 date unread: %v", t1.Dates)
	}
	earlier, later := p17Turn(chat, 2, "2026/03/05"), p17Turn(chat, 2, "2026/03/20")
	for _, tc := range []struct {
		name    string
		pending memory.Source
		want    body.Day
	}{
		{"earlier", earlier, reached},
		{"later", later, body.DayOf(memory.DateText(later.Dates))},
	} {
		// body.go: the state's day
		states, err := db.BodyStates(chat, []memory.ScopedTurn{{Source: t1, Confirmed: true}, {Source: tc.pending}})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, s := range states {
			if s.Who == ids["Alice"] {
				found = true
				if s.Pregnancy == nil || !s.Now.Same(tc.want) || s.Now.N != tc.want.N {
					t.Fatalf("%s pending date: now %+v want %+v, pregnancy %+v", tc.name, s.Now, tc.want, s.Pregnancy)
				}
			}
		}
		if !found {
			t.Fatalf("%s pending date: no state for Alice: %+v", tc.name, states)
		}
		// memory_read.go: the pregnancy boundary a view is read against
		k, err := db.knownOfAt([]int64{j.ID}, nil, map[int64]string{j.ID: memory.DateText(t1.Dates)}, j.ID, body.DayOf(memory.DateText(tc.pending.Dates)))
		if err != nil {
			t.Fatal(err)
		}
		if len(k.BodyBoundaries) == 0 {
			t.Fatalf("%s pending date dropped the reached pregnancy boundary", tc.name)
		}
	}
}

// An event shared by two confirmations gives its audience rows to both.
func TestHotfixPregnancySharedEvent(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:hotfix-shared"
	t1 := p17Turn(chat, 1, "2026/03/01")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"Alice"},{"id":"n2","name":"Bob"},{"id":"n3","name":"Dana"}],`+
		`"memories":[{"id":"m1","kind":"event","body":"The healer visits both women.","q":"scene"},`+
		`{"id":"m2","kind":"fact","at":"m1","about":"n1","body":"Alice's pregnancy","q":"scene"},`+
		`{"id":"m3","kind":"fact","at":"m1","about":"n3","body":"Dana's pregnancy","q":"scene"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","q":"scene"},`+
		`{"kind":"pregnancy_confirmed","who":"n3","visibility":"private","q":"scene"}]}`)
	_, ids := p17Names(it)
	var event string
	for _, m := range it.Memories {
		if m.Kind == "event" {
			event = m.ID
		}
	}
	t2 := p17Turn(chat, 2, "2026/03/02")
	a24Save(t, db, t2, `{"memories":[{"ref":"`+event+`","hide_from":["`+ids["Bob"]+`"],"q":"scene"}]}`)
	states, err := db.BodyStates(chat, []memory.ScopedTurn{{Source: t1, Confirmed: true}, {Source: t2, Confirmed: true}})
	if err != nil {
		t.Fatal(err)
	}
	hidden := map[string][]string{}
	for _, s := range states {
		if s.Pregnancy != nil {
			hidden[s.Who] = s.Pregnancy.HiddenFrom
		}
	}
	for _, who := range []string{"Alice", "Dana"} {
		if !slices.Contains(hidden[ids[who]], ids["Bob"]) {
			t.Fatalf("%s's pregnancy is not hidden from Bob: %v", who, hidden)
		}
	}
}

// The global replay's candidate scan and PK lock batches cross their
// boundaries: more than 200 user aliases (the merged name in the second
// IN filter) and more than 100 candidate rows in memories and awareness.
// Every row is rewritten by the merge and restored exactly by the unmerge.
func TestHotfixNameReplayBatchBoundaries(t *testing.T) {
	db := testDB(t)
	// unrelated user aliases whose keys sort before every real name ID
	for i := 0; i < 210; i++ {
		if _, err := db.sql.Exec(`INSERT INTO name_relations (session_key,job_id,name_ref,same_as,how,q) VALUES ('chat:aliases',0,?,?,'user_alias','')`,
			fmt.Sprintf("N0x%04d", i), fmt.Sprintf("N0y%04d", i)); err != nil {
			t.Fatal(err)
		}
	}
	const chat = "chat:batches"
	var ms []string
	for i := 0; i < 120; i++ {
		ms = append(ms, fmt.Sprintf(`{"id":"m%d","kind":"fact","about":"n3","body":"Record %d about the courier, kept apart.","hide_from":["n2"],"knows":[{"who":"n3","from":"n2"}]}`, i+1, i))
	}
	j := u3Stored(t, db, memory.Source{Session: chat, Turn: 1}, `{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Ally","type":"person"},{"id":"n3","name":"Bob","type":"person"}],
		"memories":[`+strings.Join(ms, ",")+`]}`)
	ids, _ := db.ItemIDs(j.ID)
	alice, ally, bob := ids["entities/0"], ids["entities/1"], ids["entities/2"]
	if alice == "" || ally == "" || bob == "" {
		t.Fatalf("saved entities: %v", ids)
	}
	var facts []string
	for i := 0; i < 120; i++ {
		if id := ids[fmt.Sprintf("memories/%d", i)]; id != "" {
			facts = append(facts, id)
		}
	}
	if len(facts) != 120 {
		t.Fatalf("fixture: %d facts saved, want 120", len(facts))
	}
	hidden := func(who string) int {
		t.Helper()
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE session_key=? AND kind='hide_from' AND who=?`, chat, who).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(want string) {
		t.Helper()
		for _, id := range facts {
			m := c16Memory(t, db, id)
			if m.About != bob || !slices.Equal([]string(m.HideFrom), []string{want}) || len(m.Knows) != 1 || m.Knows[0].Who != bob || m.Knows[0].From != want {
				t.Fatalf("%s not rewritten to %s: %+v", id, want, m)
			}
		}
		other := alice
		if want == alice {
			other = ally
		}
		if hidden(want) < 120 || hidden(other) != 0 {
			t.Fatalf("awareness rows: %d to %s, %d left on %s", hidden(want), want, hidden(other), other)
		}
	}
	check(ally)
	merge := c17MergeID(t, db, chat, alice, ally)
	check(alice)
	var journaled int
	if err := db.sql.QueryRow(`SELECT COUNT(DISTINCT row_id) FROM name_ref_changes WHERE merge_id=? AND row_table='memories'`, merge).Scan(&journaled); err != nil || journaled < 120 {
		t.Fatalf("journaled memory rows %d: %v", journaled, err)
	}
	if err := db.sql.QueryRow(`SELECT COUNT(DISTINCT row_id) FROM name_ref_changes WHERE merge_id=? AND row_table='awareness'`, merge).Scan(&journaled); err != nil || journaled < 120 {
		t.Fatalf("journaled awareness rows %d: %v", journaled, err)
	}
	if _, err := db.UnmergeNames(chat, merge); err != nil {
		t.Fatal(err)
	}
	check(ally)
	// the unrelated aliases were left as they were
	var fakes int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE session_key='chat:aliases' AND how='user_alias' AND name_ref LIKE 'N0x%' AND same_as LIKE 'N0y%'`).Scan(&fakes); err != nil || fakes != 210 {
		t.Fatalf("unrelated aliases changed: %d %v", fakes, err)
	}
}

// A global replay with many unrelated aliases still rewrites every typed slot
// of the merged name, leaves other chats alone, and undoes exactly.
func TestHotfixNameReplayManyAliases(t *testing.T) {
	db := testDB(t)
	var other []string
	for i := 0; i < 60; i++ {
		other = append(other, fmt.Sprintf(`{"id":"n%d","name":"Other %d","type":"person"}`, i, i))
	}
	otherJob := u3Stored(t, db, memory.Source{Session: "chat:other", Turn: 1}, `{"entities":[`+strings.Join(other, ",")+`],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"An unrelated record."}]}`)
	otherIDs, _ := db.ItemIDs(otherJob.ID)
	for i := 0; i < 30; i++ {
		c17MergeID(t, db, "chat:other", otherIDs[fmt.Sprintf("entities/%d", 2*i)], otherIDs[fmt.Sprintf("entities/%d", 2*i+1)])
	}
	src := memory.Source{Session: "chat:main", Turn: 1}
	j := u3Stored(t, db, src, `{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Ally","type":"person"},{"id":"n3","name":"Bob","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":"n3","body":"Bob owes a debt.","knows":[{"who":"n3","from":"n2"}],"unaware":["n2"],"hide_from":["n2"],"allow_to":["n2"]},
		{"id":"m2","kind":"view","owner":"n3","body":"Bob trusts the source.","basis":{"from":"n2,n3","ref":"m1"}}]}`)
	ids, _ := db.ItemIDs(j.ID)
	alice, ally, fact, view := ids["entities/0"], ids["entities/1"], ids["memories/0"], ids["memories/1"]
	merge := c17MergeID(t, db, src.Session, alice, ally)
	check := func(want string) {
		t.Helper()
		m := c16Memory(t, db, fact)
		if len(m.Knows) != 1 || m.Knows[0].From != want || !slices.Equal([]string(m.Unaware), []string{want}) ||
			!slices.Equal([]string(m.HideFrom), []string{want}) || !slices.Equal([]string(m.AllowTo), []string{want}) {
			t.Fatalf("fact slots not %s: %+v", want, m)
		}
		if v := c16Memory(t, db, view); v.Basis == nil || !slices.Contains(memory.SourceParts(v.Basis.From), want) {
			t.Fatalf("basis.from not %s: %+v", want, v.Basis)
		}
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE target=? AND (who=? OR from_who=?)`, fact, want, want).Scan(&n); err != nil || n == 0 {
			t.Fatalf("awareness rows not %s: %d %v", want, n, err)
		}
	}
	check(alice)
	var untouched int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_ref_changes WHERE session_key='chat:other' AND merge_id=?`, merge).Scan(&untouched); err != nil || untouched != 0 {
		t.Fatalf("the merge rewrote %d rows of another chat: %v", untouched, err)
	}
	if _, err := db.UnmergeNames(src.Session, merge); err != nil {
		t.Fatal(err)
	}
	check(ally)
}
