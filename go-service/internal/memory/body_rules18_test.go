package memory

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
)

// 1.8 S4: the single critic prompt edit asks for a profile's stage, the
// constitution and body_load observations and a failed contraception as
// none, in the body package's own words; the fields are read as given.
func TestBodyRules18(t *testing.T) {
	for _, want := range []string{
		"profile, constitution, body_load. who is",
		`"stage":"child|adult"`,
		"When the text says the contraception failed (a torn condom, a missed pill, a slipped ring), contraception is none.",
		`{"kind":"constitution","who":"","trait":"","level":"","q":""}`,
		`{"kind":"body_load","who":"","load":"strain|injury|rest","when":"","scope":"","q":""}`,
		"- constitution: only when THIS TURN states a person's recurring body trait",
		"- body_load: only when THIS TURN tells significant physical strain, an injury or deliberate rest during the person's pregnancy (never ordinary daily activity)",
		"stage: child only when the text states the person is actually a child or infant (not a nickname for an adult); adult only when it states a child has grown up; empty otherwise.",
		`"level":"","q":""} (no when or scope); trait`,
		"nausea (pregnancy nausea)",
		"fertility (the person's own established fertility) with usual",
		"fragility (a frail or sickly body) with none",
	} {
		if !strings.Contains(BodyRules, want) {
			t.Errorf("BodyRules lacks %q", want)
		}
	}
	// every trait and level the prompt offers is one the body model reads,
	// and the prompt lists them all (the tables are the body package's)
	var line string
	for _, l := range strings.Split(BodyRules, "\n") {
		if strings.HasPrefix(l, "- constitution:") {
			line = l
		}
	}
	pairs := map[string][]string{
		"cramps": {"none", "mild", "moderate", "severe"}, "premenstrual": {"none", "mild", "moderate", "severe"},
		"nausea": {"none", "mild", "moderate", "severe"}, "pregnancy_discomfort": {"none", "mild", "moderate", "severe"},
		"recovery_speed": {"fast", "usual", "slow"}, "fertility": {"usual", "subfertile", "infertile"}, "fragility": {"none", "mild", "marked"},
	}
	for trait, levels := range pairs {
		if !strings.Contains(line, trait) {
			t.Errorf("constitution line lacks trait %s", trait)
		}
		for _, lv := range levels {
			if !strings.Contains(line, lv) || !body.ValidConstitution(trait, lv) {
				t.Errorf("trait %s level %s: in prompt %v, valid %v", trait, lv, strings.Contains(line, lv), body.ValidConstitution(trait, lv))
			}
		}
	}
	for _, bad := range [][2]string{{"cramps", "strong"}, {"fertility", "severe"}, {"headache", "mild"}, {"feeding", "formula"}, {"recovery_speed", "none"}} {
		if body.ValidConstitution(bad[0], bad[1]) {
			t.Errorf("%v accepted", bad)
		}
	}
	for _, l := range []string{"strain", "injury", "rest"} {
		if !body.ValidLoad(l) {
			t.Errorf("load %s refused", l)
		}
	}
	if body.ValidLoad("running") || body.ValidLoad("") {
		t.Error("an unknown load accepted")
	}
	r, notes := Parse(`{"memories":[],"body_events":[{"kind":"constitution","who":"n1","trait":"cramps","level":"severe","q":"x"},{"kind":"body_load","who":"n1","load":"rest","q":"y"},{"kind":"profile","who":"n2","sex":"female","stage":"child"}]}`)
	if len(notes) > 0 || len(r.BodyEvents) != 3 || r.BodyEvents[0].Trait != "cramps" || r.BodyEvents[0].Level != "severe" || r.BodyEvents[1].Load != "rest" || r.BodyEvents[2].Stage != "child" {
		t.Fatalf("%+v %v", r.BodyEvents, notes)
	}
}
