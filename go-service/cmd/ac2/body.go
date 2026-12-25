package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// bodyPerson is a tracked person on the body screen.
type bodyPerson struct {
	Who  string    `json:"who"`
	Name string    `json:"name"`
	Also []string  `json:"also,omitempty"` // the other names read as this person
	Spec body.Spec `json:"spec"`
	// Intensity and Traits are as read and delivered (1.8 ⑫ D4: a pin, else
	// the story, else the draw or the default), the pins kept with Traits
	Intensity *body.Intensity `json:"intensity"`
	Traits    body.Traits     `json:"traits"`
	// Sources: each field's source (manual | story T<n> | drawn | default)
	Sources map[string]string `json:"sources,omitempty"`
	// Excluded: read as a child, her observed facts only (1.8 ⑤)
	Excluded bool         `json:"excluded,omitempty"`
	State    bodyStateOut `json:"state"`
	Facts    []bodyFact   `json:"facts"`
}

type bodyStateOut struct {
	*v2BodyStage
	Now       string            `json:"now,omitempty"`
	Cycle     *body.Cycle       `json:"cycle,omitempty"`
	CycleRef  string            `json:"cycle_ref,omitempty"`
	RefKind   string            `json:"ref_kind,omitempty"`
	Pregnancy *bodyPregnancyOut `json:"pregnancy,omitempty"`
	Births    []bodyBirthOut    `json:"births,omitempty"`
	Recovery  bool              `json:"recovery,omitempty"`
	Lines     []string          `json:"lines"` // as delivered
	// PregnancyNames are the people Pregnancy names by id, as their names
	// (1.11 RP v3 S4-P6: a partner or a viewer who is no card of the screen,
	// a man, was shown as an id only). Read only; Pregnancy is unchanged.
	PregnancyNames   *bodyPregnancyNames    `json:"pregnancy_names,omitempty"`
	CycleWheel       *v2CycleWheel          `json:"cycle_wheel,omitempty"`
	RecoveryProgress *body.RecoveryProgress `json:"recovery_progress,omitempty"`
	CauseUnknown     bool                   `json:"cause_unknown,omitempty"`
}

// bodyPregnancyNames holds each id list of a pregnancy as names, in the same
// order (an id with no name stays the id).
type bodyPregnancyNames struct {
	KnownBy    []string `json:"known_by,omitempty"`
	HiddenFrom []string `json:"hidden_from,omitempty"`
	Unaware    []string `json:"unaware,omitempty"`
	Candidates []string `json:"candidates,omitempty"`
}

// bodyPregnancyOut is a pregnancy on the screen: every field of
// body.Pregnancy under its own key as before (KnownBy, HiddenFrom, Unaware,
// Candidates, ... by id), and beside them the same people as names (1.11
// RP v3 S4-P6, additive): visible_to are the people who know of it.
type bodyPregnancyOut struct {
	*body.Pregnancy
	SinceText         string   `json:"since_text"`
	BirthDayText      string   `json:"birth_day_text,omitempty"`
	GestWeek          int      `json:"gest_week,omitempty"`
	Trimester         string   `json:"trimester,omitempty"`
	ConfirmedWeeksAgo int      `json:"confirmed_weeks_ago,omitempty"`
	VisibleTo         []string `json:"visible_to,omitempty"`
	HiddenFromNames   []string `json:"hidden_from_names,omitempty"`
	UnawareNames      []string `json:"unaware_names,omitempty"`
	CandidateNames    []string `json:"candidate_names,omitempty"`
}

// pregnancyOut is a pregnancy for the screen (nil for none).
func pregnancyOut(p *body.Pregnancy, now body.Day, name func(string) string) *bodyPregnancyOut {
	if p == nil {
		return nil
	}
	out := &bodyPregnancyOut{Pregnancy: p, SinceText: p.Since.Text()}
	if p.BirthDay.Known() {
		out.BirthDayText = p.BirthDay.Text()
	}
	if p.Stage != "modeled_birth_completed" {
		if w, ok := body.GestWeek(*p, now); ok {
			out.GestWeek = w
			if w > 0 {
				out.Trimester = body.Trimester(w)
			}
		}
		if out.GestWeek == 0 {
			if w, ok := body.ConfirmedWeeksAgo(*p, now); ok {
				out.ConfirmedWeeksAgo = w
			}
		}
	}
	if n := pregnancyNames(p, name); n != nil {
		out.VisibleTo, out.HiddenFromNames, out.UnawareNames, out.CandidateNames = n.KnownBy, n.HiddenFrom, n.Unaware, n.Candidates
	}
	return out
}

type bodyBirthOut struct {
	Day            string   `json:"day"`
	Visibility     string   `json:"visibility"`
	Child          string   `json:"child,omitempty"`
	Mother         string   `json:"mother"`
	Paternity      string   `json:"paternity"`
	ModeledParent  bool     `json:"modeled_parent,omitempty"`
	CandidateNames []string `json:"candidate_names,omitempty"`
	UnawareNames   []string `json:"unaware_names,omitempty"`
}

// birthsOut presents the births latest first, as in the delivered lines.
func birthsOut(st body.State, name func(string) string) []bodyBirthOut {
	if st.Excluded {
		return nil
	}
	var out []bodyBirthOut
	for i := len(st.Births) - 1; i >= 0; i-- {
		b := st.Births[i]
		birth := bodyBirthOut{Day: b.Day.Text(), Visibility: b.Visibility, Mother: name(st.Who), Paternity: b.Paternity, ModeledParent: b.ModeledParent}
		if b.Child != "" {
			birth.Child = name(b.Child)
		}
		for _, id := range b.Candidates {
			birth.CandidateNames = append(birth.CandidateNames, name(id))
		}
		for _, id := range b.Unaware {
			birth.UnawareNames = append(birth.UnawareNames, name(id))
		}
		out = append(out, birth)
	}
	return out
}

// pregnancyNames reads the people of a pregnancy as names (nil for none, or
// for a pregnancy that names nobody).
func pregnancyNames(p *body.Pregnancy, name func(string) string) *bodyPregnancyNames {
	if p == nil {
		return nil
	}
	names := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			out = append(out, name(id))
		}
		return out
	}
	out := bodyPregnancyNames{KnownBy: names(p.KnownBy), HiddenFrom: names(p.HiddenFrom), Unaware: names(p.Unaware), Candidates: names(p.Candidates)}
	if out.KnownBy == nil && out.HiddenFrom == nil && out.Unaware == nil && out.Candidates == nil {
		return nil
	}
	return &out
}

type bodyFact struct {
	ID      int64          `json:"id"`
	Kind    string         `json:"kind"`
	Day     string         `json:"day,omitempty"`
	Scope   string         `json:"scope,omitempty"`
	User    bool           `json:"user"` // recorded on this screen
	Q       string         `json:"q,omitempty"`
	Partner []string       `json:"partners,omitempty"`
	Outcome string         `json:"outcome,omitempty"` // a pregnancy end's: birth | loss | unknown
	Result  *body.Exposure `json:"result,omitempty"`
	// a birth's child, and the father a pregnancy or a birth names with the
	// people who do not know him (1.1)
	Child     string   `json:"child,omitempty"`
	Paternity string   `json:"paternity,omitempty"`
	Fathers   []string `json:"fathers,omitempty"`
	Unaware   []string `json:"unaware,omitempty"`
}

// bodyHandler is the body screen (1.0 E09/E10, AC1's 주기·임신 panel):
//   - GET /body?chat_id= : the switches and every tracked person's state,
//     settings and facts; available_people are the chat's other people,
//     added by a save of tracking on (1.9)
//   - POST /body/settings {"cycle_tracking_enabled","automatic_pregnancy_enabled"}
//   - POST /body/person {"chat_id","who","spec","intensity","traits",
//     "changed","reset"} : a person's model settings, body-change intensity
//     and traits (omitted: the ones kept); "changed" pins the fields edited,
//     "reset" sets fields back (1.8 ⑫)
//   - POST /body/record {"chat_id","who","kind","day"} : a fact the user
//     records (AC1 fact correction); day is a date or "Day N"
//   - POST /body/record/delete {"chat_id","id"} : removes a recorded fact
//     (AC1 undo); facts read from turns change with their turns
func bodyHandler(pipe *pipeline.Pipeline, db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(v)
		}
		if r.Method == http.MethodGet && r.URL.Path == "/body" {
			chat := r.URL.Query().Get("chat_id")
			if chat == "" {
				settingsError(w, 400, "chat_required")
				return
			}
			on, err := db.BodyTracking()
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
			var scope []memory.ScopedTurn
			if err := pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
				storeFailed(w, 500, err)
				return
			}
			// the screen lists the children not tracked too, so tracking can
			// be turned on or back (S6 #1); delivery reads BodyStates
			states, err := db.BodyScreenStates("chat:"+chat, scope)
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
			var refs []string
			for _, st := range states {
				refs = append(refs, st.Refs()...)
			}
			names, err := db.NamesByID(refs)
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
			name := func(id string) string {
				if n, ok := names[id]; ok {
					return n
				}
				return id
			}
			people := []bodyPerson{}
			for _, st := range states {
				// the settings the state was read with (a merged name's too)
				p, err := db.BodyPerson("chat:"+chat, st.Owner)
				if err != nil {
					storeFailed(w, 500, err)
					return
				}
				out := bodyPerson{Who: st.Who, Name: name(st.Who), Spec: p.Spec, Facts: []bodyFact{}, State: bodyStateOut{Now: st.Now.Text(), Cycle: st.Cycle,
					CycleRef: st.CycleRef.Text(), RefKind: st.RefKind, Pregnancy: pregnancyOut(st.Pregnancy, st.Now, name), Births: birthsOut(st, name), Recovery: st.Recovery, Lines: append(append([]string{}, body.Lines([]body.State{st}, name)...), body.TendencyLines([]body.State{st}, name)...)}}
				out.State.PregnancyNames = pregnancyNames(st.Pregnancy, name)
				out.Intensity, out.Traits, out.Excluded = p.Intensity, p.Traits, st.Excluded
				if rd := st.Read; rd != nil {
					out.Intensity, out.Traits, out.Sources = rd.Intensity, rd.Traits, rd.Sources
				}
				if r.URL.Query().Get("view") == "v2" {
					out.State.CycleWheel = cycleWheel(st)
					// a recovery's progress is calculated: a person not tracked
					// shows her observed facts only, as delivery sends them
					if out.Intensity != nil && !st.Excluded {
						out.State.RecoveryProgress = body.RecoveryView(st, *out.Intensity)
					}
					stage := bodyStage(st, out.State.RecoveryProgress)
					out.State.v2BodyStage = &stage
					out.State.CauseUnknown = st.Tendency != nil && st.Tendency.CauseUnknown
				}
				if st.Excluded {
					// not tracked: no intensity and no delivered line on the screen;
					// the stored draw is kept so tracking back on restores it (S6)
					out.Intensity, out.State.Lines = nil, []string{}
				}
				for _, id := range st.Joined {
					out.Also = append(out.Also, name(id))
				}
				for _, f := range st.Facts {
					partners := []string{}
					for _, id := range f.Partners {
						partners = append(partners, name(id))
					}
					fact := bodyFact{ID: f.ID, Kind: f.Kind, Day: f.Day.Text(), Scope: f.Scope, User: f.User, Q: f.Q, Partner: partners, Outcome: f.Outcome, Paternity: f.Paternity}
					if f.Child != "" {
						fact.Child = name(f.Child)
					}
					for _, id := range f.Candidates {
						fact.Fathers = append(fact.Fathers, name(id))
					}
					for _, id := range f.Unaware {
						fact.Unaware = append(fact.Unaware, name(id))
					}
					if f.Kind == "conception_exposure" {
						// a confirmed pregnancy's kept term is not a model result to show
						fact.Result = f.Result
					}
					out.Facts = append(out.Facts, fact)
				}
				people = append(people, out)
			}
			// the people of the chat not on the screen, to add by hand (1.9)
			available := []store.BodyCandidate{}
			if on.Any() {
				var listed []string
				for _, x := range people {
					listed = append(listed, x.Who)
				}
				if available, err = db.UntrackedBodyPeople("chat:"+chat, scope, listed); err != nil {
					storeFailed(w, 500, err)
					return
				}
			}
			bodyChars, tendencyChars, err := db.BodyBudgets()
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
			reply(map[string]any{"cycle_tracking_enabled": on.Cycle, "automatic_pregnancy_enabled": on.Pregnancy, "wait_for_latest_reply": on.WaitLatest, "budget": bodyChars, "tendency_budget": tendencyChars, "default_spec": body.DefaultSpec(), "people": people, "available_people": available})
			return
		}
		if r.Method != http.MethodPost {
			settingsError(w, 405, "method_not_allowed")
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/body") {
		case "/settings":
			var t body.Toggles
			if json.NewDecoder(r.Body).Decode(&t) != nil {
				settingsError(w, 400, "bad_request")
				return
			}
			if db.SetBodyTracking(t) != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			reply(t)
		case "/person":
			var req struct {
				ChatID    string          `json:"chat_id"`
				Who       string          `json:"who"`
				Spec      json.RawMessage `json:"spec"`      // omitted, or a whole valid spec (1.9 W1-Fix-B)
				Intensity *body.Intensity `json:"intensity"` // omitted: the one kept
				Traits    *body.Traits    `json:"traits"`    // omitted: the ones kept (1.8)
				// Changed are the fields edited on the screen (1.8 ⑫): each is
				// pinned with its value given, every other one stays as kept
				// (a value the story observed is shown, never kept). Reset are
				// the fields set back: unpinned, a trait to none, an intensity
				// to the draw, a cycle setting to body.DefaultSpec; the story's
				// observation then reads again. Both omitted: a whole save.
				Changed []string `json:"changed"`
				Reset   []string `json:"reset"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatID == "" || req.Who == "" {
				settingsError(w, 400, "bad_request")
				return
			}
			known := func(fs []string) bool {
				return !slices.ContainsFunc(fs, func(f string) bool { return !slices.Contains(body.TraitFields, f) })
			}
			// an edit that changes no cycle setting reads none from spec (it
			// starts from the ones kept): spec may be omitted then (1.9: the
			// screen's tracking on for a person added by hand)
			isSpec := func(f string) bool {
				var s body.Spec
				return body.CopySpecField(&s, s, f)
			}
			specRead := (req.Changed == nil && req.Reset == nil) || slices.ContainsFunc(req.Changed, isSpec)
			// a spec given, even one the edit does not read, is a whole valid
			// one: {}, null or a spec describing no cycle is refused (1.9
			// W1-Fix-B, review B-06); omitted, the edit reads none from it
			var spec body.Spec
			if raw := bytes.TrimSpace(req.Spec); len(raw) == 0 {
				if specRead {
					settingsError(w, 400, "invalid_body_settings")
					return
				}
			} else if bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &spec) != nil || !spec.Valid() {
				settingsError(w, 400, "invalid_body_settings")
				return
			}
			if (req.Intensity != nil && !req.Intensity.Valid()) || (req.Traits != nil && !req.Traits.Valid()) || !known(req.Changed) || !known(req.Reset) {
				settingsError(w, 400, "invalid_body_settings")
				return
			}
			chatKey := "chat:" + req.ChatID
			// the settings are kept under the name that owns them: a name
			// merged into the person (a name the story says is the same
			// person, 1.1) keeps the model start and intensity chosen with
			// them, and no second copy is kept
			var scope []memory.ScopedTurn
			if err := pipe.WithSession(chatKey, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			// tracking on is kept only for a person of the chat's read scope
			// now (a person name its turns record, or one its body events
			// name), read as the name kept: an id of no one, of a place, a
			// thing or a group, or of another chat is refused (1.9 W1-Fix-B,
			// review B-05)
			if req.Traits != nil && req.Traits.Tracking == "on" {
				ok, err := db.BodyPersonInScope(chatKey, scope, req.Who)
				if err != nil {
					settingsError(w, 500, "store_failed")
					return
				}
				if !ok {
					settingsError(w, 400, "invalid_body_settings")
					return
				}
			}
			owner, err := db.BodyOwner(chatKey, scope, req.Who)
			if err != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			old, err := db.BodyPerson(chatKey, owner)
			if err != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			seed, err := db.BodySeed(chatKey)
			if err != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			// the model start is automatic, never the screen's: it is left
			// unset so SetBodyPerson keeps the one kept when it writes, and
			// a start the model chose while the screen was open is not set
			// back to the one read here (M-92)
			person := body.Person{Who: owner, Spec: spec, Intensity: old.Intensity, Traits: old.Traits}
			if req.Changed == nil && req.Reset == nil {
				// a whole save: what is given replaces what is kept; traits
				// omitted (or given empty) are the ones kept, "pinned":[] is
				// given and clears the last pin
				if req.Intensity != nil {
					person.Intensity = req.Intensity
				}
				if req.Traits != nil && store.TraitsGiven(*req.Traits) {
					person.Traits = *req.Traits
				}
			} else if person.Spec = old.Spec; !editBody(&person, seed, spec, req.Intensity, req.Traits, req.Changed, req.Reset) {
				// an edit starts from the cycle settings kept, not the spec
				// given (review S6 #2: another screen's edit is not overwritten)
				settingsError(w, 400, "invalid_body_settings")
				return
			}
			// review N5: a 1.7 edit is read as pinned only while no intensity
			// field is; once one is pinned, the edits kept unchanged are
			// pinned too, so they are not read as drawn or observed
			if person.Intensity != nil && slices.ContainsFunc(person.Traits.Pinned, func(f string) bool { return slices.Contains(body.IntensityFields, f) }) {
				for _, f := range body.ImplicitEdits(seed, owner, old) {
					if !slices.Contains(req.Reset, f) && !slices.Contains(person.Traits.Pinned, f) && *body.IntensityField(person.Intensity, f) == *body.IntensityField(old.Intensity, f) {
						person.Traits.Pinned = append(person.Traits.Pinned, f)
					}
				}
			}
			if !person.Spec.Valid() {
				settingsError(w, 400, "invalid_body_settings")
				return
			}
			if db.SetBodyPerson(chatKey, person) != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			reply(map[string]any{"status": "ok"})
		case "/record":
			var req struct {
				ChatID string `json:"chat_id"`
				Who    string `json:"who"`
				Kind   string `json:"kind"`
				Day    string `json:"day"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatID == "" || req.Who == "" {
				settingsError(w, 400, "bad_request")
				return
			}
			id, err := db.RecordBodyFact("chat:"+req.ChatID, req.Who, req.Kind, req.Day)
			if err != nil {
				if err == store.ErrBodyFact {
					settingsError(w, 400, "invalid_body_fact")
					return
				}
				settingsError(w, 500, "store_failed")
				return
			}
			reply(map[string]any{"id": id})
		case "/record/delete":
			var req struct {
				ChatID string `json:"chat_id"`
				ID     int64  `json:"id"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatID == "" || req.ID == 0 {
				settingsError(w, 400, "bad_request")
				return
			}
			n, err := db.DeleteBodyFact("chat:"+req.ChatID, req.ID)
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
			if n == 0 {
				settingsError(w, 404, "body_fact_not_found")
				return
			}
			reply(map[string]any{"status": "ok"})
		default:
			settingsError(w, 404, "not_found")
		}
	}
}

// editBody applies a screen's edit to p, the settings kept (1.8 ⑫): each
// changed field takes the value given and is pinned (a trait chosen as none
// is unpinned, read as the story or the default), every other field stays as
// kept; each reset field is unpinned and set back (a trait to none, an
// intensity to the owner's draw, a cycle setting to body.DefaultSpec). A
// cycle setting changed takes its value from spec; the others stay as kept.
// No intensity kept (a child not tracked) stays none unless an intensity
// field is changed or reset (S6 #3). False when a changed field's value is
// not given.
func editBody(p *body.Person, seed string, spec body.Spec, in *body.Intensity, tr *body.Traits, changed, reset []string) bool {
	drawn := body.DrawIntensity(seed, p.Who)
	kept := drawn
	if p.Intensity != nil {
		kept = *p.Intensity
		if kept.Recovery == 0 {
			kept.Recovery = drawn.Recovery // not drawn yet (before 1.1.0-test.6)
		}
	}
	isIntensity := func(f string) bool { return slices.Contains(body.IntensityFields, f) }
	if p.Intensity != nil || slices.ContainsFunc(changed, isIntensity) || slices.ContainsFunc(reset, isIntensity) {
		p.Intensity = &kept
	}
	pins := slices.Clone(p.Traits.Pinned)
	if pins == nil {
		pins = []string{} // given: the last pin is cleared
	}
	pin := func(f string, on bool) {
		pins = slices.DeleteFunc(pins, func(x string) bool { return x == f })
		if on {
			pins = append(pins, f)
		}
	}
	for _, f := range changed {
		switch dst := body.IntensityField(&kept, f); {
		case dst != nil:
			if in == nil {
				return false
			}
			*dst = *body.IntensityField(in, f)
			pin(f, true)
		case tr != nil:
			v := body.TraitValue(*tr, f)
			if t, ok := body.SetTrait(p.Traits, f, v); ok {
				p.Traits = t
				pin(f, v != "")
				continue
			}
			body.CopySpecField(&p.Spec, spec, f) // a cycle setting: its value is the spec given
			pin(f, true)
		default:
			if _, ok := body.SetTrait(p.Traits, f, ""); ok {
				return false
			}
			body.CopySpecField(&p.Spec, spec, f)
			pin(f, true)
		}
	}
	for _, f := range reset {
		pin(f, false)
		if dst := body.IntensityField(&kept, f); dst != nil {
			*dst = *body.IntensityField(&drawn, f)
		} else if t, ok := body.SetTrait(p.Traits, f, ""); ok {
			p.Traits = t
		} else {
			p.Spec, _ = body.ResetSpec(p.Spec, f)
		}
	}
	p.Traits.Pinned = pins
	return true
}
