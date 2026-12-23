package store

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

type DeliveryChangeTurn struct {
	DeliveryID  int64            `json:"delivery_id"`
	At          time.Time        `json:"at"`
	Locator     *DeliveryLocator `json:"locator"`
	Attempts    int              `json:"attempts"`
	DeliveryIDs []int64          `json:"delivery_ids"`
	IDs         []string         `json:"ids"`
	// SelectionBasis: who chose the stored IDs — go_only, or preprocessed
	// when a preprocessing mode ran and changed the Go selection
	SelectionBasis string `json:"selection_basis,omitempty"`
}

// Selection bases of a stored delivery and of a compared window.
const (
	selectionGoOnly       = "go_only"
	selectionPreprocessed = "preprocessed"
	selectionMixed        = "mixed"
)

// preprocessedSelection reads the stored preprocess record's fields: the
// selection was replaced only when a mode ran (ran is not "go": a fallback
// keeps the basic delivery) and the delivery sent differs from Go's basic
// one (a record left out or added).
func preprocessedSelection(ran sql.NullString, removed, added sql.NullInt64) bool {
	return ran.Valid && ran.String != "" && ran.String != "go" && (removed.Int64 > 0 || added.Int64 > 0)
}

type DeliveryDrop struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type DeliveryChangeStep struct {
	PreviousDeliveryID int64          `json:"previous_delivery_id"`
	DeliveryID         int64          `json:"delivery_id"`
	Entered            []string       `json:"entered"`
	Dropped            []DeliveryDrop `json:"dropped"`
	Retained           []string       `json:"retained"`
}

type DeliveryFlicker struct {
	ID                 string `json:"id"`
	LastSeenDeliveryID int64  `json:"last_seen_delivery_id"`
	DroppedDeliveryID  int64  `json:"dropped_delivery_id"`
	ReturnDeliveryID   int64  `json:"return_delivery_id"`
	Reason             string `json:"reason"`
}

type DeliveryRepeat struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

type DeliveryChanges struct {
	ScopeNote      string               `json:"scope_note"`
	WindowLimit    int                  `json:"window_limit"`
	RawDeliveries  int                  `json:"raw_deliveries"`
	CollapsedTurns int                  `json:"collapsed_turns"`
	SelectionBasis string               `json:"selection_basis"`
	Turns          []DeliveryChangeTurn `json:"turns"`
	Steps          []DeliveryChangeStep `json:"steps"`
	Flickers       []DeliveryFlicker    `json:"flickers"`
	Repeats        []DeliveryRepeat     `json:"repeats"`
}

type deliveryChangeRow struct {
	DeliveryChangeTurn
	results map[string]string
}

// DeliveryTraceChanges compares the latest stored deliveries of one chat.
// Limit the deliveries before expanding candidates. The left join preserves
// deliveries with an empty trace, and ordinal order preserves trace order.
func (d *DB) DeliveryTraceChanges(session string, limit int) (DeliveryChanges, error) {
	if limit == 0 {
		limit = deliveryTracesKept
	}
	limit = min(max(limit, 1), deliveryTracesKept)
	deliveries, err := d.deliveryChangeRows(session, limit)
	if err != nil {
		return DeliveryChanges{}, err
	}
	return compareDeliveryChanges(deliveries, limit), nil
}

func (d *DB) deliveryChangeRows(session string, limit int) ([]deliveryChangeRow, error) {
	rows, err := d.sql.Query(`SELECT d.id, d.at,
		CASE WHEN COALESCE(j.n, 1) = 1 THEN d.locator END,
		CASE WHEN COALESCE(j.n, 1) = 1 THEN d.ids END,
		CASE WHEN COALESCE(j.n, 1) = 1 THEN d.prep_ran END,
		CASE WHEN COALESCE(j.n, 1) = 1 THEN d.prep_removed END,
		CASE WHEN COALESCE(j.n, 1) = 1 THEN d.prep_added END,
		j.candidate_id, j.result
		FROM (SELECT id, at, JSON_EXTRACT(summary, '$.locator') AS locator,
			JSON_QUERY(summary, '$.ids') AS ids,
			JSON_VALUE(summary, '$.preprocess.ran') AS prep_ran,
			JSON_VALUE(summary, '$.preprocess.removed') AS prep_removed,
			JSON_VALUE(summary, '$.preprocess.added') AS prep_added,
			JSON_QUERY(summary, '$.candidate_outcomes') AS outcomes
			FROM delivery_traces
			WHERE session_key=? ORDER BY id DESC LIMIT ?) AS d
		LEFT JOIN JSON_TABLE(d.outcomes, '$[*]' COLUMNS (
			n FOR ORDINALITY,
			candidate_id TEXT PATH '$.id',
			result TEXT PATH '$.result'
		)) AS j ON TRUE
		ORDER BY d.id DESC, j.n`, session, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var deliveries []deliveryChangeRow
	for rows.Next() {
		var id int64
		var at time.Time
		var locator, ids, prepRan, candidate, result sql.NullString
		var prepRemoved, prepAdded sql.NullInt64
		if err := rows.Scan(&id, &at, &locator, &ids, &prepRan, &prepRemoved, &prepAdded, &candidate, &result); err != nil {
			return nil, err
		}
		if len(deliveries) == 0 || deliveries[len(deliveries)-1].DeliveryID != id {
			row := deliveryChangeRow{
				DeliveryChangeTurn: DeliveryChangeTurn{DeliveryID: id, At: at, IDs: []string{}, SelectionBasis: selectionGoOnly},
				results:            map[string]string{},
			}
			if preprocessedSelection(prepRan, prepRemoved, prepAdded) {
				row.SelectionBasis = selectionPreprocessed
			}
			if locator.Valid {
				if err := json.Unmarshal([]byte(locator.String), &row.Locator); err != nil {
					return nil, err
				}
			}
			if ids.Valid {
				if err := json.Unmarshal([]byte(ids.String), &row.IDs); err != nil {
					return nil, err
				}
			}
			deliveries = append(deliveries, row)
		}
		if candidate.Valid {
			deliveries[len(deliveries)-1].results[candidate.String] = result.String
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(deliveries)
	return deliveries, nil
}

type DeliveryCandidateStats struct {
	SeenCount             int            `json:"seen_count"`
	SelectedCount         int            `json:"selected_count"`
	LastResult            string         `json:"last_result"`
	Reasons               map[string]int `json:"reasons"`
	NeverSelectedInWindow bool           `json:"never_selected_in_window"`
}

type DeliveryCandidateWindow struct {
	WindowLimit int                                `json:"window_limit"`
	Deliveries  int                                `json:"deliveries"`
	Candidates  map[string]*DeliveryCandidateStats `json:"candidates"`
}

// DeliveryTraceCandidateWindow reads only the compact projection of the
// retained deliveries. Each attempt counts separately, even on one turn.
func (d *DB) DeliveryTraceCandidateWindow(session string) (DeliveryCandidateWindow, error) {
	rows, err := d.deliveryChangeRows(session, deliveryTracesKept)
	if err != nil {
		return DeliveryCandidateWindow{}, err
	}
	out := DeliveryCandidateWindow{deliveryTracesKept, len(rows), map[string]*DeliveryCandidateStats{}}
	counts := map[string]int{}
	for _, row := range rows {
		selected := make(map[string]bool, len(row.IDs))
		for _, id := range row.IDs {
			if !selected[id] {
				counts[id]++
				selected[id] = true
			}
		}
		for id, result := range row.results {
			if id == "" {
				continue
			}
			candidate := out.Candidates[id]
			if candidate == nil {
				candidate = &DeliveryCandidateStats{Reasons: map[string]int{}}
				out.Candidates[id] = candidate
			}
			if selected[id] {
				result = "taken"
			} else if result == "taken" {
				result = "not_chosen"
			}
			candidate.SeenCount++
			candidate.LastResult = "unknown"
			switch result {
			case "over_ceiling", "contrast_removed", "parent_not_taken", "not_chosen", "taken":
				candidate.Reasons[result]++
				candidate.LastResult = result
			}
		}
	}
	for id, candidate := range out.Candidates {
		candidate.SelectedCount = counts[id]
		candidate.NeverSelectedInWindow = candidate.SelectedCount == 0
	}
	return out, nil
}

// compareDeliveryChanges takes chronological rows from one chat. The stable
// turn ID survives source revision changes. An unknown locator stands alone.
func compareDeliveryChanges(deliveries []deliveryChangeRow, limit int) DeliveryChanges {
	out := DeliveryChanges{
		ScopeNote: fmt.Sprintf("최근 %d회 · Go 선정 기준", limit), WindowLimit: limit, RawDeliveries: len(deliveries),
		SelectionBasis: selectionGoOnly, Turns: []DeliveryChangeTurn{}, Steps: []DeliveryChangeStep{},
		Flickers: []DeliveryFlicker{}, Repeats: []DeliveryRepeat{},
	}
	var turns []deliveryChangeRow
	for _, row := range deliveries {
		row.DeliveryIDs = []int64{row.DeliveryID}
		row.Attempts = 1
		if len(turns) > 0 {
			last := &turns[len(turns)-1]
			if row.Locator != nil && row.Locator.TurnID > 0 && last.Locator != nil && row.Locator.TurnID == last.Locator.TurnID {
				row.DeliveryIDs = append(last.DeliveryIDs, row.DeliveryID)
				row.Attempts = len(row.DeliveryIDs)
				*last = row
				continue
			}
		}
		turns = append(turns, row)
	}
	out.CollapsedTurns = len(turns)
	// the window's basis is that of the turns compared (a turn's last attempt)
	var goOnly, preprocessed bool
	for i := range turns {
		if turns[i].SelectionBasis == selectionPreprocessed {
			preprocessed = true
		} else {
			turns[i].SelectionBasis, goOnly = selectionGoOnly, true
		}
	}
	switch {
	case preprocessed && goOnly:
		out.SelectionBasis, out.ScopeNote = selectionMixed, fmt.Sprintf("최근 %d회 · Go/전처리 혼합 선정 기준", limit)
	case preprocessed:
		out.SelectionBasis, out.ScopeNote = selectionPreprocessed, fmt.Sprintf("최근 %d회 · 전처리 선정 기준", limit)
	}

	counts := map[string]int{}
	pending := map[string]DeliveryFlicker{}
	var previous map[string]bool
	for i, turn := range turns {
		out.Turns = append(out.Turns, turn.DeliveryChangeTurn)
		current := make(map[string]bool, len(turn.IDs))
		step := DeliveryChangeStep{DeliveryID: turn.DeliveryID, Entered: []string{}, Dropped: []DeliveryDrop{}, Retained: []string{}}
		for _, id := range turn.IDs {
			if current[id] {
				continue
			}
			current[id] = true
			counts[id]++
			if previous[id] {
				step.Retained = append(step.Retained, id)
			} else {
				step.Entered = append(step.Entered, id)
				if flicker, ok := pending[id]; ok {
					flicker.ReturnDeliveryID = turn.DeliveryID
					out.Flickers = append(out.Flickers, flicker)
					delete(pending, id)
				}
			}
		}
		if i > 0 {
			step.PreviousDeliveryID = turns[i-1].DeliveryID
			for _, id := range turns[i-1].IDs {
				if current[id] || !previous[id] {
					continue
				}
				delete(previous, id) // count a dropped ID once even if the stored list repeats it
				reason, ok := turn.results[id]
				if !ok {
					reason = "not_candidate"
				}
				step.Dropped = append(step.Dropped, DeliveryDrop{ID: id, Reason: reason})
				pending[id] = DeliveryFlicker{ID: id, LastSeenDeliveryID: step.PreviousDeliveryID, DroppedDeliveryID: turn.DeliveryID, Reason: reason}
			}
			out.Steps = append(out.Steps, step)
		}
		previous = current
	}
	for id, count := range counts {
		out.Repeats = append(out.Repeats, DeliveryRepeat{ID: id, Count: count})
	}
	slices.SortFunc(out.Repeats, func(a, b DeliveryRepeat) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}
