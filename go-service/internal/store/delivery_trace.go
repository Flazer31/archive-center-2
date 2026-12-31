package store

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
)

// DeliveryLocator is an observation for browsing, never a lifecycle identity.
// A nil locator means the request's turn was not recorded (including old traces).
type DeliveryLocator struct {
	TurnID    int    `json:"turn_id"`
	Turn      int    `json:"turn"` // active chat display position at request time
	SourceKey string `json:"source_key"`
}

// deliveryTracesKept is how many latest deliveries a chat keeps.
const deliveryTracesKept = 50

// DeliveryStage is one step of a memory request and the milliseconds it
// took: observe, session (reading the chat, waiting for its lock), embed,
// body, select (Go's choice), preprocess, narrative, other (the rest).
type DeliveryStage struct {
	Name string `json:"name"`
	MS   int64  `json:"ms"`
}

// InjectedBodyLine is a body line as delivered, for the management view.
type InjectedBodyLine struct {
	Kind    string `json:"kind"`             // body_fact, body_tendency, or body_note
	Person  string `json:"person,omitempty"` // delivered display name
	Line    string `json:"line"`
	Payload string `json:"payload,omitempty"`
}

// InjectedBodyLinesFromDelivered preserves the structured construction of live lines.
func InjectedBodyLinesFromDelivered(lines []body.DeliveredLine) []InjectedBodyLine {
	var out []InjectedBodyLine
	for _, line := range lines {
		out = append(out, InjectedBodyLine(line))
	}
	return out
}

// ExtractInjectedBodyLines recovers legacy body lines in their original order.
func ExtractInjectedBodyLines(raw []string) []InjectedBodyLine {
	var out []InjectedBodyLine
	inTendencies := false
	for _, line := range raw {
		switch line {
		case body.Header:
			inTendencies = false
			continue
		case body.TendencyHeader:
			inTendencies = true
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		item := InjectedBodyLine{Kind: "body_fact", Line: line}
		switch {
		case line == body.PendingLine:
			item.Kind = "body_note"
		case inTendencies:
			item.Kind = "body_tendency"
			if rest, ok := strings.CutPrefix(line, "- body tendency "); ok {
				item.Person, item.Payload = bodyLineParts(rest, " [felt by her")
			}
		case strings.HasPrefix(line, "- body "):
			item.Person, item.Payload = bodyLineParts(strings.TrimPrefix(line, "- body "), " [calculated,", " [story fact,", " [modeled,")
		}
		out = append(out, item)
	}
	return out
}

// bodyLineParts leaves ambiguous legacy lines available as literal text only.
func bodyLineParts(text string, markers ...string) (string, string) {
	end := strings.Index(text, " [")
	if end <= 0 || strings.ContainsAny(text[:end], "[]") {
		return "", ""
	}
	count := 0
	canonical := false
	for _, marker := range markers {
		count += strings.Count(text, marker)
		canonical = canonical || strings.HasPrefix(text[end:], marker)
	}
	if !canonical || count != 1 {
		return "", ""
	}
	return text[:end], text[end+1:]
}

// ExtractInjectedBodyLinesFromBlock recovers the exact body suffix of an older trace.
// Its recorded character count distinguishes the section from header text in memories.
func ExtractInjectedBodyLinesFromBlock(block string, expectedBodyChars int) []InjectedBodyLine {
	if expectedBodyChars <= 0 {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(block, "\n"), "\n")
	chars := 0
	for i := len(lines) - 1; i >= 0; i-- {
		chars += utf8.RuneCountInString(lines[i]) + 1
		if chars > expectedBodyChars {
			break
		}
		if chars == expectedBodyChars && (lines[i] == body.Header || lines[i] == body.TendencyHeader) {
			return ExtractInjectedBodyLines(lines[i:])
		}
	}
	return nil
}

// DeliverySummary is what a request asked and got, beside its candidates.
type DeliverySummary struct {
	Locator         *DeliveryLocator `json:"locator"`
	Input           string           `json:"input"`
	Window          int              `json:"window"`
	WindowFrom      string           `json:"window_from"`
	Ranked          string           `json:"ranked"`
	RecentQueryUsed *bool            `json:"recent_query_used,omitempty"`
	Candidates      int              `json:"candidates"`
	Chars           int              `json:"chars"`
	CharsMax        int              `json:"chars_max"`
	SecretChars     int              `json:"secret_chars"`
	SecretMax       int              `json:"secret_max"`
	BlockChars      *int             `json:"block_chars,omitempty"`
	BodyChars       int              `json:"body_chars,omitempty"`
	BodyFactChars   *int             `json:"body_fact_chars,omitempty"`
	TendencyChars   *int             `json:"tendency_chars,omitempty"`
	IDs             []string         `json:"ids"`
	SecretIDs       []string         `json:"secret_ids"`
	Warning         string           `json:"warning,omitempty"`
	EmptyReason     string           `json:"empty_reason,omitempty"` // why no record went (1.6)
	QueryError      string           `json:"query_error,omitempty"`
	TotalMS         int64            `json:"total_ms"`
	// Stages split TotalMS in the order the request ran them (1.1 A1);
	// absent in traces saved before 1.1.
	Stages []DeliveryStage `json:"stages,omitempty"`
	// Memories is the management view of the delivered records as they
	// were when sent (later edits do not change it).
	Memories         []InjectedMemory          `json:"memories"`
	BodyLines        []InjectedBodyLine        `json:"body_lines,omitempty"`
	LineMap          []DeliveryLineEntry       `json:"line_map,omitempty"`
	OutcomeBreakdown *DeliveryOutcomeBreakdown `json:"outcome_breakdown,omitempty"`
	LineStats        *DeliveryLineStats        `json:"line_stats,omitempty"`
	// Preprocess is what a preprocessing mode did (nil when off)
	Preprocess *PreprocessRecord `json:"preprocess,omitempty"`
	// Narrative is what narrative support did (nil when off)
	Narrative *NarrativeRecord `json:"narrative,omitempty"`
	// Prefix compares the request with the chat's previous one (1.1 A2);
	// nil for the first request since the backend started
	Prefix *RequestPrefix `json:"prefix,omitempty"`
}

// DeliveryLineEntry locates a non-empty physical line by its zero-based
// index in Block or RetainedBlock. It carries provenance without line text.
type DeliveryLineEntry struct {
	Block      string   `json:"block,omitempty"`
	Lane       string   `json:"lane,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	LineIndex  int      `json:"line_index,omitempty"`
	MemoryIDs  []string `json:"memory_ids,omitempty"`
	SourceTurn int      `json:"source_turn,omitempty"`
	Runes      int      `json:"runes,omitempty"`
	Secret     bool     `json:"secret,omitempty"`
}

// DeliveryOutcomeBreakdown partitions the scoped records at candidate
// admission, then counts the final outcomes in candidate order.
type DeliveryOutcomeBreakdown struct {
	ScopedMemories    int `json:"scoped_memories,omitempty"`
	InRecentWindow    int `json:"in_recent_window,omitempty"`
	Muted             int `json:"muted,omitempty"`
	Replaced          int `json:"replaced,omitempty"`
	ScopeExcluded     int `json:"scope_excluded,omitempty"`
	EnteredCandidates int `json:"entered_candidates,omitempty"`
	DeliveredGeneral  int `json:"delivered_general,omitempty"`
	DeliveredSecret   int `json:"delivered_secret,omitempty"`
	DroppedCeiling    int `json:"dropped_ceiling,omitempty"`
	DroppedContrast   int `json:"dropped_contrast,omitempty"`
	DroppedParent     int `json:"dropped_parent,omitempty"`
	DroppedNotChosen  int `json:"dropped_not_chosen,omitempty"`
	DroppedOther      int `json:"dropped_other,omitempty"`
}

// DeliveryLineStats counts each line in Block once, independent of the
// retained copy of some of those lines.
type DeliveryLineStats struct {
	General *DeliveryLaneStats `json:"general,omitempty"`
	Secret  *DeliveryLaneStats `json:"secret,omitempty"`
}

type DeliveryLaneStats struct {
	MemoryLines                int     `json:"memory_lines,omitempty"`
	DistinctTurns              int     `json:"distinct_turns,omitempty"`
	TopTurn                    int     `json:"top_turn,omitempty"`
	TopTurnLines               int     `json:"top_turn_lines,omitempty"`
	TopTurnRunes               int     `json:"top_turn_runes,omitempty"`
	TopTurnSharePct            float64 `json:"top_turn_share_pct,omitempty"`
	MetaLines                  int     `json:"meta_lines,omitempty"`
	MetaRunes                  int     `json:"meta_runes,omitempty"`
	SameSourceDuplicateRecords int     `json:"same_source_duplicate_records,omitempty"`
	RepeatedDeliveredIDs       int     `json:"repeated_delivered_ids,omitempty"`
}

// DeliveryTrace is one stored delivery.
type DeliveryTrace struct {
	ID      int64           `json:"id"`
	At      time.Time       `json:"at"`
	Summary DeliverySummary `json:"summary"`
	Block   string          `json:"block"`
	Trace   []TraceRow      `json:"trace"`
}

// BlockCharCount includes the persisted block's title, labels and newlines.
// Older snapshots can be measured when their original block is available.
func (t DeliveryTrace) BlockCharCount() *int {
	if t.Summary.BlockChars != nil || t.Block == "" {
		return t.Summary.BlockChars
	}
	n := utf8.RuneCountInString(t.Block)
	return &n
}

// SaveDeliveryTrace keeps one delivery of a chat and drops the chat's older
// ones beyond deliveryTracesKept.
func (d *DB) SaveDeliveryTrace(session string, at time.Time, sum DeliverySummary, block string, trace []TraceRow) (int64, error) {
	s, err := json.Marshal(sum)
	if err != nil {
		return 0, err
	}
	if trace == nil {
		trace = []TraceRow{}
	}
	t, err := json.Marshal(trace)
	if err != nil {
		return 0, err
	}
	projection, err := candidateOutcomes(trace)
	if err != nil {
		return 0, err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`INSERT INTO delivery_traces (session_key, at, summary, row_total) VALUES (?,?,JSON_SET(?, '$.candidate_outcomes', JSON_EXTRACT(?, '$')),?)`, session, at.UTC(), string(s), string(projection), len(trace))
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec(`INSERT INTO delivery_trace_details (trace_id, block, trace) VALUES (?,?,?)`, id, block, string(t)); err != nil {
		return 0, err
	}
	_, err = tx.Exec(`DELETE FROM delivery_traces WHERE session_key=? AND id <= (
		SELECT id FROM (SELECT id FROM delivery_traces WHERE session_key=? ORDER BY id DESC LIMIT 1 OFFSET ?) AS older)`, session, session, deliveryTracesKept)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// Changes needs only the candidate's ID and outcome, not its detail.
func candidateOutcomes(trace []TraceRow) ([]byte, error) {
	type outcome struct {
		ID     string `json:"id"`
		Result string `json:"result"`
	}
	outcomes := make([]outcome, 0, len(trace))
	for _, row := range trace {
		outcomes = append(outcomes, outcome{row.ID, row.Result})
	}
	return json.Marshal(outcomes)
}

// DeliveryTraceIndex contains only browsing metadata. Input, error text,
// snapshots and Block deliberately have no field in this projection.
type DeliveryTraceIndex struct {
	ID          int64            `json:"id"`
	At          time.Time        `json:"at"`
	Locator     *DeliveryLocator `json:"locator"`
	Candidates  int              `json:"candidates"`
	Items       int              `json:"items"`     // final IDs, not Candidates
	RowTotal    int              `json:"row_total"` // all stored TraceRows
	Chars       int              `json:"chars"`
	CharsMax    int              `json:"chars_max"`
	SecretChars int              `json:"secret_chars"`
	SecretMax   int              `json:"secret_max"`
}

// DeliveryHeatmap reads the selected IDs of the last 50 deliveries, without
// expanding the candidate array or loading memory texts.
type DeliveryHeatmapRow struct {
	ID      int64            `json:"delivery_id"`
	At      time.Time        `json:"at"`
	Locator *DeliveryLocator `json:"locator"`
	IDs     []string         `json:"ids"`
}

func (d *DB) DeliveryHeatmap(session string) ([]DeliveryHeatmapRow, error) {
	out := []DeliveryHeatmapRow{}
	err := d.each(`SELECT id,at,JSON_OBJECT('locator',JSON_EXTRACT(summary,'$.locator'),'ids',JSON_QUERY(summary,'$.ids'))
		FROM delivery_traces WHERE session_key=? ORDER BY id DESC LIMIT ?`, []any{session, deliveryTracesKept}, func(rows *sql.Rows) error {
		var row DeliveryHeatmapRow
		var raw string
		if err := rows.Scan(&row.ID, &row.At, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			return err
		}
		if row.IDs == nil {
			row.IDs = []string{}
		}
		out = append(out, row)
		return nil
	})
	return out, err
}

// DeliveryTraceIndex reads a whitelist of scalar JSON paths in SQL. It never
// transfers the full summary (which includes snapshots) or trace to Go.
func (d *DB) DeliveryTraceIndex(session string, limit int) ([]DeliveryTraceIndex, error) {
	rows, err := d.sql.Query(`SELECT id, at, JSON_OBJECT(
		'locator', JSON_EXTRACT(summary, '$.locator'),
		'candidates', JSON_EXTRACT(summary, '$.candidates'),
		'items', COALESCE(JSON_LENGTH(JSON_QUERY(summary, '$.ids')), 0),
		'row_total', row_total,
		'chars', JSON_EXTRACT(summary, '$.chars'),
		'chars_max', JSON_EXTRACT(summary, '$.chars_max'),
		'secret_chars', JSON_EXTRACT(summary, '$.secret_chars'),
		'secret_max', JSON_EXTRACT(summary, '$.secret_max'))
		FROM delivery_traces WHERE session_key=? ORDER BY id DESC LIMIT ?`, session, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeliveryTraceIndex{}
	for rows.Next() {
		var item DeliveryTraceIndex
		var metadata string
		if err := rows.Scan(&item.ID, &item.At, &metadata); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(metadata), &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

const DeliveryTracePageMax = 100

type DeliveryTracePage struct {
	DeliveryTrace
	RowCursor  int  `json:"row_cursor"` // zero-based stored array offset
	RowLimit   int  `json:"row_limit"`
	RowTotal   int  `json:"row_total"`
	NextCursor *int `json:"next_cursor"` // null at the end
}

// DeliveryTraceRows reads one chat-owned delivery and only the requested
// candidate JSON elements. The DB reads the stored array's text once; Go
// receives at most one page, plus this delivery's existing snapshot and Block.
func (d *DB) DeliveryTraceRows(session string, id int64, cursor, limit int) (*DeliveryTracePage, error) {
	if cursor < 0 {
		cursor = 0
	}
	if limit <= 0 || limit > DeliveryTracePageMax {
		limit = DeliveryTracePageMax
	}
	page, err := d.DeliveryTraceSummary(session, id)
	if err != nil || page == nil {
		return page, err
	}
	page.RowCursor, page.RowLimit = cursor, limit
	// Bound the arithmetic by the stored array length, including huge cursors.
	end := page.RowTotal
	if cursor < end && limit < end-cursor {
		end = cursor + limit
	}
	page.Trace = []TraceRow{}
	if cursor < end {
		// One pass over the stored text takes the page's elements (2.2,
		// M-145); JSON_TABLE made a row of every candidate for each page,
		// then searched the text again for each element.
		paths := make([]string, 0, end-cursor)
		for i := cursor; i < end; i++ {
			paths = append(paths, `'$[`+strconv.Itoa(i)+`]'`)
		}
		var raw sql.NullString
		err := d.sql.QueryRow(`SELECT JSON_EXTRACT(x.trace, `+strings.Join(paths, ",")+`)
			FROM delivery_traces d JOIN delivery_trace_details x ON x.trace_id=d.id WHERE d.session_key=? AND d.id=?`, session, id).Scan(&raw)
		if err != nil && err != sql.ErrNoRows { // dropped since the summary was read: no rows
			return nil, err
		}
		if raw.Valid {
			text := raw.String
			if len(paths) == 1 {
				text = "[" + text + "]" // one path answers the element itself
			}
			if err := json.Unmarshal([]byte(text), &page.Trace); err != nil {
				return nil, err
			}
		}
	}
	if end < page.RowTotal {
		page.NextCursor = &end
	}
	return page, nil
}

// DeliveryTraceSummary reads the saved delivery without loading candidate rows.
func (d *DB) DeliveryTraceSummary(session string, id int64) (*DeliveryTracePage, error) {
	page := &DeliveryTracePage{}
	var summary string
	err := d.sql.QueryRow(`SELECT d.id, d.at, JSON_REMOVE(d.summary,'$.candidate_outcomes'), x.block, d.row_total
		FROM delivery_traces d JOIN delivery_trace_details x ON x.trace_id=d.id WHERE d.session_key=? AND d.id=?`, session, id).
		Scan(&page.ID, &page.At, &summary, &page.Block, &page.RowTotal)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(summary), &page.Summary); err != nil {
		return nil, err
	}
	return page, nil
}

// DeliveryTraces reads a chat's latest deliveries, the newest first.
func (d *DB) DeliveryTraces(session string, limit int) ([]DeliveryTrace, error) {
	stored, err := d.StoredDeliveryTraces(session, limit)
	if err != nil {
		return nil, err
	}
	out := make([]DeliveryTrace, len(stored))
	for i, t := range stored {
		out[i] = t.DeliveryTrace
		if err := json.Unmarshal(t.Trace, &out[i].Trace); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// StoredDeliveryTrace is a delivery with its candidate rows as stored text:
// for a list that only passes them on (2.2, M-145).
type StoredDeliveryTrace struct {
	DeliveryTrace
	Trace json.RawMessage `json:"trace"`
}

// StoredDeliveryTraces is DeliveryTraces without reading the candidate rows.
func (d *DB) StoredDeliveryTraces(session string, limit int) ([]StoredDeliveryTrace, error) {
	out := []StoredDeliveryTrace{}
	rows, err := d.sql.Query(`SELECT d.id, d.at, JSON_REMOVE(d.summary,'$.candidate_outcomes'), x.block, x.trace FROM delivery_traces d JOIN delivery_trace_details x ON x.trace_id=d.id WHERE d.session_key=? ORDER BY d.id DESC LIMIT ?`, session, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t StoredDeliveryTrace
		var s, tr string
		if err := rows.Scan(&t.ID, &t.At, &s, &t.Block, &tr); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(s), &t.Summary); err != nil {
			return nil, err
		}
		t.Trace = json.RawMessage(tr)
		out = append(out, t)
	}
	return out, rows.Err()
}
