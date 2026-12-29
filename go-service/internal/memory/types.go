// Package memory holds the AC2 memory items (generation contract v2) as the
// model writes them and as Go stores them.
//
// The model writes temporary ids (n1, m1, s1, l1) for new items and refers
// to stored items by the persistent ids it was shown: names N<n>, memories
// M<n>, event effects M<n>.<k>, identity relations R<n>, scenes S<n>,
// links L<n>. Go issues every persistent id.
package memory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Output is one generation response (one confirmed turn).
type Output struct {
	ElapsedDays ElapsedDays `json:"elapsed_days"`
	// StoryDate is the story's date the turn's text states (a date the
	// backend cannot read is read by the critic); read only when no chat
	// variable or text date the backend reads gives the turn's date.
	StoryDate string   `json:"story_date,omitempty"`
	Entities  []Entity `json:"entities,omitempty"`
	Memories  []Memory `json:"memories,omitempty"`
	Scenes    []Scene  `json:"scenes,omitempty"`
	Links     []Link   `json:"links,omitempty"`
	// BodyEvents are written only when body tracking is on (1.0 E09/E10).
	BodyEvents []BodyEvent `json:"body_events,omitempty"`
	// Boundaries and Closed are lists of their own (1.3): who does not know
	// or must not be told what, and the open records this turn ended. Fold
	// reads them into the items above; nothing else stores them.
	Boundaries []Boundary `json:"boundaries,omitempty"`
	Closed     []Closed   `json:"closed,omitempty"`
}

// Boundary is one line of who knows, does not know or must not be told
// something (1.3). On names the item or name that holds the thing (an id of
// this answer or of KNOWN); with no such item, What says it in one sentence
// and Whose names whom it is about.
type Boundary struct {
	On    string `json:"on,omitempty"`
	What  string `json:"what,omitempty"`
	Whose string `json:"whose,omitempty"`
	// Knows keeps each knower's details (via, extent, part, from, ref) as
	// written: a partial knower read as a bare name became full knowledge
	// (M-01).
	Knows    KnowsList `json:"knows,omitempty"`
	Unaware  Who       `json:"unaware,omitempty"`
	HideFrom Who       `json:"hide_from,omitempty"`
	Q        string    `json:"q,omitempty"`
}

// Closed is an open record (an obligation, a shared goal, a question) this
// turn ended (1.3): Ref is its KNOWN id, How says how it ended.
type Closed struct {
	Ref    string `json:"ref,omitempty"`
	Status string `json:"status,omitempty"`
	How    string `json:"how,omitempty"`
	Q      string `json:"q,omitempty"`
}

// BodyEvent is a body fact the turn's text states about a person (AC1
// body_events): kind is period_start | pregnancy_confirmed |
// pregnancy_ended | recovery_started | recovery_ended | conception_exposure,
// or profile: the person's established sex and species (1.1, AC1
// character_deltas appearance gender/species).
// Who and partners are name ids. When is the time the text gives (empty:
// this turn); scope is flashback | planned | hypothetical for an event that
// is not happening now. The model never gives probabilities.
type BodyEvent struct {
	Kind       string         `json:"kind"`
	Who        string         `json:"who"`
	When       string         `json:"when,omitempty"`
	Scope      string         `json:"scope,omitempty"`
	Visibility string         `json:"visibility,omitempty"` // public | private
	Partners   []string       `json:"partners,omitempty"`
	Exposure   *BodyExposure  `json:"exposure,omitempty"`
	Paternity  *BodyPaternity `json:"paternity,omitempty"`
	// Outcome of a pregnancy_ended: birth | loss | unknown (1.1: a birth
	// needs a long recovery)
	Outcome string `json:"outcome,omitempty"`
	// Child is the child a birth brings, when the text names it (1.1: the
	// mother and the father of a child are kept)
	Child string `json:"child,omitempty"`
	// Sex (female | male | other) and Species of a profile
	Sex     string `json:"sex,omitempty"`
	Species string `json:"species,omitempty"`
	// Stage of a profile: child | adult (1.8 ⑤; read when given, a child
	// is not given a cycle or a pregnancy model)
	Stage string `json:"stage,omitempty"`
	// Trait and Level of a constitution observation (1.8 ④)
	Trait string `json:"trait,omitempty"`
	Level string `json:"level,omitempty"`
	// Load of a body_load observation during pregnancy (1.8 ⑧): strain | injury | rest
	Load string `json:"load,omitempty"`
	// Knows, Unaware and HideFrom are who the text shows knowing, not
	// knowing or to be kept from a pregnancy itself (1.7; not the father:
	// that is Paternity.Unaware), as a memory's awareness is written
	Knows    KnowsList `json:"knows,omitempty"`
	Unaware  Who       `json:"unaware,omitempty"`
	HideFrom Who       `json:"hide_from,omitempty"`
	Q        string    `json:"q,omitempty"`
}

// BodyExposure is how the text describes a conception exposure.
type BodyExposure struct {
	Classification string `json:"classification,omitempty"`        // potentially_conceiving | not_potentially_conceiving | unknown
	Compatibility  string `json:"partner_compatibility,omitempty"` // compatible | incompatible | unknown
	Contraception  string `json:"contraception,omitempty"`         // none | present (unknown, as before 1.1, reads as none)
	Method         string `json:"method,omitempty"`                // condom | pill | withdrawal | iud | implant | injection | patch | magic | other, when present
}

// BodyPaternity is the parentage the text establishes for a pregnancy.
type BodyPaternity struct {
	Status     string   `json:"status,omitempty"` // confirmed | candidates | unknown
	Candidates []string `json:"candidates,omitempty"`
	// Unaware are the people the text shows not knowing who the father is
	// (the mother herself among them): the father is their secret (1.1)
	Unaware []string `json:"unaware,omitempty"`
	// Learns are the people the text shows learning who the father is: the
	// secret is no longer theirs (1.1)
	Learns []string `json:"learns,omitempty"`
}

// ElapsedDays is the critic's turn-level passage of whole story days.
// An absent or unreadable value is zero and never invalidates memory items.
type ElapsedDays int64

func (d *ElapsedDays) UnmarshalJSON(b []byte) error {
	var n int64
	if json.Unmarshal(b, &n) != nil || n < 0 {
		n = 0
	}
	*d = ElapsedDays(n)
	return nil
}

// StandingFlag marks an obligation that survives individual occurrences.
type StandingFlag bool

func (s *StandingFlag) UnmarshalJSON(b []byte) error {
	var enabled bool
	if json.Unmarshal(b, &enabled) != nil {
		var word string
		if json.Unmarshal(b, &word) == nil {
			word = strings.ToLower(strings.TrimSpace(word))
			enabled = word == "true" || word == "yes"
		}
	}
	*s = StandingFlag(enabled)
	return nil
}

// Awareness is who knows what, and what may be disclosed to whom. It can be
// attached to any memory, name, identity relation or link. unaware is
// knowledge (someone does not know); hide_from is a disclosure policy; they
// are kept apart.
type Awareness struct {
	Knows    KnowsList `json:"knows,omitempty"`
	Unaware  Who       `json:"unaware,omitempty"`
	HideFrom Who       `json:"hide_from,omitempty"`
	AllowTo  Who       `json:"allow_to,omitempty"`
}

// KnowsList is the knowers of an item. The model may write one person ("N2"),
// one object ({"who":"N2","extent":"부분"}) or a list of either; each reads
// as the same list, every detail kept (M-01: a single object was dropped
// whole as a shape error, and its partial extent with it).
type KnowsList []Knows

func (l *KnowsList) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if bytes.Equal(trimmed, []byte("null")) {
		*l = nil
		return nil
	}
	if len(trimmed) > 0 && (trimmed[0] == '"' || trimmed[0] == '{') {
		var one Knows
		if err := json.Unmarshal(trimmed, &one); err != nil {
			return err
		}
		if one.Who == "" {
			*l = KnowsList{}
			return nil
		}
		*l = KnowsList{one}
		return nil
	}
	var many []Knows
	if err := json.Unmarshal(trimmed, &many); err != nil {
		return err
	}
	*l = KnowsList(many)
	return nil
}

// Partial reports a knower who knows only part of the thing, by hearsay
// short of certainty, or by guess: such a row never counts as knowing it
// whole (M-01). An explicit whole extent ("전부") keeps a named part full.
func (k Knows) Partial() bool {
	switch strings.ToLower(strings.TrimSpace(k.Via)) {
	case "추측", "추정", "짐작", "의심", "guess", "guessed", "speculation", "suspect", "suspected", "inferred", "rumor", "rumour", "소문":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(k.Extent)) {
	case "부분", "일부", "부분적", "일부분", "partial", "partially", "incomplete", "fragment", "vague", "part", "some":
		return true
	case "전부", "전체", "모두", "완전", "full", "all", "whole", "complete", "entire":
		return false
	}
	return k.Extent != "" || strings.TrimSpace(k.Part) != ""
}

type Knows struct {
	Who    string `json:"who"`
	Via    string `json:"via,omitempty"`    // 직접 | 전언 | 추측
	From   string `json:"from,omitempty"`   // who told them
	Extent string `json:"extent,omitempty"` // 전부 | 부분
	Part   string `json:"part,omitempty"`   // which part, when partial
	Ref    string `json:"ref,omitempty"`    // evidence (event or utterance)
	Q      string `json:"q,omitempty"`
}

// UnmarshalJSON reads a person reference or an object with knowledge details.
func (k *Knows) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if bytes.Equal(trimmed, []byte("null")) {
		*k = Knows{}
		return nil
	}
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*k = Knows{Who: s}
		return nil
	}

	type plain Knows
	var p plain
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return err
	}
	if p.Who == "" {
		var alt struct {
			Name json.RawMessage `json:"name"`
		}
		if err := json.Unmarshal(trimmed, &alt); err != nil {
			return err
		}
		if alt.Name != nil {
			if bytes.Equal(alt.Name, []byte("null")) {
				return fmt.Errorf("knows name must be a string")
			}
			if err := json.Unmarshal(alt.Name, &p.Who); err != nil {
				return err
			}
		}
	}
	*k = Knows(p)
	return nil
}

// Entity is a new name. same_as/how/relation state an identity relation
// recorded for this turn only; it is never re-applied by name later.
type Entity struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"` // person | place | thing | group
	Q        string `json:"q,omitempty"`
	SameAs   string `json:"same_as,omitempty"`
	How      string `json:"how,omitempty"`      // alias | disguise | true_name
	Relation string `json:"relation,omitempty"` // temp id of the identity relation
	Awareness
}

// Memory is one event, fact or view, or a re-mention ({ref, q}).
type Memory struct {
	// a re-mention or an awareness update of a stored item
	Ref string `json:"ref,omitempty"`

	ID          string `json:"id,omitempty"`
	Kind        string `json:"kind,omitempty"` // event | fact | view
	InvalidKind bool   `json:"invalid_kind,omitempty"`
	Body        string `json:"body,omitempty"`
	Q           string `json:"q,omitempty"`
	// Imp is 0..10; nil is "not judged", which differs from 0
	Imp   *float64 `json:"imp,omitempty"`
	At    string   `json:"at,omitempty"`
	Was   Refs     `json:"was,omitempty"`
	Scene string   `json:"scene,omitempty"`

	// event
	Roles     *Roles   `json:"roles,omitempty"`
	Time      string   `json:"time,omitempty"`
	Effects   []Effect `json:"effects,omitempty"`
	EffectSeq int      `json:"effect_seq,omitempty"`
	Outcome   string   `json:"outcome,omitempty"` // attempt | success | partial | failed | interrupted | cancelled; empty = not recorded
	Setting   string   `json:"setting,omitempty"`
	SeenBy    Who      `json:"seen_by,omitempty"`

	// fact
	About    string       `json:"about,omitempty"`
	Slot     string       `json:"slot,omitempty"`
	Mode     string       `json:"mode,omitempty"`
	To       Who          `json:"to,omitempty"` // one or several (a shared goal's members)
	Scope    string       `json:"scope,omitempty"`
	Terms    string       `json:"terms,omitempty"`
	Status   string       `json:"status,omitempty"`
	Standing StandingFlag `json:"standing,omitempty"`

	// view (About is shared with fact)
	Owner     string  `json:"owner,omitempty"`
	Aspect    string  `json:"aspect,omitempty"` // belief | memory | interpretation | emotion | motive | goal | intent
	Basis     *Basis  `json:"basis,omitempty"`
	Affect    *Affect `json:"affect,omitempty"`
	Expressed string  `json:"expressed,omitempty"`
	Differs   string  `json:"differs,omitempty"` // yes | no | unknown
	// Unlike names the view of another person, or the event or fact, this
	// view departs from (1.3: two people take the same event differently)
	Unlike Refs `json:"unlike,omitempty"`

	Awareness
}

// Roles of an event: the giver is the actor, the receiver the target.
type Roles struct {
	Actor    []string `json:"actor,omitempty"`
	Target   []string `json:"target,omitempty"`
	Object   []string `json:"object,omitempty"`
	Place    []string `json:"place,omitempty"`
	Speaker  []string `json:"speaker,omitempty"`
	Listener []string `json:"listener,omitempty"`
}

// Effect is one change an event caused: a value change or an obligation
// status change. Go gives each effect its own reference (M<n>.<k>).
type Effect struct {
	// How retains closure evidence without changing the carrier's prose or exposure.
	How       string `json:"how,omitempty"`
	EffectUID int    `json:"effect_uid,omitempty"`
	About     string `json:"about,omitempty"`
	Slot      string `json:"slot,omitempty"`
	Before    string `json:"before,omitempty"`
	Value     string `json:"value,omitempty"`
	Delta     string `json:"delta,omitempty"`
	Was       Refs   `json:"was,omitempty"`
	Status    string `json:"status,omitempty"`
}

// UnmarshalJSON reads before, value and delta written as a string or a
// number; a number is kept as written ("before": 65 is "65").
func (e *Effect) UnmarshalJSON(b []byte) error {
	type plain Effect
	v := struct {
		*plain
		Before scalar `json:"before,omitempty"`
		Value  scalar `json:"value,omitempty"`
		Delta  scalar `json:"delta,omitempty"`
	}{plain: (*plain)(e)}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	e.Before, e.Value, e.Delta = string(v.Before), string(v.Value), string(v.Delta)
	return nil
}

// scalar is a string, or a number kept as its JSON text.
type scalar string

func (s *scalar) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*s = scalar(one)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*s = scalar(n.String())
	return nil
}

type Basis struct {
	Via        string `json:"via,omitempty"`  // 경험 | 전언 | 추론 | 소문 | 기억 | 내면 서술
	From       string `json:"from,omitempty"` // the source the person claims
	Ref        string `json:"ref,omitempty"`
	Confidence string `json:"confidence,omitempty"`
}

// UnmarshalJSON reads a basis written as an object, or as a string naming
// only the way the person knows it ("basis": "경험" is via 경험); its from
// is one source or a list.
func (b *Basis) UnmarshalJSON(raw []byte) error {
	var via string
	if json.Unmarshal(raw, &via) == nil {
		*b = Basis{Via: via}
		return nil
	}
	type plain Basis
	v := struct {
		*plain
		From Who `json:"from,omitempty"`
	}{plain: (*plain)(b)}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	// the source may be written as a list ("from": ["N83"]); 2026-10-30 a
	// list dropped the whole basis of two views
	b.From = strings.Join(v.From, ",")
	return nil
}

// SourceParts are the sources a basis names: a list in the response is kept
// joined ("n1,n2"), and each part is its own reference.
func SourceParts(from string) []string {
	var out []string
	for _, p := range strings.Split(from, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// MapSource applies f to each source of a basis and keeps the text between
// them as it was.
func MapSource(from string, f func(string) string) string {
	parts := strings.Split(from, ",")
	for i, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			parts[i] = strings.Replace(p, t, f(t), 1)
		}
	}
	return strings.Join(parts, ",")
}

// aboutSeparators join the several subjects one about may name ("N2,N3",
// "N2+N3").
const aboutSeparators = ",+"

// CompositeAbout reports whether about names several subjects.
func CompositeAbout(about string) bool {
	return strings.ContainsAny(about, aboutSeparators)
}

// SplitAbout lists the subjects an about names: a composite about gives each
// trimmed, non-empty part once, in written order ("N2+N3,N2" is N2, N3); a
// single one (or "") is returned as written. KNOWN, search and history read
// the members of a joint effect through it, so each member is found and none
// twice (M-64).
func SplitAbout(about string) []string {
	if !CompositeAbout(about) {
		if about == "" {
			return nil
		}
		return []string{about}
	}
	var out []string
	for _, p := range strings.FieldsFunc(about, func(r rune) bool { return strings.ContainsRune(aboutSeparators, r) }) {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// AboutMembers is SplitAbout for a caller that matches members: the subjects
// an about names, each once; nil for "".
func AboutMembers(about string) []string { return SplitAbout(strings.TrimSpace(about)) }

// MapAboutParts applies f to each part of a composite about, giving the
// part's position among the raw segments, and keeps the separators and the
// space around each part as written. A single about is not split: f gets
// it whole at position -1.
func MapAboutParts(about string, f func(i int, part string) string) string {
	if !CompositeAbout(about) {
		if about == "" {
			return about
		}
		return f(-1, about)
	}
	var b strings.Builder
	start, i := 0, 0
	emit := func(seg string) {
		if t := strings.TrimSpace(seg); t != "" {
			seg = strings.Replace(seg, t, f(i, t), 1)
		}
		b.WriteString(seg)
		i++
	}
	for k, r := range about {
		if strings.ContainsRune(aboutSeparators, r) {
			emit(about[start:k])
			b.WriteRune(r)
			start = k + len(string(r))
		}
	}
	emit(about[start:])
	return b.String()
}

// MapAbout applies f to each subject an about names (MapSource for about):
// a single about is f(about), a composite one keeps its separators.
func MapAbout(about string, f func(string) string) string {
	return MapAboutParts(about, func(_ int, p string) string { return f(p) })
}

type Affect struct {
	Intensity   string `json:"intensity,omitempty"`
	Persistence string `json:"persistence,omitempty"` // 순간 | 남음 | 누적 태도
}

// Scene marks a scene opening, continuing or closing.
type Scene struct {
	ID     string `json:"id,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Change string `json:"change,omitempty"` // open | continue | close
	Title  string `json:"title,omitempty"`
	Q      string `json:"q,omitempty"`
}

// Link is a meaning link the model read in the text.
type Link struct {
	ID   string `json:"id,omitempty"`
	From string `json:"from"`
	Rel  string `json:"rel"` // causes | condition_of | changes | fulfills | recalls | contradicts | same_fact
	To   string `json:"to"`
	Q    string `json:"q,omitempty"`
	Awareness
}

// Refs is one reference or several; the model may write either.
type Refs []string

func (r *Refs) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		if one != "" {
			*r = Refs{one}
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*r = many
	return nil
}

// Who is a list of people (ids or names). The model may write one name, a
// list of names, or a list of objects naming the person ("who" or "name");
// each gives the same list. Anything else is a shape error.
type Who []string

func (w *Who) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		if one != "" {
			*w = Who{one}
		}
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(b, &items); err != nil {
		if trimmed := bytes.TrimSpace(b); len(trimmed) != 0 && trimmed[0] == '{' {
			items = []json.RawMessage{trimmed}
		} else {
			return err
		}
	}
	out := Who{}
	for _, it := range items {
		var s string
		if json.Unmarshal(it, &s) == nil {
			out = append(out, s)
			continue
		}
		var o struct {
			Who  string `json:"who"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(it, &o); err != nil || (o.Who == "" && o.Name == "") {
			return fmt.Errorf("not a person: %s", string(it))
		}
		if o.Who != "" {
			out = append(out, o.Who)
		} else {
			out = append(out, o.Name)
		}
	}
	*w = out
	return nil
}
