package memory

import (
	"strings"
	"testing"
)

func langSrc(user, reply string) Source {
	s := Source{Session: "chat:L", Turn: 3}
	if user != "" {
		s.Members = []SourceMember{{Key: "u", Data: user}}
	}
	if reply != "" {
		s.Responses = []SourceResponse{{Key: "a", Data: reply}}
	}
	return s
}

const (
	koUser  = "리나에게 오늘 밤 성문 앞에서 기다리라고 말한다."
	koReply = "리나는 고개를 끄덕이고 성문 쪽으로 걸어갔다. 바람이 차가웠다."
	enUser  = "I tell Lena to wait at the gate tonight."
	enReply = "Lena nods and walks toward the gate. The wind is cold and the torches flicker."
	frReply = "Léna hoche la tête et marche vers la porte. Le vent est froid ce soir."
)

// RenderKnown labels every chat with English field names and Korean mode
// tags; KnownProse reads only bodies and names.
func knownOf(names []string, bodies ...string) Known {
	var k Known
	for i, n := range names {
		k.Names = append(k.Names, KnownName{ID: "N" + string(rune('1'+i)), Name: n, Type: "person"})
	}
	for i, b := range bodies {
		m := KnownMemory{ID: "M" + string(rune('1'+i)), Turn: 1}
		m.Kind, m.Mode, m.Slot, m.About, m.Body = "fact", "정체", "지금/위치", "N1", b
		k.Memories = append(k.Memories, m)
	}
	return k
}

func TestReplyLanguageReminder(t *testing.T) {
	enKnown := knownOf([]string{"Lena"}, "Lena is a guard of the north gate.", "Lena owes the captain a report.")
	koKnown := knownOf([]string{"리나"}, "리나는 북문의 경비병이다.", "리나는 대장에게 보고할 의무가 있다.")
	// the labels RenderKnown adds are not prose: an English chat's KNOWN as
	// shown carries Korean tags, a Korean chat's English field names
	if r := RenderKnown(Selection{Names: enKnown.Names, Memories: enKnown.Memories}, nil); !strings.Contains(r, "정체") || !strings.Contains(r, "지금/위치") {
		t.Fatalf("fixture: rendered KNOWN carries Korean tags:\n%s", r)
	}
	cases := []struct {
		name, user, reply string
		known             Known
		want              string // "" none, else the reminder's opening
	}{
		{"KO user, EN reply", koUser, enReply, Known{}, "LANGUAGE: The REPLY lines are not Korean."},
		{"KO user, FR reply", koUser, frReply, Known{}, "LANGUAGE: The REPLY lines are not Korean."},
		{"EN-EN with Korean tags in KNOWN", enUser, enReply, enKnown, "LANGUAGE: The REPLY lines are not Korean."},
		{"KO-KO with English labels in KNOWN", koUser, koReply, koKnown, ""},
		{"EN user, EN reply, KO KNOWN prose", enUser, enReply, koKnown, "LANGUAGE: The REPLY lines are not Korean."},
		{"EN user, KO reply", enUser, koReply, Known{}, "LANGUAGE: The REPLY lines are Korean."},
		{"KO status block in EN reply", enUser, "[상태: HP 100/100]\n" + enReply, koKnown, "LANGUAGE: The REPLY lines are not Korean."},
		{"KO status block in EN reply, KO user", koUser, "[상태: HP 100/100]\n" + enReply, Known{}, "LANGUAGE: The REPLY lines are not Korean."},
		{"JA user, EN reply", "リナに門の前で待つように言う。", enReply, Known{}, "LANGUAGE: The REPLY lines are not Korean."},
		{"empty reply", koUser, "", Known{}, ""},
		{"punctuation-only reply", koUser, "... !!! 100/100 *** --", Known{}, ""},
		{"no majority reply", koUser, "abc 가나다", Known{}, ""},
	}
	for _, c := range cases {
		got := ReplyLanguageReminder(langSrc(c.user, c.reply), KnownProse(c.known))
		if c.want == "" {
			if got != "" {
				t.Errorf("%s: want no reminder, got %q", c.name, got)
			}
			continue
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: want %q..., got %q", c.name, c.want, got)
		}
		// Latin letters never name English: the reply might be French
		if strings.Contains(got, "English") {
			t.Errorf("%s: reminder names English: %q", c.name, got)
		}
	}
}

// The reminder reads the whole turn's replies: a reply split in rows, each
// row alone ambiguous or Korean, is judged together.
func TestReplyLanguageReminderReadsAllReplies(t *testing.T) {
	s := langSrc(koUser, "")
	s.Responses = []SourceResponse{{Key: "a1", Data: "[상태]"}, {Key: "a2", Data: enReply}}
	if got := ReplyLanguageReminder(s, ""); got != reminderNotKorean {
		t.Fatalf("got %q", got)
	}
}

func TestDominantScript(t *testing.T) {
	for text, want := range map[string]script{
		"":                      scriptNone,
		"123 ... !!":            scriptNone,
		"안녕하세요":                 scriptHangul,
		"Hello there":           scriptLatin,
		"こんにちは世界":               scriptJapanese,
		"東京都庁":                  scriptHan,
		"Привет мир":            scriptCyrillic,
		"ab 가나":                 scriptNone,
		"<b>안녕하세요</b> HP 1":     scriptHangul,
		"漢字とかな":                 scriptJapanese,
		"ABCDEFGHIJ 상태 100/100": scriptLatin,
	} {
		if got := dominantScript(text); got != want {
			t.Errorf("%q: got %d, want %d", text, got, want)
		}
	}
}

func TestPromptWithReminder(t *testing.T) {
	ko := langSrc(koUser, koReply)
	known := knownOf([]string{"리나"}, "리나는 북문의 경비병이다.")
	rendered := RenderKnown(Selection{Names: known.Names, Memories: known.Memories}, nil)
	koText := TurnText(ko)
	if got := PromptWithReminder(ko, rendered, Instructions, koText, ReplyLanguageReminder(ko, KnownProse(known))); got != PromptWithText(ko, rendered, Instructions, koText) {
		t.Fatal("KO-KO reminder changed the prompt")
	}

	s := langSrc(koUser, enReply)
	text := TurnText(s)
	base := PromptWithText(s, "", Instructions, text)
	if got := PromptWithReminder(s, "", Instructions, text, ""); got != base {
		t.Fatalf("no reminder must leave the request unchanged")
	}
	got := PromptWithReminder(s, "", Instructions, text, reminderNotKorean)
	if got != base+"\n"+reminderNotKorean+"\n" {
		t.Fatalf("reminder must follow THIS TURN:\n%s", got)
	}
	if strings.Contains(text, "LANGUAGE:") {
		t.Fatalf("the reminder is never part of the turn text")
	}
}

// The prompts' prose examples carry no Korean prose; the schema tags and
// the pronoun cue stay.
func TestPromptExamplesLanguageNeutral(t *testing.T) {
	for _, s := range []string{"A의 B", "A에 있는 B", "푸른 언덕 마을"} {
		if strings.Contains(Instructions, s) || strings.Contains(StructureRules, s) {
			t.Errorf("Korean prose example %q still in the prompt", s)
		}
	}
	all := Instructions + StructureRules
	for _, s := range []string{"정체", "상태", "지금/위치", "의무", "공동 목표", "경험|전언", "순간|남음|누적 태도", `"B of A", "B in A"`, "direction and distance, in the REPLY's language"} {
		if !strings.Contains(all, s) {
			t.Errorf("%q missing from the prompt", s)
		}
	}
	if !strings.Contains(BodyRules, "그녀") {
		t.Errorf("BodyRules pronoun cue missing")
	}
}
