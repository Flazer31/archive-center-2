package memory

import (
	"strings"
	"testing"
)

// legacyBodyRules111 and legacyBodyReminder111 are verbatim copies of the
// 1.11.0 (71a2ef0) literals. 2.0 W0-C1 only splits BodyRules around
// ProfileRules; the assembled prompt text must stay byte-for-byte the same
// (wording changes are deferred to 2.3).
const legacyBodyRules111 = `
Body facts (only what THIS TURN's text states; write nothing otherwise):
At the top level you may add "body_events":[{"kind":"","who":"","stage":"","when":"","scope":"","visibility":"","knows":[],"unaware":[],"hide_from":[],"partners":[],"exposure":{"classification":"","partner_compatibility":"","contraception":"","method":""},"paternity":{"status":"","candidates":[],"unaware":[],"learns":[]},"outcome":"","child":"","q":""}].
- kind is one of period_start, pregnancy_confirmed, pregnancy_ended, recovery_started, recovery_ended, conception_exposure, emergency_contraception, child_named, paternity_learned, profile, constitution, body_load. who is the person's name id (an id from KNOWN or this answer's entities).
- profile: a named person's sex and species now, {"kind":"profile","who":"","sex":"female|male|other","species":"","stage":"child|adult","q":""} (no when or scope). stage: child only when the text states the person is actually a child or infant (not a nickname for an adult); adult only when it states a child has grown up; empty otherwise.
  Write only what KNOWN's "body" for that person does not show yet, or what THIS TURN corrects.
  sex: write it whenever THIS TURN establishes it for the person, by a pronoun (she/her/그녀 female, he/him/그 male, 그 only as the personal pronoun standing for the person: 그는, 그가, 그의) or by a sex-marked word for the person in the story's language — a gendered noun, kinship term, title or role (woman, girl, mother, wife, daughter, sister, queen, female student, 여자, 여성, 소녀, 여학생, 어머니, 아내, 딸, 누나, 언니 female; man, boy, father, husband, son, brother, king, male student, 남자, 남성, 소년, 남학생, 아버지, 남편, 아들, 형, 오빠 male), also when no pronoun stands next to the name. A name, clothes, speech style or a sex-neutral role (doctor, nurse, student, 의사, 간호사, 학생) alone does not, nor does 그 as the word "that" before a noun (그 의사, 그 간호사, 그 학생, 그 사람), which marks no sex. species: what the person really is, only a non-human kind the text states (elf, demon, dragon) — never the kind a disguise, a transformation or a cover story shows; empty for a human, but write "human" when THIS TURN shows a kind KNOWN shows was wrong.
- period_start: a period starts in the text. pregnancy_confirmed: the text establishes a pregnancy. pregnancy_ended: birth, loss or end of a pregnancy. recovery_started / recovery_ended: recovery after it.
- conception_exposure: an act that could cause pregnancy happens in the text. partners are the other people's name ids. exposure.classification is potentially_conceiving, not_potentially_conceiving or unknown; partner_compatibility is compatible, incompatible or unknown (when the text does not say); contraception is present only when the text says it is used, else none; with present, exposure.method is condom, pill, withdrawal, iud, implant, injection, patch (a patch or a vaginal ring), magic (a spell, potion or other magical or supernatural way the story has) or other, empty when the text does not say which. When the text says the contraception failed (a torn condom, a missed pill, a slipped ring), contraception is none.
- constitution: only when THIS TURN states a person's recurring body trait (never from one passing moment; not for every person): {"kind":"constitution","who":"","trait":"","level":"","q":""} (no when or scope); trait cramps, premenstrual, nausea (pregnancy nausea) or pregnancy_discomfort with level none, mild, moderate or severe; recovery_speed with fast, usual or slow; fertility (the person's own established fertility) with usual, subfertile or infertile; fragility (a frail or sickly body) with none, mild or marked.
- body_load: only when THIS TURN tells significant physical strain, an injury or deliberate rest during the person's pregnancy (never ordinary daily activity): {"kind":"body_load","who":"","load":"strain|injury|rest","when":"","scope":"","q":""}.
- emergency_contraception: the person takes emergency contraception (a morning-after pill) in the text.
- pregnancy_ended gives outcome: birth when the text tells a birth, loss when it tells a miscarriage, stillbirth or other loss, unknown when it does not say. With a birth, child is the child's name id when the text names the child, and paternity as below when the text says who the father is at the birth.
- pregnancy_confirmed gives paternity whenever the text says or shows who the father is or may be (a memory item about the father does not replace it; write it here too): candidates the father's name id (or the possible fathers' ids); status confirmed only when the story establishes the parent (not marriage, suspicion or closeness), candidates otherwise; unknown when none is named. paternity.unaware: the people the text shows not knowing who the father is (the mother too, when she does not know or believes another man is); leave it empty otherwise. Its knows, unaware and hide_from (as on a memory) are who knows of the pregnancy itself.
- child_named: a child she bore earlier is named in the text: who is the mother, child the child's name id, when the day that child was born (as KNOWN or the text gives it).
- paternity_learned: someone learns who the father of her pregnancy or child is (also long after the birth; write it as well as any memory item about it): who is the mother, child the child when it is a child already born, paternity.learns the people who learn it, paternity.status and candidates when the text says who the father is, and paternity.unaware the people the text shows still not knowing.
- when: only a calendar date (YYYY/MM/DD) the text gives, or how many days before or after this turn it happens ("3 days before", "2 days after"); leave it empty when it happens in this turn or the text gives neither. Never copy a day number the story uses ("day 100"). scope: flashback, planned or hypothetical when it is not happening now; leave it empty otherwise.
- visibility: public when other people in the scene openly know it, else private. A body fact never means anyone knows it.
- Never write probabilities, cycle days or due dates. Do not infer a pregnancy or a period from a delay, desire, mood or repetition. Do not invent symptoms or a birth.
- q is a short exact quote from THIS TURN.`

const legacyBodyReminder111 = `Before closing JSON, check top-level "body_events".
Named person, new/corrected sex, non-human species or stage vs KNOWN "body": {"kind":"profile","who":"<id>","sex":"female|male|other","species":"","stage":"child|adult","q":"<quote>"} (omit empty fields).
Female: she/her/그녀, 여자/여성/소녀/여학생/어머니/아내/딸/누나/언니/woman/girl/mother/female student.
Male: he/him/그는/그가/그의, 남자/남성/소년/남학생/아버지/남편/아들/형/오빠/man/boy/father/male student.
No inference: name/clothes/speech style/neutral roles (의사/간호사/학생/doctor/nurse/student)/determiner 그 (그 의사/그 간호사/그 학생/그 사람).
Emit stated period_start/pregnancy_confirmed/pregnancy_ended/recovery_started/recovery_ended/conception_exposure/emergency_contraception/child_named/paternity_learned/constitution/body_load.
Omit only if THIS TURN has no new/corrected profile or body event.`

func TestBodyRulesByteIdentity111(t *testing.T) {
	if BodyRules != legacyBodyRules111 {
		t.Fatalf("BodyRules changed from 1.11.0: len %d, want %d", len(BodyRules), len(legacyBodyRules111))
	}
	if BodyReminder != legacyBodyReminder111 {
		t.Fatalf("BodyReminder changed from 1.11.0: len %d, want %d", len(BodyReminder), len(legacyBodyReminder111))
	}
}

func TestProfileRulesMatchesLegacySlice(t *testing.T) {
	// The 1.11.0 body scan sliced BodyRules between these anchors.
	_, rules, ok := strings.Cut(legacyBodyRules111, "- profile: ")
	if !ok {
		t.Fatal("legacy profile anchor missing")
	}
	legacy, _, ok := strings.Cut(rules, "\n- period_start:")
	if !ok {
		t.Fatal("legacy period_start anchor missing")
	}
	if ProfileRules != legacy {
		t.Fatalf("ProfileRules differs from the 1.11.0 profile slice: len %d, want %d", len(ProfileRules), len(legacy))
	}
	if bodyRulesHead+ProfileRules+bodyRulesTail != BodyRules || !strings.Contains(BodyRules, "\n- profile: "+ProfileRules+"\n- period_start:") {
		t.Fatal("BodyRules is not assembled around ProfileRules")
	}
}
