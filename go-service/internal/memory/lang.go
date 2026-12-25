package memory

import "unicode"

// script is a broad writing-system family of a text's letters. It tells
// scripts apart, not languages: Latin letters are English, French,
// Spanish, romanized Korean and more, so no language is named from them.
type script int

const (
	scriptNone script = iota // no letters, or no script holds a majority
	scriptHangul
	scriptLatin
	scriptJapanese // kana, or Han written with kana
	scriptHan      // Han without kana
	scriptCyrillic
	scriptOther
)

// dominantScript is the script of more than half of the text's letters;
// digits, punctuation, symbols and spaces are not counted.
func dominantScript(text string) script {
	var c scriptCount
	c.add(text)
	return c.dominant()
}

// scriptCount counts the letters of texts read one after another, by script:
// the counts of the texts joined with line breaks (a line break is no letter,
// and an unreadable byte is none wherever a text ends).
type scriptCount struct {
	n     [scriptOther + 1]int
	total int
}

func (c *scriptCount) add(text string) {
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		c.total++
		switch {
		case unicode.Is(unicode.Hangul, r):
			c.n[scriptHangul]++
		case unicode.Is(unicode.Latin, r):
			c.n[scriptLatin]++
		case unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
			c.n[scriptJapanese]++
		case unicode.Is(unicode.Han, r):
			c.n[scriptHan]++
		case unicode.Is(unicode.Cyrillic, r):
			c.n[scriptCyrillic]++
		default:
			c.n[scriptOther]++
		}
	}
}

// dominant is the script of more than half of the letters counted; c is a
// copy, so more texts can be added after it.
func (c scriptCount) dominant() script {
	if c.total == 0 {
		return scriptNone
	}
	if c.n[scriptJapanese] > 0 {
		// Han beside kana is Japanese writing
		c.n[scriptJapanese] += c.n[scriptHan]
		c.n[scriptHan] = 0
	}
	for s := scriptHangul; s <= scriptOther; s++ {
		if c.n[s]*2 > c.total {
			return s
		}
	}
	return scriptNone
}

// scriptSample is a text of one letter in each script.
var scriptSample = [scriptOther + 1]string{
	scriptHangul: "가", scriptLatin: "a", scriptJapanese: "あ", scriptHan: "漢", scriptCyrillic: "я", scriptOther: "ا",
}

// KnownProse stands for the stored prose of a chat's memory, as written by
// the critic, when ReplyLanguageReminder reads its script: memory bodies and
// entity names, without the schema labels RenderKnown adds (English field
// names, Korean mode tags), which every chat shows whatever its language.
// It is one letter of the script that holds the majority of all that prose
// ("" when none does), counted text by text: a long chat's memory is never
// joined into one string, and is not read again for each reminder.
func KnownProse(k Known) string {
	var c scriptCount
	for i := range k.Names {
		c.add(k.Names[i].Name)
	}
	for i := range k.Memories {
		c.add(k.Memories[i].Body)
	}
	return scriptSample[c.dominant()]
}

const (
	reminderKeep      = " Keep schema literals (mode, slot, via, entities.how), field formats, source names, and exact quotes q as given."
	reminderNotKorean = "LANGUAGE: The REPLY lines are not Korean. Write new prose (body, descriptive names, boundaries.what, closed.how) in the language of REPLY." + reminderKeep
	reminderKorean    = "LANGUAGE: The REPLY lines are Korean. Write new prose (body, descriptive names, boundaries.what, closed.how) in Korean, even when USER or KNOWN uses another language." + reminderKeep
)

// ReplyLanguageReminder is a short reminder of the REPLY's language for the
// end of a generation request. Non-Korean replies get it whenever a script
// dominates. Korean replies get it when USER or KNOWN prose is mostly in
// another script. Reading all replies gives each part the same reminder.
func ReplyLanguageReminder(replySrc Source, known string) string {
	var reply scriptCount
	for _, r := range replySrc.Responses {
		reply.add(r.Data)
	}
	rs := reply.dominant()
	if rs == scriptNone {
		return ""
	}
	if rs != scriptHangul {
		return reminderNotKorean
	}
	var user scriptCount
	for _, m := range replySrc.Members {
		user.add(m.Data)
	}
	us, ks := user.dominant(), dominantScript(known)
	differs := func(s script) bool { return s != scriptNone && s != rs }
	if differs(us) || differs(ks) {
		return reminderKorean
	}
	return ""
}
