package store

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// w2lbBirthSpans is bodyBirthSpans as it was before 2.1 Wave 2 (4ecb4e4),
// verbatim: every birth reads every event.
func w2lbBirthSpans(evs []bodyTurnEvent) []bodyBirthSpan {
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
	for _, e := range evs {
		k := key{e.who, e.child}
		if e.kind != "child_named" || e.child == "" || e.child == e.who || named[k] {
			continue
		}
		target := -1
		for i, b := range births {
			if b.who != e.who || b.child != "" || (e.turn > 0 && (b.turn == 0 || b.turn > e.turn)) {
				continue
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
	var out []bodyBirthSpan
	emitted := map[key]bool{}
	for _, b := range births {
		k := key{b.who, b.child}
		birth := b.turn
		if b.child == "" || birth <= 0 || emitted[k] {
			continue
		}
		emitted[k] = true
		prevEnd := 0
		for _, e := range evs {
			if e.who == k.mother && e.kind == "pregnancy_ended" && e.turn > 0 && e.turn < birth && e.turn > prevEnd {
				prevEnd = e.turn
			}
		}
		pregnancy, exposure := 0, 0
		for _, e := range evs {
			if e.who != k.mother || e.turn <= prevEnd || e.turn > birth {
				continue
			}
			switch e.kind {
			case "pregnancy_confirmed":
				if pregnancy == 0 || e.turn < pregnancy {
					pregnancy = e.turn
				}
			case "conception_exposure":
				exposure = max(exposure, e.turn)
			}
		}
		if pregnancy == 0 {
			pregnancy = exposure
		}
		out = append(out, bodyBirthSpan{child: k.child, mother: k.mother, birthTurn: birth, pregnancyTurn: pregnancy})
	}
	return out
}

// Any history of births gives the spans it gave: repeated pregnancies,
// losses between them, births named later or never, several on one day, days
// that cannot be compared or are unknown, and facts with no turn.
func TestWave2BirthSpansMatchOld(t *testing.T) {
	r := rand.New(rand.NewPCG(10, 21))
	pick := func(from ...string) string { return from[r.IntN(len(from))] }
	var spans, late, pregnant int
	for i := range 20000 {
		var evs []bodyTurnEvent
		turns := 1 + r.IntN(14)
		for range r.IntN(24) {
			e := bodyTurnEvent{who: pick("A", "A", "A", "B", ""), turn: r.IntN(turns + 1),
				kind: pick("pregnancy_ended", "pregnancy_ended", "child_named", "child_named", "pregnancy_confirmed", "conception_exposure", "period_start")}
			switch r.IntN(4) {
			case 0: // unknown
			case 1:
				e.day = body.Day{Axis: "calendar", N: r.IntN(5)}
			default:
				e.day = body.Day{Axis: "day", N: r.IntN(5)}
			}
			switch e.kind {
			case "pregnancy_ended":
				e.outcome, e.child = pick("birth", "birth", "birth", "loss", "unknown"), pick("", "", "", "C1", "C2", "A")
			case "child_named":
				e.child = pick("C1", "C2", "C3", "C4", "", "A")
			}
			evs = append(evs, e)
		}
		if r.IntN(4) > 0 { // in story order, as bodyStates gives them
			sort.SliceStable(evs, func(a, b int) bool { return evs[a].turn < evs[b].turn })
		}
		given := slices.Clone(evs)
		want, got := w2lbBirthSpans(evs), bodyBirthSpans(evs)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("history %d: %+v\ngot  %+v\nwant %+v", i, evs, got, want)
		}
		if !slices.Equal(evs, given) {
			t.Fatalf("history %d: the events were changed", i)
		}
		spans += len(got)
		for _, s := range got {
			if s.pregnancyTurn > 0 {
				pregnant++
			}
			if !slices.ContainsFunc(evs, func(e bodyTurnEvent) bool {
				return e.kind == "pregnancy_ended" && e.who == s.mother && e.child == s.child
			}) {
				late++
			}
		}
	}
	if spans < 1000 || late < 1000 || pregnant < 1000 {
		t.Fatalf("fixture: %d spans, %d named later, %d with a pregnancy", spans, late, pregnant)
	}
}

// w2lbObjectProtection is secretObjectProtectionWithOrigins as it was before
// 2.1 Wave 2 (4ecb4e4), verbatim: a record is checked against every boundary
// of its job.
func w2lbObjectProtection(k memory.Known, aware map[string][]memory.KnownAwareness, whoKey func(string) string, publicIDs map[string]string) objectOriginProtector {
	entities := map[string]memory.KnownName{}
	people := map[string]bool{}
	knownNames := map[string]string{}
	idsByName := map[string]string{}
	publicNames := map[string][]string{}
	personNames := map[string][]string{}
	for _, e := range k.Names {
		name := strings.TrimSpace(e.Name)
		knownNames[e.ID] = name
		if id, ok := idsByName[name]; ok && id != e.ID {
			idsByName[name] = "" // A literal name must identify a single entity.
		} else {
			idsByName[name] = e.ID
		}
		if strings.TrimSpace(e.Type) == "" || memory.PersonType(e.Type) {
			people[e.ID] = true
			if name != "" && whoKey(name) == whoKey(e.ID) {
				id := whoKey(e.ID)
				personNames[id] = append(personNames[id], name)
			}
		} else if utf8.RuneCountInString(name) >= 2 {
			entities[e.ID] = e
		}
		if utf8.RuneCountInString(name) >= 2 && whoKey(name) == whoKey(e.ID) {
			id := whoKey(e.ID)
			publicNames[id] = append(publicNames[id], name)
		}
	}
	resolveID := func(ref string) string {
		ref = strings.TrimSpace(ref)
		if _, ok := knownNames[ref]; ok {
			return ref
		}
		return idsByName[ref]
	}
	type boundary struct {
		id         string
		origin     string // its own record (id) or body target, for provenance only
		subjectIDs []string
		objectIDs  []string
		body       string
		pregnancy  bool
		rows       []memory.KnownAwareness
	}
	jobs := map[int64][]boundary{}
	type pregnancyBoundary struct {
		job             int64
		subject         string
		target          string
		row             memory.KnownAwareness
		priorDisclosure int
		episodeAfter    int

		// the episode's start and end turns (end 0: under way), M-10
		episodeStart, episodeEnd int
	}
	var pregnancies []pregnancyBoundary
	memoryJobs := make(map[string]int64, len(k.Memories))
	for _, sec := range k.Memories {
		memoryJobs[sec.ID] = sec.Job
		if sec.Kind != "fact" || len(aware[sec.ID]) == 0 {
			continue
		}
		var rows []memory.KnownAwareness
		turns := fullKnowledgeTurns(aware[sec.ID], whoKey)
		for _, a := range aware[sec.ID] {
			if isAwarenessBoundary(a) && !resolvesBoundary(turns, sec.ID, whoKey(a.Who), a) {
				rows = append(rows, a)
			}
		}
		if len(rows) > 0 {
			objectIDs := awarenessAboutParts(sec.About, knownNames)
			var subjectIDs []string
			if len(objectIDs) == 0 {
				subjectID := resolveID(sec.About)
				subjectIDs = []string{cmp.Or(publicIDs[subjectID], subjectID)}
				// the entity is looked up by the resolved id, as a name
				// about reads (hotfix 1.8.3)
				objectIDs = []string{subjectID}
			} else {
				subjectIDs = make([]string, 0, len(objectIDs))
				for _, id := range objectIDs {
					subjectIDs = append(subjectIDs, cmp.Or(publicIDs[id], id))
				}
			}
			jobs[sec.Job] = append(jobs[sec.Job], boundary{
				id: sec.ID, origin: sec.ID, subjectIDs: subjectIDs, objectIDs: objectIDs, body: sec.Body,
				pregnancy: pregnancyTopic(sec.Body), rows: rows,
			})
		}
	}
	if len(k.BodyBoundaries) > 0 {
		turns, public := pregnancyKnowledgeTurns(k, aware, whoKey)
		for _, body := range k.BodyBoundaries {
			subject := whoKey(body.Who)
			target := pregnancyAwarenessTarget(subject, body.EpisodeID)
			var rows []memory.KnownAwareness
			for _, a := range body.Awareness {
				disclosure := max(public[target], turns[knowledgeCoordinate{target, whoKey(a.Who)}])
				if subject != "" && isAwarenessBoundary(a) && disclosure <= a.Turn {
					pregnancies = append(pregnancies, pregnancyBoundary{body.Job, subject, target, a, disclosure, body.EpisodeAfter, body.EpisodeStart, body.EpisodeEnd})
					rows = append(rows, a)
				}
			}
			if len(rows) > 0 {
				jobs[body.Job] = append(jobs[body.Job], boundary{origin: target, subjectIDs: []string{subject}, pregnancy: true, rows: rows})
			}
		}
	}
	return func(m *memory.KnownMemory, sourceJob int64, own []memory.KnownAwareness, secret bool, origins *[]string) ([]memory.KnownAwareness, bool) {
		boundaries := jobs[sourceJob]
		if len(boundaries) == 0 && len(pregnancies) == 0 {
			return own, secret
		}
		compositeIDs := awarenessAboutParts(m.About, knownNames)
		aboutIDs := compositeIDs
		if len(aboutIDs) == 0 {
			if id := resolveID(m.About); id != "" {
				aboutIDs = []string{id}
			}
		}
		targets := func(who string) bool {
			return slices.ContainsFunc(aboutIDs, func(id string) bool { return id != "" && whoKey(id) == who })
		}
		ownerID := resolveID(m.Owner)
		ownerID = cmp.Or(publicIDs[ownerID], ownerID)
		aboutBase, _, _ := strings.Cut(strings.TrimSpace(m.About), ".")
		aboutJob, aboutMemory := memoryJobs[aboutBase]
		selfOrSameJob := targets(ownerID) || (aboutMemory && aboutJob == m.Job)
		turns := fullKnowledgeTurns(aware[m.ID], whoKey)
		type appliedBoundary struct{ target, viewer, kind string }
		applied := map[appliedBoundary]bool{}
		if pregnancyTopic(m.Body) {
			for _, b := range pregnancies {
				a := b.row
				if b.episodeAfter > 0 && m.Turn <= b.episodeAfter {
					continue
				}
				// M-10: a later record of the same episode ("8주째", a turn
				// after the secret confirmation) stays inside the episode's
				// boundary until it is disclosed; an undisclosed boundary is
				// the only one listed here (disclosure <= a.Turn), and a
				// record after the episode ended is another time's
				laterInEpisode := m.Turn > a.Turn && b.episodeStart <= m.Turn &&
					(b.episodeEnd == 0 || m.Turn <= b.episodeEnd)
				if m.Job != b.job && !laterInEpisode && (m.Turn > a.Turn || a.Turn-m.Turn > 5 ||
					(b.priorDisclosure > 0 && b.priorDisclosure >= m.Turn)) {
					continue
				}
				viewer := whoKey(a.Who)
				// M-13: a joint about naming the subject with another person
				// ("미나,소라") is still about the subject; whose pregnancy
				// each clause is decides (attributedElsewhere), so the second
				// party's boundary is never dropped for the first's
				otherPerson := !targets(b.subject) && slices.ContainsFunc(aboutIDs, func(id string) bool {
					return people[id] && whoKey(id) != b.subject
				})
				attributedElsewhere := pregnancyAttributedElsewhere(m.Body, b.subject, viewer, personNames)
				subjectMatch := false
				switch m.Kind {
				case "fact":
					subjectMatch = targets(b.subject) && !otherPerson && !attributedElsewhere
				case "view":
					otherThirdPerson := !targets(b.subject) && slices.ContainsFunc(aboutIDs, func(id string) bool {
						return people[id] && whoKey(id) != b.subject && whoKey(id) != viewer
					})
					subjectMatch = !otherThirdPerson && !attributedElsewhere && (targets(b.subject) ||
						ownerID == b.subject && (len(aboutIDs) == 0 || targets(viewer)))
				case "event":
					subjectMatch = targets(b.subject) && !otherPerson && !attributedElsewhere
					if !subjectMatch && !otherPerson && !attributedElsewhere && !slices.ContainsFunc(aboutIDs, func(id string) bool { return people[id] }) {
						subjectMatch = slices.ContainsFunc(publicNames[b.subject], func(name string) bool { return mentions(m.Body, name) })
						if r := m.Roles; r != nil {
							isSubject := func(id string) bool { return whoKey(id) == b.subject }
							subjectMatch = subjectMatch || slices.ContainsFunc(r.Actor, isSubject) || slices.ContainsFunc(r.Target, isSubject)
						}
					}
				}
				isViewer := func(id string) bool { return whoKey(id) == viewer }
				if !subjectMatch || resolvesBoundary(turns, m.ID, viewer, a) ||
					slices.ContainsFunc(m.SeenBy, isViewer) {
					continue
				}
				// M-12: the subject taking part in the scene does not tell her
				// a pregnancy the story says she does not know herself
				selfUnaware := viewer == b.subject && a.Kind == "unaware"
				if r := m.Roles; r != nil && !selfUnaware && (slices.ContainsFunc(r.Actor, isViewer) ||
					slices.ContainsFunc(r.Target, isViewer) || slices.ContainsFunc(r.Speaker, isViewer) ||
					slices.ContainsFunc(r.Listener, isViewer)) {
					continue
				}
				key := appliedBoundary{b.target, viewer, a.Kind}
				if applied[key] {
					continue
				}
				applied[key] = true
				a.Target = m.ID
				own = append(own, a)
				if origins != nil {
					*origins = append(*origins, b.target)
				}
				secret = true
			}
		}
		for _, b := range boundaries {
			if m.ID == b.id {
				continue
			}
			forward := slices.ContainsFunc(b.objectIDs, func(id string) bool {
				object, ok := entities[id]
				return ok && id != "" && (slices.Contains(aboutIDs, id) || strings.Contains(m.Body, object.Name))
			})
			reverse := m.Kind == "fact" && slices.ContainsFunc(aboutIDs, func(id string) bool {
				object, ok := entities[id]
				return ok && mentions(b.body, strings.TrimSpace(object.Name))
			})
			ownerView := sourceJob == m.Job && m.Kind == "view" && ownerID != "" && slices.Contains(b.subjectIDs, ownerID)
			if !forward && !reverse && !ownerView {
				continue
			}
			for _, a := range b.rows {
				viewer := whoKey(a.Who)
				if !forward && !reverse {
					targetsViewer := targets(viewer)
					mentionsViewer := slices.ContainsFunc(publicNames[viewer], func(name string) bool {
						return mentions(m.Body, name)
					})
					linksToBoundary := func(ref string) bool {
						base, _, _ := strings.Cut(ref, ".")
						return b.id != "" && base == b.id
					}
					linked := linksToBoundary(m.At) || (m.Basis != nil &&
						(linksToBoundary(m.Basis.Ref) || slices.ContainsFunc(memory.SourceParts(m.Basis.From), linksToBoundary)))
					topic := (b.pregnancy && pregnancyTopic(m.Body)) || (b.body != "" && strings.Contains(m.Body, b.body))
					if !targetsViewer && !(selfOrSameJob && (linked || (mentionsViewer && topic))) {
						continue
					}
				}
				if b.id == "" && b.pregnancy {
					subject := b.subjectIDs[0]
					if pregnancyTopic(m.Body) && (!targets(subject) && slices.ContainsFunc(aboutIDs, func(id string) bool { return people[id] && whoKey(id) != subject && whoKey(id) != viewer }) || pregnancyAttributedElsewhere(m.Body, subject, viewer, personNames)) {
						continue
					}
					key := appliedBoundary{b.origin, viewer, a.Kind}
					if applied[key] {
						continue
					}
					applied[key] = true
				}
				if resolvesBoundary(turns, m.ID, viewer, a) {
					continue
				}
				a.Target = m.ID
				own = append(own, a)
				if origins != nil {
					*origins = append(*origins, b.origin)
				}
				secret = true
			}
		}
		return own, secret
	}
}

// w2lbSecrets is a made-up chat's records with boundaries on people, things
// and pregnancies.
func w2lbSecrets(r *rand.Rand) memory.Known {
	pick := func(from ...string) string { return from[r.IntN(len(from))] }
	some := func(of int) bool { return r.IntN(of) == 0 }
	var k memory.Known
	k.Names = []memory.KnownName{
		{ID: "N1", Name: "미나", Type: "person"}, {ID: "N2", Name: "소라", Type: "person"}, {ID: "N3", Name: "민재"},
		{ID: "N4", Name: "은빛 열쇠", Type: "thing"}, {ID: "N5", Name: "지하 서고", Type: "place"},
		{ID: "N6", Name: "열쇠", Type: "thing"}, {ID: "N7", Name: " 검은 상자 ", Type: "thing"}, {ID: "N8", Name: "검", Type: "thing"},
		{ID: "N9", Name: "가면", Type: "person"},
	}
	if some(3) { // one name of two people names neither
		k.Names = append(k.Names, memory.KnownName{ID: "N10", Name: "소라", Type: "person"})
	}
	if some(2) {
		k.Relations = append(k.Relations, memory.KnownRelation{ID: "R1", Name: "N9", SameAs: "N1", How: pick("alias", "disguise")})
	}
	person := func() string {
		return pick("N1", "N2", "N3", "N9", "미나", "소라", "민재", "public_narration", "나그네")
	}
	object := func() string { return pick("N4", "N5", "N6", "N7", "N8", "은빛 열쇠", "검은 상자") }
	texts := []string{"미나의 임신은 비밀이다", "소라가 임신했다", "미나는 소라의 임신을 안다", "임신 8주째", "Mina is pregnant", "은빛 열쇠를 숨겼다",
		"지하 서고에 열쇠가 있다", "검은 상자를 열었다", "상자는 비었다", "민재가 문을 닫았다", "가면이 웃었다", "소라는 민재를 믿는다", "뱃속의 아이"}
	count := 6 + r.IntN(14)
	record := func() string { return "M" + strconv.Itoa(1+r.IntN(count)) }
	for i := 1; i <= count; i++ {
		turn := 1 + r.IntN(9)
		m := memory.KnownMemory{ID: "M" + strconv.Itoa(i), Turn: turn, Job: int64(1 + turn/3)}
		m.Kind, m.Body = pick("fact", "fact", "event", "view"), pick(texts...)
		if some(2) {
			m.Body += ". " + pick(texts...)
		}
		m.About = pick("", person(), object(), person()+","+person(), object()+"+"+person(), record(), record()+".1")
		switch m.Kind {
		case "view":
			m.Owner = person()
			if some(2) {
				m.Basis = &memory.Basis{Ref: pick("", record()+".1"), From: pick("", record()+", "+record())}
			}
		case "event":
			if some(2) {
				m.Roles = &memory.Roles{Actor: []string{person()}, Target: []string{person()}, Speaker: []string{person()}, Listener: []string{person()}}
			}
			if some(4) {
				m.SeenBy = memory.Who{person()}
			}
		}
		if some(3) {
			m.At = record()
		}
		k.Memories = append(k.Memories, m)
		for range r.IntN(3) {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: m.ID, Kind: pick("hide_from", "unaware", "hide_from", "knows"),
				Turn: max(1, turn+r.IntN(3)-1), Knows: memory.Knows{Who: person(), Extent: pick("", "", "부분")}})
		}
	}
	for i := range r.IntN(4) {
		turn := 1 + r.IntN(9)
		b := memory.KnownBodyBoundary{Job: int64(1 + turn/3), Who: pick("N1", "N2", "N9", "소라"), EpisodeID: pick("", "E-"+strconv.Itoa(i)), EpisodeStart: turn}
		if some(3) {
			b.EpisodeEnd = turn + r.IntN(4)
		}
		if some(3) {
			b.EpisodeAfter = r.IntN(turn + 1)
		}
		for range 1 + r.IntN(3) {
			b.Awareness = append(b.Awareness, memory.KnownAwareness{Kind: pick("hide_from", "unaware", "hide_from", "knows", "public"), Turn: turn, Knows: memory.Knows{Who: person()}})
		}
		k.BodyBoundaries = append(k.BodyBoundaries, b)
	}
	return k
}

// Finding a job's boundaries by what they are about adds the same rows, in
// the same order and from the same origins, as checking every one of them:
// for each record, read for its own job and for any other.
func TestWave2ObjectProtectionMatchesOld(t *testing.T) {
	objects := map[string]bool{"N4": true, "N5": true, "N6": true, "N7": true, "은빛 열쇠": true, "검은 상자": true}
	var facts, bodies, views, reverse, none int
	for seed := uint64(1); seed <= 1500; seed++ {
		r := rand.New(rand.NewPCG(seed, 18))
		k := w2lbSecrets(r)
		aware := map[string][]memory.KnownAwareness{}
		for _, a := range k.Awareness {
			aware[a.Target] = append(aware[a.Target], a)
		}
		byID := map[string]memory.KnownMemory{}
		for _, m := range k.Memories {
			byID[m.ID] = m
		}
		names := awarenessNames(k)
		publicIDs := awarenessPublicIDs(k, aware, names)
		whoKey := awarenessWhoKey(names, publicIDs)
		was, now := w2lbObjectProtection(k, aware, whoKey, publicIDs), secretObjectProtectionWithOrigins(k, aware, whoKey, publicIDs)
		for i := range k.Memories {
			m := &k.Memories[i]
			for job := int64(0); job <= 5; job++ { // 0 and 5: no record's job
				secret := r.IntN(2) == 0
				var own []memory.KnownAwareness
				if r.IntN(3) == 0 {
					own = append(own, aware[m.ID]...)
				}
				var wantFrom, gotFrom []string
				want, wantSecret := was(m, job, slices.Clone(own), secret, &wantFrom)
				got, gotSecret := now(m, job, slices.Clone(own), secret, &gotFrom)
				if gotSecret != wantSecret || !reflect.DeepEqual(got, want) || !slices.Equal(gotFrom, wantFrom) {
					t.Fatalf("seed %d, job %d, record %+v\ngot  %v %+v from %v\nwant %v %+v from %v", seed, job, *m, gotSecret, got, gotFrom, wantSecret, want, wantFrom)
				}
				if bare, bareSecret := now(m, job, slices.Clone(own), secret, nil); bareSecret != wantSecret || !reflect.DeepEqual(bare, want) {
					t.Fatalf("seed %d, job %d, record %+v: without origins %+v, want %+v", seed, job, *m, bare, want)
				}
				if len(gotFrom) == 0 {
					none++
				}
				for _, from := range gotFrom {
					if m.Kind == "view" {
						views++
					}
					if strings.HasPrefix(from, "body:") {
						bodies++
						continue
					}
					facts++
					if m.Kind == "fact" && objects[m.About] && !strings.ContainsAny(byID[from].About, ",+") && !objects[byID[from].About] {
						reverse++ // only the secret's own text names the object
					}
				}
			}
		}
	}
	if facts < 100 || bodies < 100 || views < 100 || reverse < 20 || none < 100 {
		t.Fatalf("fixture: %d rows from facts, %d from pregnancies, %d on views, %d by the secret's text, %d records with none", facts, bodies, views, reverse, none)
	}
}

// One turn's grant is what the chat's whole set says of it, before and after
// a cancel.
func TestWave2HasGrantMatchesGrants(t *testing.T) {
	db := testDB(t)
	src := func(chat string, n int) memory.Source { return c18Turn(chat, n, "") }
	same := func(when string) {
		t.Helper()
		for _, chat := range []string{"chat:w2-a", "chat:w2-b", "chat:w2-none"} {
			all, err := db.Grants(chat)
			if err != nil {
				t.Fatal(err)
			}
			for turn := 0; turn <= 6; turn++ {
				if got, err := db.HasGrant(chat, turn); err != nil || got != all[turn] {
					t.Fatalf("%s: %s turn %d: %v %v, the set says %v", when, chat, turn, got, err, all)
				}
			}
		}
	}
	same("no grants")
	if err := db.Grant("chat:w2-a", []memory.Source{src("chat:w2-a", 1), src("chat:w2-a", 3)}); err != nil {
		t.Fatal(err)
	}
	if err := db.GrantColdStart("chat:w2-a", []memory.Source{src("chat:w2-a", 4), src("chat:w2-a", 5)}); err != nil {
		t.Fatal(err)
	}
	if err := db.Grant("chat:w2-b", []memory.Source{src("chat:w2-b", 2)}); err != nil {
		t.Fatal(err)
	}
	same("granted")
	if got, err := db.HasGrant("chat:w2-a", 4); err != nil || !got {
		t.Fatalf("turn 4 was asked for: %v %v", got, err)
	}
	if n, err := db.DropColdStartGrants("chat:w2-a", func(turn int) bool { return turn == 5 }); err != nil || n != 1 {
		t.Fatalf("cancel: %d %v", n, err)
	}
	same("cancelled")
	for turn, want := range map[int]bool{1: true, 4: false, 5: true} {
		if got, err := db.HasGrant("chat:w2-a", turn); err != nil || got != want {
			t.Fatalf("after the cancel, turn %d: %v %v", turn, got, err)
		}
	}
}

// A person's settings from the rows read at once are those a lookup of her
// own gives: her own, a merged name's (the first by name), the defaults, and
// a row that cannot be read.
func TestWave2BodySettingsReadAtOnce(t *testing.T) {
	db := testDB(t)
	const chat = "chat:w2-settings"
	if _, err := db.bodySeed(chat); err != nil {
		t.Fatal(err)
	}
	for i, who := range []string{"N7", "N5", "N3", "N1"} {
		if err := db.SetBodyPerson(chat, body.Person{Who: who, Spec: body.DefaultSpec(), Ref: body.Day{Axis: "day", N: i + 1}, Traits: body.Traits{Tracking: "on"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.sql.Exec(`INSERT INTO body_settings (session_key, who, spec) VALUES (?,'N8','{')`, chat); err != nil {
		t.Fatal(err)
	}
	canon := map[string]string{"N5": "N9", "N7": "N9", "N3": "N1", "N8": "N6"}
	kept, err := db.keptBodySettings(chat)
	if err != nil {
		t.Fatal(err)
	}
	for who, wantOwner := range map[string]string{"N1": "N1", "N3": "N3", "N9": "N5", "N4": "N4", "N6": "N8", "N8": "N8"} {
		want, owner, wantErr := db.bodyPersonAs(chat, who, canon)
		got, gotOwner, gotErr := kept.personAs(who, canon)
		if gotOwner != owner || owner != wantOwner || !reflect.DeepEqual(got, want) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Errorf("%s: got %+v of %s (%v), want %+v of %s (%v)", who, got, gotOwner, gotErr, want, owner, wantErr)
		}
		if unreadable := wantOwner == "N8"; (gotErr != nil) != unreadable {
			t.Errorf("%s: error %v", who, gotErr)
		}
	}
}

// Body reads split over several statements give what one statement gives,
// in the same order, also where a job of one batch hides or tells what a job
// of another records.
func TestWave2BodyReadsInBatches(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:w2-batches"
	var turns []memory.Source
	var jobs []int64
	save := func(date, raw string) Items {
		t.Helper()
		src := c18Turn(chat, len(turns)+1, date)
		j, it, _ := a24Save(t, db, src, raw)
		turns, jobs = append(turns, src), append(jobs, j.ID)
		return it
	}
	it := save("2027/01/10", `{"entities":[{"id":"n1","name":"소율","type":"person"},{"id":"n2","name":"민재","type":"person"},`+
		`{"id":"n3","name":"무희","type":"person","same_as":"n1","how":"alias"},{"id":"n4","name":"라온","type":"person","same_as":"n2","how":"true_name"},`+
		`{"id":"n5","name":"하린","type":"person"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"profile","who":"n5","sex":"female"},{"kind":"period_start","who":"n5"}]}`)
	_, ids := p17Names(it)
	hidden := ""
	for _, rel := range it.Relations {
		if rel.Name == ids["라온"] {
			hidden = rel.ID
		}
	}
	if len(it.Relations) != 2 || hidden == "" {
		t.Fatalf("fixture: %+v", it)
	}
	it = save("2027/03/01", `{"memories":[{"id":"m1","kind":"fact","about":"`+ids["소율"]+`","body":"임신을 확인했다","hide_from":["`+ids["민재"]+`"],"q":"장면"},`+
		`{"id":"m2","kind":"fact","about":"`+ids["하린"]+`","body":"임신 사실을 들었다","unaware":["`+ids["민재"]+`"],"q":"장면"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"`+ids["무희"]+`","visibility":"private"},{"kind":"pregnancy_confirmed","who":"`+ids["하린"]+`","visibility":"private"}]}`)
	if len(it.Memories) != 2 {
		t.Fatalf("fixture: %+v", it)
	}
	save("2027/03/10", `{"memories":[{"ref":"`+it.Memories[0].ID+`","knows":[{"who":"`+ids["민재"]+`"}],"q":"장면"}]}`)
	save("2027/10/12", `{"entities":[{"id":"c","name":"아이","type":"person"}],"body_events":[{"kind":"pregnancy_ended","who":"`+ids["소율"]+`","outcome":"birth","child":"c","visibility":"public"}]}`)
	save("2027/12/03", `{"body_events":[{"kind":"profile","who":"`+ids["소율"]+`","sex":"female","species":"악마"}]}`)
	if links, err := db.bodyIdentities(jobs); err != nil || len(links) != 2 {
		t.Fatalf("fixture: before it is hidden: %+v %v", links, err)
	}
	if _, err := db.sql.Exec(`INSERT INTO awareness (session_key, job_id, target, kind, who, part, q) VALUES (?,?,?,'hide_from',?,'','')`, chat, jobs[3], hidden, ids["하린"]); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()

	var scope []memory.ScopedTurn
	for _, s := range turns {
		scope = append(scope, memory.ScopedTurn{Source: s, Confirmed: true})
	}
	back := slices.Clone(jobs) // story order is not the ids' order
	slices.Reverse(back)
	type reading struct {
		Jobs             []int64
		Profiles         [2][]profileRow
		Links            [2][]bodyLink
		Told             [2][]string
		People           map[string]bool
		States, Screen   []body.State
		Untracked        []BodyCandidate
		ScopeIDs         []string
		LatestMade       bool
		LatestMadeSource memory.Source
	}
	read := func() reading {
		t.Helper()
		var out reading
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		var err error
		out.Jobs, err = db.scopeJobs(scope)
		must(err)
		merged, err := db.bodyPeople(jobs)
		must(err)
		for i, order := range [][]int64{jobs, back} {
			out.Profiles[i], err = db.bodyProfiles(order)
			must(err)
			out.Links[i], err = db.bodyIdentities(order)
			must(err)
			must(db.pregnancyAwareness(order, func(j int64) int { return slices.Index(order, j) + 1 },
				func(id string) string { return canonicalBodyID(id, merged) },
				func(job int64, who string, rows []body.Aware) {
					out.Told[i] = append(out.Told[i], fmt.Sprintf("%d %s %+v", slices.Index(jobs, job)+1, who, rows))
				}))
		}
		out.ScopeIDs, _, err = db.scopePersonIDs(back, merged)
		must(err)
		out.People, err = db.bodyPeopleInScope(jobs, merged)
		must(err)
		out.States, err = db.BodyStates(chat, scope)
		must(err)
		out.Screen, err = db.BodyScreenStates(chat, scope)
		must(err)
		out.Untracked, err = db.UntrackedBodyPeople(chat, scope, nil)
		must(err)
		out.LatestMade, out.LatestMadeSource, err = db.latestReply(scope)
		must(err)
		return out
	}
	read() // the first reads draw and keep the models' starts and results
	read()
	want := read()
	if !slices.Equal(want.Jobs, jobs) || len(want.Profiles[0]) != 3 || len(want.States) == 0 || !want.LatestMade {
		t.Fatalf("fixture: %+v", want)
	}
	if len(want.Links[0]) != 1 || want.Links[0][0].name != ids["무희"] {
		t.Fatalf("the hidden relation joins nothing: %+v", want.Links[0])
	}
	if len(want.Told[0]) != 2 || !strings.Contains(strings.Join(want.Told[0], "\n"), "Kind:knows Who:"+ids["민재"]+" Turn:3") {
		t.Fatalf("fixture: who knows: %q", want.Told[0])
	}
	size := inBatch
	t.Cleanup(func() { inBatch = size })
	for _, n := range []int{1, 2, 3, 4} {
		inBatch = n
		if got := read(); !reflect.DeepEqual(got, want) {
			t.Fatalf("in batches of %d:\ngot  %+v\nwant %+v", n, got, want)
		}
	}
}
