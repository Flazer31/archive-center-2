package diagnostics

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// PreviousLogSuffix names the one rotated-out file kept beside a start log
// (start-X.log.1 beside start-X.log).
const PreviousLogSuffix = ".1"

var errNotRegularLog = errors.New("일반 로그 파일이 아닙니다.")

// tailContext is how much of a line is looked at on each side of a cut inside
// it: a credential up to that length is seen whole.
const tailContext = 64 << 10

// ReadTail reads at most limit bytes from the end of a file. A cut tail
// starts at a complete line: the partial first line (a character or a
// credential cut halfway) is dropped. When the last line alone is longer than
// limit, its end is given from the first place that does not cut a credential
// (or one of secrets); without such a place there is no text at all.
func ReadTail(path string, limit int64, secrets ...string) (data []byte, truncated bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	n := info.Size()
	if n > limit {
		n, truncated = limit, true
	}
	data = make([]byte, n)
	read, err := f.ReadAt(data, info.Size()-n)
	if err != nil && !errors.Is(err, io.EOF) { // EOF: the file was cut meanwhile
		return nil, truncated, err
	}
	data = data[:read]
	if !truncated {
		return data, false, nil
	}
	if at := bytes.IndexByte(data, '\n'); at >= 0 && at+1 < len(data) {
		return data[at+1:], true, nil
	}
	start := info.Size() - n
	before := make([]byte, min(start, tailContext))
	if _, err := f.ReadAt(before, start-int64(len(before))); err != nil {
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return nil, true, err
	}
	if at := bytes.LastIndexByte(before, '\n'); at >= 0 {
		before = before[at+1:]
	} else if at := start - int64(len(before)); at > 0 {
		if !bytes.ContainsAny(before, " \t") {
			// one value longer than what is looked at: it may be a credential
			return nil, true, nil
		}
		opened, err := openedBefore(f, at)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return nil, true, err
		}
		before = append([]byte(opened), before...)
	}
	return data[lineCut(before, data, secrets):], true, nil
}

// keptOpen is how much text is carried from one piece of a line to the next:
// more than the beginning of any credential, before its value.
const keptOpen = 1024

// openedBefore stands for the part before at of the line that at is in, when
// that part is too long to be looked at whole: put in front of the text at at,
// it has that text redacted as the part itself would. The line is read once
// from its beginning, in pieces. A credential still open at the end of a
// piece is carried on by its beginning, without the value.
func openedBefore(f io.ReaderAt, at int64) (string, error) {
	piece := make([]byte, tailContext)
	from := at // where the line begins
	for from > 0 {
		n := min(from, int64(len(piece)))
		if _, err := f.ReadAt(piece[:n], from-n); err != nil {
			return "", err
		}
		if newline := bytes.LastIndexByte(piece[:n], '\n'); newline >= 0 {
			from -= n - int64(newline) - 1
			break
		}
		from -= n
	}
	kept, dsn := "", ""
	for from < at {
		n := min(at-from, int64(len(piece)))
		if _, err := f.ReadAt(piece[:n], from); err != nil {
			return "", err
		}
		from += n
		text := kept + string(piece[:n])
		if dsn == "" && beginsDSN(text) {
			dsn = "x:x "
		}
		open, valueAt := openCredential(text)
		if open < 0 {
			kept = strings.Clone(text[max(0, len(text)-keptOpen):])
			continue
		}
		kept = strings.Clone(text[open:])
		if len(kept) <= keptOpen {
			continue
		}
		value := text[valueAt:]
		kept = oneSpaced(text[open:valueAt])
		// a longer one is a long name ending in "password"
		kept = kept[max(0, len(kept)-keptOpen):]
		if value != "" {
			kept += "x"
			// an odd backslash at the end escapes what comes next
			if (len(value)-len(strings.TrimRight(value, `\`)))%2 == 1 {
				kept += `\`
			}
		}
	}
	return dsn + kept, nil
}

// lineCut is the first place in data to start at, len(data) when there is
// none. data starts inside a line, after before. As in RedactedPrefix, a place
// is accepted only where redacting both sides apart gives exactly what
// redacting them together gives.
func lineCut(before, data []byte, secrets []string) int {
	around := string(before) + string(data[:min(len(data), tailContext)])
	last := len(around) - 1
	if open, _ := openCredential(around); open >= 0 {
		last = min(last, open)
	}
	whole := Redact(around, secrets...)
	for step := 0; len(before)+step <= last; step = step*4 + 1 {
		at := len(before) + step
		if next := strings.IndexByte(around[at:], ' '); step > 0 && next > 0 && next < 1024 {
			at += next
		}
		for at <= last && !utf8.RuneStart(around[at]) {
			at++
		}
		if at > last {
			break
		}
		if Redact(around[:at], secrets...)+Redact(around[at:], secrets...) == whole {
			return at - len(before)
		}
	}
	return len(data)
}

// TailStart is where the last limit bytes of an already redacted text start:
// at a complete line when one starts there, else at a character.
func TailStart(text string, limit int) int {
	at := len(text) - limit
	if at <= 0 {
		return 0
	}
	if next := strings.IndexByte(text[at:], '\n'); next >= 0 && at+next+1 < len(text) {
		return at + next + 1
	}
	for at < len(text) && !utf8.RuneStart(text[at]) {
		at++
	}
	return at
}

// regularTail is ReadTail for a report: links and devices are not followed.
func regularTail(path string, limit int64) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, errNotRegularLog
	}
	return ReadTail(path, limit)
}

// openCredential finds the first credential whose value has not ended where
// the text ends, however long that value already is: where it begins and where
// its value does, or -1. It is the leftmost match of
//
//	(?i)(?:bearer\s+[^\s"',;]*
//	|NAME["']?\s*(?:[:=]\s*(?:"(?:\\.|[^"\\])*\\?|'(?:\\.|[^'\\])*\\?|[^\s"',;&}]*))?
//	|IDENTIFIED\s+(?:B|BY\s*|BY\s+['"][^'"]*)?)$
//
// with the NAMEs of credentialName, found by hand in one pass: as a regular
// expression it takes seconds on a long line. A value without quotes is open
// when nothing that ends one follows, and a quoted one is read only up to its
// closing quote, so the text is not read again for each credential in it.
// IDENTIFIED BY is open before its quote too: any number of spaces may be
// inside it, and without its beginning the value after them is not known.
func openCredential(text string) (start, value int) {
	bearerEnd := strings.LastIndexAny(text, "\t\n\f\r \"',;")
	plainEnd := strings.LastIndexAny(text, "\t\n\f\r \"',;&}")
	lastQuote := strings.LastIndexAny(text, `"'`)
	identStart, identEnd := 0, 0 // the run of name letters i is in, as far as it is read
	for i := 0; i < len(text); i++ {
		if i >= identEnd {
			n := nameLetter(text[i:])
			if identEnd = i + n; n == 0 {
				identStart, identEnd = i+1, i+1
			}
		}
		switch text[i] | 0x20 {
		case 'b':
			if end := foldedWord(text, i, "bearer"); end >= 0 {
				if at := skipSpace(text, end); at > end && at > bearerEnd {
					return i, at
				}
			}
			continue
		case 'i':
			end := foldedWord(text, i, "identified")
			if end < 0 {
				continue
			}
			by := skipSpace(text, end)
			if by == end {
				continue
			}
			if rest := text[by:]; rest == "" || strings.EqualFold(rest, "b") {
				return i, len(text)
			}
			if end = foldedWord(text, by, "by"); end < 0 {
				continue
			}
			at := skipSpace(text, end)
			if at == len(text) {
				return i, at
			}
			if at > end && at == lastQuote {
				return i, at + 1
			}
			continue
		case 'a', 'p', 's', 't', 0xE5: // 0xC5, with that bit set, begins "ſ"
		default:
			continue
		}
		start, at := credentialName(text, i, identStart)
		if at < 0 {
			continue
		}
		if at < len(text) && isQuote(text[at]) {
			at++
		}
		at = skipSpace(text, at)
		if at == len(text) {
			return start, at
		}
		if text[at] != ':' && text[at] != '=' {
			continue
		}
		at = skipSpace(text, at+1)
		if at < len(text) && isQuote(text[at]) {
			if quoteOpen(text[at+1:], text[at]) {
				return start, at + 1
			}
		} else if at > plainEnd {
			return start, at
		}
	}
	return -1, -1
}

// credentialName is the name of a credential whose fixed part begins at at:
// api[_ -]?key, access[_ -]?token, authorization, [a-z_]*password, passwd,
// secret or token, in any case. identStart is where the run of name letters
// that at is in begins. end is -1 when there is none.
func credentialName(text string, at, identStart int) (start, end int) {
	for _, name := range [...][2]string{{"api", "key"}, {"access", "token"}} {
		if end := foldedWord(text, at, name[0]); end >= 0 {
			if end < len(text) && (text[end] == '_' || text[end] == ' ' || text[end] == '-') {
				end++
			}
			return at, foldedWord(text, end, name[1])
		}
	}
	for _, name := range [...]string{"authorization", "passwd", "secret", "token"} {
		if end := foldedWord(text, at, name); end >= 0 {
			return at, end
		}
	}
	return identStart, foldedWord(text, at, "password")
}

// nameLetter is the length of the [a-z_] (in any case) text begins with, or 0.
func nameLetter(text string) int {
	switch c := text[0] | 0x20; {
	case text[0] == '_' || 'a' <= c && c <= 'z':
		return 1
	case strings.HasPrefix(text, longS):
		return len(longS)
	case strings.HasPrefix(text, kelvin):
		return len(kelvin)
	}
	return 0
}

// The two characters outside ASCII that (?i) takes for an s and a k.
const longS, kelvin = "\u017f", "\u212a"

// foldedWord is where word (small letters) ends when it is at at in any case,
// else -1.
func foldedWord(text string, at int, word string) int {
	for i := 0; i < len(word); i++ {
		switch {
		case at < len(text) && text[at]|0x20 == word[i]:
			at++
		case word[i] == 's' && strings.HasPrefix(text[at:], longS):
			at += len(longS)
		case word[i] == 'k' && strings.HasPrefix(text[at:], kelvin):
			at += len(kelvin)
		default:
			return -1
		}
	}
	return at
}

// quoteOpen reports that text, inside quotes, ends before they are closed. A
// backslash escapes what follows it, except a line's end.
func quoteOpen(text string, quote byte) bool {
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case quote:
			return false
		case '\\':
			i++
			if i < len(text) && text[i] == '\n' {
				return false
			}
		}
	}
	return true
}

func isQuote(c byte) bool { return c == '"' || c == '\'' }

// isSpace is \s.
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

func skipSpace(text string, at int) int {
	for at < len(text) && isSpace(text[at]) {
		at++
	}
	return at
}

// oneSpaced is text with one space for each run of them.
func oneSpaced(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		if !isSpace(text[i]) {
			out.WriteByte(text[i])
		} else if i == 0 || !isSpace(text[i-1]) {
			out.WriteByte(' ')
		}
	}
	return out.String()
}

// beginsDSN reports that a DSN may begin in text ([^\s"':]+:). Its password
// may hold spaces and ends only at the address after it (patterns).
func beginsDSN(text string) bool {
	for i := 1; i < len(text); i++ {
		if before := text[i-1]; text[i] == ':' && before != ':' && !isSpace(before) && !isQuote(before) {
			return true
		}
	}
	return false
}

// RedactedPrefix redacts the beginning of a line that is still being
// received, so that a very long line can be written in pieces. text[:cut] is
// covered by head and text[cut:] (at least carry bytes) must be kept and
// continued. A cut is accepted only where redacting both sides apart gives
// exactly what redacting them together gives, so no credential that ends
// within carry bytes of the cut is ever split; cut 0 means there is no such
// place yet.
func RedactedPrefix(text string, carry int) (head string, cut int) {
	most := len(text) - max(carry, 1)
	if open, _ := openCredential(text); open >= 0 {
		most = min(most, open)
	}
	if most <= 0 || strings.TrimSpace(text[:most]) == "" {
		return "", 0
	}
	whole := Redact(text)
	for back := 0; back < most; back = back*4 + 256 {
		at := cutPoint(text, most-back)
		if at <= 0 {
			break
		}
		head = Redact(text[:at])
		if strings.HasPrefix(whole, head) && whole[len(head):] == Redact(text[at:]) {
			return head, at
		}
	}
	return "", 0
}

// cutPoint prefers a space shortly before at (or at itself), else the start
// of the character at at. at is inside text.
func cutPoint(text string, at int) int {
	for i := at; i > 0 && i > at-1024; i-- {
		if text[i] == ' ' {
			return i
		}
	}
	for at > 0 && !utf8.RuneStart(text[at]) {
		at--
	}
	return at
}
