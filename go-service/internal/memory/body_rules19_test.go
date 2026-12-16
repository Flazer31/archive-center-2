package memory

import (
	"strings"
	"testing"
)

func TestBodyRules19Reminder(t *testing.T) {
	cues, guard, ok := strings.Cut(BodyReminder, "No inference")
	if !ok {
		t.Fatal("missing sex inference guard")
	}
	lines := strings.Split(cues, "\n")
	for _, sex := range []struct {
		label string
		words string
	}{
		{"Female", "she/her/그녀/여자/여성/소녀/여학생/어머니/아내/딸/누나/언니/woman/girl/mother/female student"},
		{"Male", "he/him/그는/그가/그의/남자/남성/소년/남학생/아버지/남편/아들/형/오빠/man/boy/father/male student"},
	} {
		var got []string
		for _, line := range lines {
			if words, found := strings.CutPrefix(line, sex.label+": "); found {
				got = strings.FieldsFunc(words, func(r rune) bool { return r == '/' || r == ',' })
			}
		}
		for i := range got {
			got[i] = strings.TrimSpace(strings.TrimSuffix(got[i], "."))
		}
		if strings.Join(got, "/") != sex.words {
			t.Errorf("%s cues: got %q, want %q", sex.label, got, sex.words)
		}
	}
	// Sex-marked student compounds are cues. Standalone student is neutral.
	unmarked := strings.NewReplacer("female student", "", "male student", "", "여학생", "", "남학생", "").Replace(cues)
	for _, word := range []string{"그 의사", "그 간호사", "그 학생", "그 사람", "의사", "간호사", "학생", "doctor", "nurse", "student"} {
		if strings.Contains(unmarked, word) || !strings.Contains(guard, word) {
			t.Errorf("neutral cue %q must appear only in the guard", word)
		}
	}
	for _, want := range []string{
		`top-level "body_events"`, `{"kind":"profile","who":"<id>","sex":"female|male|other","species":"","stage":"child|adult","q":"<quote>"}`,
		`KNOWN "body"`, "new/corrected sex, non-human species or stage", "omit empty fields",
		"name/clothes/speech style", "determiner 그 (그 의사/그 간호사/그 학생/그 사람)",
		"period_start", "pregnancy_confirmed", "pregnancy_ended", "recovery_started", "recovery_ended",
		"conception_exposure", "emergency_contraception", "child_named", "paternity_learned", "constitution", "body_load",
		"Omit only if THIS TURN has no new/corrected profile or body event",
	} {
		if !strings.Contains(BodyReminder, want) {
			t.Errorf("BodyReminder lacks %q", want)
		}
	}
}

func TestBodyRules19JoinReminders(t *testing.T) {
	if got := JoinReminders("", "  language\n", " \t", "\nbody "); got != "language\nbody" {
		t.Errorf("joined reminders = %q", got)
	}
	if got := JoinReminders(" ", "\t"); got != "" {
		t.Errorf("joined blank reminders = %q", got)
	}
}

// 1.9 W1-B: the profile's sex is read from a pronoun or from a sex-marked
// word for the person (a gendered noun, kinship term, title or role), in the
// story's language, and still never from a name, clothes, speech style or a
// sex-neutral role alone.
func TestBodyRules19Sex(t *testing.T) {
	var line string
	for _, l := range strings.Split(BodyRules, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "sex:") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("BodyRules has no sex line")
	}
	for _, want := range []string{
		"THIS TURN establishes it",
		"she/her/그녀 female", "he/him/그 male",
		"sex-marked word", "in the story's language",
		"gendered noun, kinship term, title or role",
		"여학생", "여자", "어머니", "언니", "girl", "mother", "queen", "female student",
		"남자", "남학생", "boy", "father",
		"also when no pronoun stands next to the name",
		"A name, clothes, speech style or a sex-neutral role", "간호사", "의사", "alone does not",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("sex line lacks %q", want)
		}
	}
	// the neutral roles are given only as the guard, never as sex cues
	guard := line[strings.Index(line, "A name, clothes"):]
	cues := line[:strings.Index(line, "A name, clothes")]
	for _, neutral := range []string{"간호사", "의사", "doctor", "nurse"} {
		if strings.Contains(cues, neutral) || !strings.Contains(guard, neutral) {
			t.Errorf("neutral role %q misplaced", neutral)
		}
	}
	// the female-marked compounds stay cues
	if !strings.Contains(cues, "여학생") || strings.Contains(guard, "여학생") {
		t.Error("여학생 must be a cue, not a guard word")
	}
}

// 1.9 W1-Fix-B (review N-03, N6): Korean 그 is a male cue only as the
// personal pronoun for the person (그는, 그가, 그의); as the determiner before
// a noun (그 의사, 그 간호사, 그 학생) it is a guard, never a cue; the male
// cues are as many kinds as the female ones.
func TestBodyRules19PronounAndBalance(t *testing.T) {
	var line string
	for _, l := range strings.Split(BodyRules, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "sex:") {
			line = l
		}
	}
	at := strings.Index(line, "A name, clothes")
	if at < 0 {
		t.Fatal("BodyRules has no sex guard")
	}
	cues, guard := line[:at], line[at:]
	// the pronoun use is the cue
	for _, want := range []string{"he/him/그 male", "그 only as the personal pronoun", "그는", "그가", "그의"} {
		if !strings.Contains(cues, want) {
			t.Errorf("cues lack %q", want)
		}
	}
	// the determiner use is the guard, with neutral nouns after it
	for _, want := range []string{"nor does 그 as the word \"that\" before a noun", "그 의사", "그 간호사", "그 학생", "which marks no sex"} {
		if !strings.Contains(guard, want) {
			t.Errorf("guard lacks %q", want)
		}
	}
	for _, det := range []string{"그 의사", "그 간호사", "그 학생", "그 사람"} {
		if strings.Contains(cues, det) {
			t.Errorf("determiner %q given as a cue", det)
		}
	}
	// the Korean male cues balance the female ones (each kind: plain, formal,
	// student, child, parent, spouse, child of, older sibling by speaker)
	female := cues[strings.Index(cues, "(woman"):strings.Index(cues, " female;")]
	male := cues[strings.Index(cues, " female;"):strings.Index(cues, " male),")]
	for _, w := range []string{"남자", "남성", "소년", "남학생", "아버지", "남편", "아들", "형", "오빠", "husband", "brother", "male student"} {
		if !strings.Contains(male, w) {
			t.Errorf("male cues lack %q", w)
		}
	}
	for _, w := range []string{"여자", "여성", "소녀", "여학생", "어머니", "아내", "딸", "누나", "언니", "wife", "sister", "female student"} {
		if !strings.Contains(female, w) {
			t.Errorf("female cues lack %q", w)
		}
	}
	count := func(s string) int { return len(strings.Split(s, ",")) }
	if count(male) < count(female) {
		t.Errorf("male cues %d fewer than female %d: %q / %q", count(male), count(female), male, female)
	}
}
