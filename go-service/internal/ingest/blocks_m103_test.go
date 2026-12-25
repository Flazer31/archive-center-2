package ingest

import (
	"encoding/json"
	"slices"
	"testing"
)

// M-103: a reply shown as several translation blocks has its original
// nowhere as one run; its displays and records go with it all the same.

func m103Marker(id, shown string) string {
	return "<!-- yumi-tr:v1:" + id + ":start -->" + shown + "<!-- yumi-tr:v1:" + id + ":end -->"
}

func m103Record(model string) string {
	b, _ := json.Marshal(map[string]string{"model": model})
	return string(b)
}

// m103Event is a stored event of chat A with these displays and records.
func m103Event(t *testing.T, delta bool, displays []string, records map[string]string) json.RawMessage {
	t.Helper()
	rows := []any{}
	for i, d := range displays {
		rows = append(rows, map[string]any{"i": i, "role": "char", "data": map[string]any{"text": d, "len": 1, "h": "x"}})
	}
	vars := map[string]any{}
	for id, r := range records {
		vars[YumiRecordPrefix+id] = map[string]any{"translation_record": true, "text": r, "len": 1, "h": "x"}
	}
	chat := map[string]any{"chat_id": "A", "rows": rows, "scriptstate": vars}
	if delta {
		chat["error"], chat["delta"] = "delta", map[string]any{"base": 1}
	}
	b, err := json.Marshal(map[string]any{"hook": "output", "stored_chat": chat})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func m103Want(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
}

func TestM103BlockCounts(t *testing.T) {
	vars := map[string]string{
		YumiRecordPrefix + "a": m103Record("one"),
		YumiRecordPrefix + "b": m103Record("two"),
		YumiRecordPrefix + "g": m103Record("<GigaTrans>g1</GigaTrans><GigaTrans>g2</GigaTrans>"),
	}
	for _, tc := range []struct {
		display, text string
		blocks        int
	}{
		{"plain", "plain", 0},
		{"x " + m103Marker("a", "하나"), "x one", 1},
		{m103Marker("a", "하나") + "\n" + m103Marker("b", "둘"), "one\ntwo", 2},
		{"<GigaTrans>g1</GigaTrans>", "g1", 1},
		{"<GigaTrans>g1</GigaTrans> 번역 <GigaTrans>g2</GigaTrans>", "g1\n\ng2", 2},
		{m103Marker("g", "지"), "g1\n\ng2", 2},
	} {
		text, _, blocks := canonicalBlocks(tc.display, vars)
		if text != tc.text || blocks != tc.blocks {
			t.Errorf("%q: got %q of %d blocks, want %q of %d", tc.display, text, blocks, tc.text, tc.blocks)
		}
	}
}

// The three record formats, each piece in its own record, with literal text
// between the markers.
func TestM103ScanFindsDisplayAndRecords(t *testing.T) {
	display := m103Marker("a", "첫째") + "\n* * *\n" + m103Marker("b", "둘째") + "\n" + m103Marker("c", "셋째")
	records := map[string]string{
		"a": m103Record("The first part.\nSecond line."),
		"b": "u:" + m103Record("The middle part."),
		"c": gz(t, m103Record("The last part.")),
	}
	text := "The first part.\nSecond line.\n* * *\nThe middle part.\nThe last part."
	want := []string{display, records["a"], records["b"], records["c"]}

	s := NewBlockScan(text, map[string]bool{"다른 답": true})
	s.Event(m103Event(t, false, []string{display, "다른 답"}, records), "A")
	gone, kept := s.Result()
	m103Want(t, "one event", gone, want...)
	m103Want(t, "one event, kept", kept)

	// the display comes without its records (they had not changed), in an
	// object that holds only the changes; the records are in two others
	s = NewBlockScan(text, nil)
	s.Event(m103Event(t, true, []string{display}, nil), "A")
	s.Event(m103Event(t, false, nil, map[string]string{"a": records["a"]}), "A")
	s.Event(m103Event(t, true, nil, map[string]string{"b": records["b"], "c": records["c"]}), "A")
	gone, _ = s.Result()
	m103Want(t, "records in other events", gone, want...)

	// a record found nowhere: nothing is proven, nothing goes
	s = NewBlockScan(text, nil)
	s.Event(m103Event(t, false, []string{display}, map[string]string{"a": records["a"], "b": records["b"]}), "A")
	gone, _ = s.Result()
	m103Want(t, "a record unknown", gone)

	// another chat's object is not read
	s = NewBlockScan(text, nil)
	s.Event(m103Event(t, false, []string{display}, records), "B")
	gone, _ = s.Result()
	m103Want(t, "another chat", gone)
}

func TestM103ScanKeepsWhatIsStillUsed(t *testing.T) {
	one, two, three := m103Record("A shared opening."), m103Record("Dropped ending."), m103Record("Held ending.")
	records := map[string]string{"a": one, "b": two, "c": three}
	dropped := m103Marker("a", "1") + m103Marker("b", "2")
	other := m103Marker("a", "1") + m103Marker("c", "3")
	const text, heldText = "A shared opening.Dropped ending.", "A shared opening.Held ending."

	// a record a held display uses stays, and is named as needed
	s := NewBlockScan(text, map[string]bool{heldText: true})
	s.Event(m103Event(t, false, []string{dropped, other}, records), "A")
	gone, kept := s.Result()
	m103Want(t, "shared with a held display", gone, dropped, two)
	m103Want(t, "shared with a held display, kept", kept, one, three)

	// the held display itself was not stored: its text still holds the piece
	s = NewBlockScan(text, map[string]bool{heldText: true})
	s.Event(m103Event(t, false, []string{dropped}, records), "A")
	gone, _ = s.Result()
	m103Want(t, "shared with a held text", gone, dropped, two)

	// used by a display whose text is neither: it stays for that display
	s = NewBlockScan(text, nil)
	s.Event(m103Event(t, false, []string{dropped, other}, records), "A")
	gone, _ = s.Result()
	m103Want(t, "shared with another display", gone, dropped, two)

	// the display stored now shows a held text: one of its records was
	// stored with an earlier original, which alone goes
	s = NewBlockScan(text, map[string]bool{heldText: true})
	s.Event(m103Event(t, false, []string{dropped}, map[string]string{"a": one, "b": two}), "A")
	s.Event(m103Event(t, false, []string{dropped}, map[string]string{"b": three}), "A")
	gone, _ = s.Result()
	m103Want(t, "a record's earlier original", gone, two)
}

// A reply of one Yumi marker, alone or with literal text around it: its
// display and record go in every record format; they stay when the chat holds
// the text, another display uses the record, or the record is not known.
func TestM103ScanOneYumiMarker(t *testing.T) {
	const model = "The only part.\nSecond line."
	for _, around := range [][2]string{{"", ""}, {"Before. ", "\nAfter."}} {
		for _, rec := range []string{m103Record(model), "u:" + m103Record(model), gz(t, m103Record(model))} {
			display, text := around[0]+m103Marker("a", "하나")+around[1], around[0]+model+around[1]
			scan := func(held map[string]bool, records map[string]string, displays ...string) (gone, kept []string) {
				s := NewBlockScan(text, held)
				s.Event(m103Event(t, false, displays, records), "A")
				return s.Result()
			}
			records := map[string]string{"a": rec}
			gone, kept := scan(map[string]bool{"다른 답": true}, records, display, "다른 답")
			m103Want(t, "dropped", gone, display, rec)
			m103Want(t, "dropped, kept", kept)

			// a longer held text has the record's original in it
			gone, _ = scan(map[string]bool{"Start. " + model: true}, records, display)
			m103Want(t, "original held", gone, display)
			// a held display uses the record
			gone, kept = scan(map[string]bool{"Held: " + model: true}, records, display, "Held: "+m103Marker("a", "하나"))
			m103Want(t, "record of a held display", gone, display)
			m103Want(t, "record of a held display, kept", kept, rec)
			// a display of a text neither dropped nor held uses it
			gone, _ = scan(nil, records, display, "Not applied yet: "+m103Marker("a", "하나"))
			m103Want(t, "record of another display", gone, display)
			// the chat holds the text
			gone, kept = scan(map[string]bool{text: true}, records, display)
			m103Want(t, "held", gone)
			m103Want(t, "held, kept", kept, rec)
			// the record is not known, or is of another original
			gone, _ = scan(nil, nil, display)
			m103Want(t, "record unknown", gone)
			gone, _ = scan(nil, map[string]string{"a": m103Record("Another.")}, display)
			m103Want(t, "another original", gone)
		}
	}
}

// A piece that is a common phrase does not take a record of the same words
// that no dropped display names.
func TestM103CommonPhraseElsewhereStays(t *testing.T) {
	yes, long := m103Record("Yes."), m103Record("She closed the old door.")
	display := m103Marker("a", "네.") + " " + m103Marker("b", "문을 닫았다.")
	s := NewBlockScan("Yes. She closed the old door.", nil)
	s.Event(m103Event(t, false, []string{display}, map[string]string{"a": yes, "b": long, "z": yes, "y": m103Record("Yes. She")}), "A")
	gone, _ := s.Result()
	m103Want(t, "common phrase", gone, display, long)
}

func TestM103NoScanForStoredDisplays(t *testing.T) {
	for _, text := range []string{"", " ", m103Marker("a", "x"), "<GigaTrans>x</GigaTrans>", m103Record("x"), "u:" + m103Record("x"), gz(t, m103Record("x"))} {
		if NewBlockScan(text, nil) != nil {
			t.Errorf("%q was scanned as an original", text)
		}
	}
}

func m103Cached(c *TextCache, key TextKey, text string) bool {
	for _, t := range c.texts[key] {
		if t.text == text {
			return true
		}
	}
	return false
}

func TestM103ForgetGigaTransBlocks(t *testing.T) {
	c := NewTextCache()
	dropped := "번역 1 <GigaTrans>Part one.</GigaTrans> 번역 2 <GigaTrans lang=\"en\"> Part two. </GigaTrans>"
	current := "번역 1 <GigaTrans>Part one.</GigaTrans> 번역 3 <GigaTrans>Part three.</GigaTrans>"
	single := "번역 <GigaTrans>Alone.</GigaTrans>"
	a1, i1, a2, other := TextKey{"A", "c:a1"}, TextKey{"A", "i:1"}, TextKey{"A", "c:a2"}, TextKey{"B", "c:a1"}
	for _, k := range []TextKey{a1, i1, other} {
		c.Warm(k, dropped)
	}
	c.Warm(a1, current)
	c.Warm(a2, single)
	held := map[string]bool{"Part one.\n\nPart three.": true}
	c.ForgetText("A", "Part one.\n\nPart two.", held)
	if m103Cached(c, a1, dropped) || m103Cached(c, i1, dropped) {
		t.Fatal("the dropped display of two blocks stayed")
	}
	if !m103Cached(c, a1, current) || !m103Cached(c, a2, single) || !m103Cached(c, other, dropped) {
		t.Fatal("a display of another text was dropped")
	}
	// one block: as before
	c.ForgetText("A", "Alone.", held)
	if m103Cached(c, a2, single) || !m103Cached(c, a1, current) {
		t.Fatal("a display of one block is not dropped as one run")
	}
}

func TestM103ForgetYumiRecords(t *testing.T) {
	c := NewTextCache()
	row := func(id string) TextKey { return TextKey{"A", "v:" + YumiRecordPrefix + id} }
	a1, a2 := TextKey{"A", "c:a1"}, TextKey{"A", "c:a2"}
	shared, plain, packed, kept := m103Record("Shared."), "u:"+m103Record("Plain one."), gz(t, m103Record("Packed one.")), gz(t, m103Record("Kept one."))
	dropped := m103Marker("s", "공유") + "\n" + m103Marker("p", "평문") + "\n" + m103Marker("z", "압축")
	current := m103Marker("s", "공유") + "\n" + m103Marker("k", "유지")
	c.Warm(a1, dropped)
	c.Warm(a2, current)
	c.Warm(row("s"), shared)
	c.Warm(row("p"), plain)
	c.Warm(row("z"), packed)
	c.Warm(row("k"), kept)
	c.Warm(TextKey{"B", "v:" + YumiRecordPrefix + "z"}, packed)
	c.ForgetText("A", "Shared.\nPlain one.\nPacked one.", map[string]bool{"Shared.\nKept one.": true})
	if m103Cached(c, a1, dropped) || m103Cached(c, row("p"), plain) || m103Cached(c, row("z"), packed) {
		t.Fatal("the dropped reply stayed in its display or records")
	}
	if !m103Cached(c, a2, current) || !m103Cached(c, row("s"), shared) || !m103Cached(c, row("k"), kept) {
		t.Fatal("the current reply lost its display or a record")
	}
	if !m103Cached(c, TextKey{"B", "v:" + YumiRecordPrefix + "z"}, packed) {
		t.Fatal("another chat lost a record")
	}
}

// A reply of one block grew into two: the first text is dropped, and its
// record, which the current display still uses, stays. A record of one block
// no current display uses goes as before.
func TestM103ForgetOneBlock(t *testing.T) {
	key := TextKey{"A", "v:" + YumiRecordPrefix + "a"}
	rec := m103Record("Opening.")
	c := NewTextCache()
	c.Warm(TextKey{"A", "c:a1"}, m103Marker("a", "시작")+m103Marker("b", "끝"))
	c.Warm(key, rec)
	c.Warm(TextKey{"A", "v:" + YumiRecordPrefix + "b"}, m103Record(" Ending."))
	c.ForgetText("A", "Opening.", map[string]bool{"Opening. Ending.": true})
	if !m103Cached(c, key, rec) {
		t.Fatal("a record the current reply uses was dropped")
	}
	c = NewTextCache()
	c.Warm(TextKey{"A", "c:a1"}, m103Marker("a", "시작"))
	c.Warm(key, rec)
	c.ForgetText("A", "Opening.", map[string]bool{"Another reply.": true})
	if m103Cached(c, key, rec) {
		t.Fatal("the dropped reply stayed in its record")
	}
}
