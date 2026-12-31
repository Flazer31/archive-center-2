package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/store"
)

type injectionGeneration struct {
	hudStage
	Turn   int        `json:"turn"`
	NextAt *time.Time `json:"next_at"`
}

// injectionHandler serves the user's management view. Detailed memory is
// explicitly projected here, not on the general status/HUD paths.
func (s *status) injectionHandler(roles ...*store.SpoilerRole) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		chat := r.URL.Query().Get("chat_id")
		var role *store.SpoilerRole
		if len(roles) > 0 {
			role = roles[0]
		} else if chat != "" {
			var err error
			role, err = spoilerMask(s.db, r, "chat:"+chat)
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
		}
		var summary *store.DeliverySummary
		s.mu.Lock()
		in := s.last[chat]
		s.mu.Unlock()
		// after a restart the last delivery is read from the database
		if in == nil && chat != "" {
			index, err := s.db.DeliveryTraceIndex("chat:"+chat, 1)
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			if len(index) == 1 {
				page, err := s.db.DeliveryTraceSummary("chat:"+chat, index[0].ID)
				if err != nil {
					storeFailed(w, http.StatusInternalServerError, err)
					return
				}
				if page != nil {
					t := page.Summary
					summary = &t
					in = &injection{DeliveryID: page.ID, At: page.At, Chat: chat, Items: len(t.IDs), Chars: t.Chars, CharsMax: t.CharsMax, SecretChars: t.SecretChars, SecretMax: t.SecretMax, BlockChars: page.BlockCharCount(), BodyChars: t.BodyChars, BodyFactChars: t.BodyFactChars, TendencyChars: t.TendencyChars,
						Ranked: t.Ranked, RecentQueryUsed: t.RecentQueryUsed, Warning: t.Warning, WindowFrom: t.WindowFrom, EmptyReason: t.EmptyReason, TotalMS: t.TotalMS, Stages: t.Stages, Prefix: t.Prefix, Block: page.Block, Memories: t.Memories}
					if in.Memories == nil {
						in.Memories = []store.InjectedMemory{}
					}
					in.BodyLines = t.BodyLines
					if len(in.BodyLines) == 0 && t.BodyChars > 0 && page.Block != "" {
						in.BodyLines = store.ExtractInjectedBodyLinesFromBlock(page.Block, t.BodyChars)
					}
					if p := t.Preprocess; p != nil {
						v := *p
						v.Error = diagnostics.ErrorSummary(v.Error)
						in.Preprocess = &v
					}
					in.Narrative, in.NarrativeDetail = narrativeViews(t.Narrative)
				}
			}
		}
		if role != nil && in != nil {
			var rows []store.TraceRow
			if in.DeliveryID > 0 {
				trace, err := s.db.ReadSpoilerTrace("chat:"+chat, in.DeliveryID)
				if err != nil {
					storeFailed(w, 500, err)
					return
				}
				if trace != nil && trace.Block == in.Block {
					summary, rows = &trace.Summary, trace.Trace
				}
			}
			masked := *in
			if summary == nil {
				summary = &store.DeliverySummary{Memories: in.Memories}
			}
			hasIDs := summary.IDs != nil
			t := maskedDeliveryTrace(store.DeliveryTrace{Summary: *summary, Block: in.Block, Trace: rows}, role)
			masked.Block, masked.Memories, masked.Items = t.Block, t.Summary.Memories, len(t.Summary.Memories)
			if hasIDs {
				masked.Items = len(t.Summary.IDs)
			}
			masked.Chars, masked.SecretChars, masked.BlockChars = t.Summary.Chars, t.Summary.SecretChars, t.Summary.BlockChars
			masked.BodyChars, masked.BodyFactChars, masked.TendencyChars, masked.BodyLines = 0, nil, nil, nil
			masked.Warning, masked.ReadError, masked.EmptyReason = "", "", ""
			masked.Prefix, masked.Preprocess, masked.Narrative, masked.NarrativeDetail = nil, nil, nil, nil
			in = &masked
		}
		var gen *injectionGeneration
		if s.hud != nil {
			v, err := s.hud.view(chat)
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			turns := v["turns"].([]hudTurn)
			if len(turns) > 1 {
				prev := turns[1]
				for _, stage := range prev.Stages {
					if stage.Key == "generation" {
						if role != nil {
							stage.Detail, stage.Reason, stage.WindowFrom, stage.Count = "", "", "", 0
						}
						gen = &injectionGeneration{hudStage: stage, Turn: prev.Turn, NextAt: prev.NextAt}
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if in == nil {
			json.NewEncoder(w).Encode(map[string]any{"chat": chat, "none": true, "generation": gen})
			return
		}
		json.NewEncoder(w).Encode(struct {
			*injection
			DeliveryID int64                    `json:"delivery_id,omitempty"`
			None       bool                     `json:"none"`
			Block      string                   `json:"block"`
			Memories   []store.InjectedMemory   `json:"memories"`
			BodyLines  []store.InjectedBodyLine `json:"body_lines,omitempty"`
			ReadError  string                   `json:"read_error,omitempty"`
			Generation *injectionGeneration     `json:"generation"`
			// the guide and the input before and after (management detail)
			Narrative *store.NarrativeRecord `json:"narrative,omitempty"`
		}{in, in.DeliveryID, false, in.Block, in.Memories, in.BodyLines, in.ReadError, gen, in.NarrativeDetail})
	}
}

// traceHandler serves a chat's latest deliveries with every candidate
// considered (GET /injection/trace?chat_id=&limit=, newest first, at most
// the kept ones): the record for checking what a request saw and chose.
func (s *status) traceHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		chat := r.URL.Query().Get("chat_id")
		if chat == "" {
			settingsError(w, http.StatusBadRequest, "chat_required")
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		role, err := spoilerMask(s.db, r, "chat:"+chat)
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if rawID := r.URL.Query().Get("delivery_id"); rawID != "" {
			id, err := strconv.ParseInt(rawID, 10, 64)
			if err != nil || id <= 0 {
				settingsError(w, http.StatusBadRequest, "invalid_delivery_id")
				return
			}
			cursor, err := tracePageNumber(r, "row_cursor", 0)
			if err != nil {
				settingsError(w, http.StatusBadRequest, "invalid_row_cursor")
				return
			}
			rowLimit, err := tracePageNumber(r, "row_limit", store.DeliveryTracePageMax)
			if err != nil || rowLimit == 0 {
				settingsError(w, http.StatusBadRequest, "invalid_row_limit")
				return
			}
			var page *store.DeliveryTracePage
			if role != nil {
				trace, readErr := s.db.ReadSpoilerTrace("chat:"+chat, id)
				err = readErr
				if trace != nil {
					page = spoilerTracePage(maskedDeliveryTrace(*trace, role), cursor, rowLimit)
				}
			} else {
				page, err = s.db.DeliveryTraceRows("chat:"+chat, id, cursor, rowLimit)
			}
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			if page == nil {
				settingsError(w, http.StatusNotFound, "delivery_not_found")
				return
			}
			page.Summary.BlockChars = page.BlockCharCount()
			json.NewEncoder(w).Encode(map[string]any{"chat": chat, "delivery": page})
			return
		}
		view := r.URL.Query().Get("view")
		if role != nil {
			s.maskedTraceViews(w, r, chat, view, limit, role)
			return
		}
		if r.URL.Query().Get("summary") == "never_selected" {
			window, err := s.db.DeliveryTraceCandidateWindow("chat:" + chat)
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"chat": chat, "window_candidates": window})
			return
		}
		if view == "changes" {
			changes, err := s.db.DeliveryTraceChanges("chat:"+chat, limit)
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"chat": chat, "changes": changes})
			return
		}
		if limit <= 0 {
			limit = 1
		}
		if view == "index" {
			index, err := s.db.DeliveryTraceIndex("chat:"+chat, limit)
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"chat": chat, "deliveries": index})
			return
		}
		traces, err := s.db.StoredDeliveryTraces("chat:"+chat, limit)
		if err != nil {
			storeFailed(w, http.StatusInternalServerError, err)
			return
		}
		for i := range traces {
			traces[i].Summary.BlockChars = traces[i].BlockCharCount()
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"chat": chat, "deliveries": traces})
	}
}

func maskedDeliveryTrace(t store.DeliveryTrace, role *store.SpoilerRole) store.DeliveryTrace {
	sum := &t.Summary
	secrets := make(map[string]bool, len(sum.SecretIDs))
	unavailable := map[string]bool{}
	redacted := map[string]bool{}
	memories := []store.InjectedMemory{}
	for _, id := range sum.SecretIDs {
		secrets[id] = true
	}
	for _, m := range sum.Memories {
		secrets[m.ID] = secrets[m.ID] || m.Secret
		view, visible, changed := role.ProjectMemoryView(m.ListedMemory)
		unavailable[m.ID], redacted[m.ID] = !visible, changed
		if visible {
			memories = append(memories, store.InjectedMemory{ListedMemory: view, Past: m.Past})
		}
	}
	parents := map[string]string{}
	for _, row := range t.Trace {
		secrets[row.ID] = secrets[row.ID] || row.Secret
		if row.Parent != "" {
			parents[row.ID] = row.Parent
		}
	}
	// A completing line or source quote cannot outlive its hidden dependency.
	allows := func(id string) bool {
		parent := parents[id]
		return !unavailable[id] && role.AllowsTargetMeta(id) &&
			role.AllowsPlacement(id, store.AwarenessPlacement{Completes: parent}, secrets[id]) &&
			(parent == "" || !unavailable[parent] && role.AllowsTargetMeta(parent) &&
				role.AllowsPlacement(parent, store.AwarenessPlacement{}, secrets[parent]))
	}
	filterIDs := func(ids []string) []string {
		out := []string{}
		for _, id := range ids {
			if allows(id) {
				out = append(out, id)
			}
		}
		return out
	}
	sum.IDs = filterIDs(sum.IDs)
	sum.SecretIDs = []string{}
	for _, id := range sum.IDs {
		if role.ProjectedMemorySecret(id) {
			sum.SecretIDs = append(sum.SecretIDs, id)
		}
	}
	sum.Memories = slices.DeleteFunc(memories, func(m store.InjectedMemory) bool { return !allows(m.ID) })
	rows := []store.TraceRow{}
	for _, row := range t.Trace {
		if allows(row.ID) {
			row.Rank = len(rows) + 1
			row.Secret = role.ProjectedMemorySecret(row.ID)
			if !row.Secret && row.Why == "secret" {
				row.Why = ""
			}
			rows = append(rows, row)
		}
	}
	t.Trace, sum.Candidates = rows, len(rows)
	var lines []string
	var lineMap []store.DeliveryLineEntry
	sum.Chars, sum.SecretChars = 0, 0
	original := strings.Split(t.Block, "\n")
	verified := verifiedBlockMap(original, sum.LineMap)
	for _, line := range verified {
		if len(line.MemoryIDs) == 0 ||
			slices.ContainsFunc(line.MemoryIDs, func(id string) bool {
				if !allows(id) {
					return true
				}
				mask, checked := redacted[id]
				if !checked {
					mask = role.RedactsPriorValues(id)
					redacted[id] = mask
				}
				return mask || line.Secret && !role.AllowsPlacement(id, store.AwarenessPlacement{Completes: parents[id]}, true)
			}) || !role.AllowsText(original[line.LineIndex]) {
			continue
		}
		text := original[line.LineIndex]
		line.LineIndex = len(lines)
		line.Runes = utf8.RuneCountInString(text)
		line.Secret = slices.ContainsFunc(line.MemoryIDs, role.ProjectedMemorySecret)
		line.Lane = "general"
		lines = append(lines, text)
		if line.Secret {
			line.Lane = "secret"
			sum.SecretChars += line.Runes
		} else {
			sum.Chars += line.Runes
		}
		lineMap = append(lineMap, line)
	}
	t.Block, sum.LineMap = strings.Join(lines, "\n"), lineMap
	n := utf8.RuneCountInString(t.Block)
	sum.BlockChars = &n
	sum.Input, sum.Warning, sum.QueryError, sum.EmptyReason = "", "", "", ""
	sum.BodyChars, sum.BodyFactChars, sum.TendencyChars, sum.BodyLines = 0, nil, nil, nil
	sum.OutcomeBreakdown, sum.LineStats, sum.Prefix, sum.Narrative, sum.Preprocess = nil, nil, nil, nil, nil
	return t
}

// verifiedBlockMap requires a unique, rune-aligned entry for each non-empty
// physical line. Older or scrubbed blocks without that evidence stay hidden.
func verifiedBlockMap(lines []string, entries []store.DeliveryLineEntry) []store.DeliveryLineEntry {
	var verified []store.DeliveryLineEntry
	next := 0
	skipEmpty := func() {
		for next < len(lines) && lines[next] == "" {
			next++
		}
	}
	for _, entry := range entries {
		if entry.Block != "block" {
			continue
		}
		skipEmpty()
		if next == len(lines) || entry.LineIndex != next || entry.Runes != utf8.RuneCountInString(lines[next]) {
			return nil
		}
		verified = append(verified, entry)
		next++
	}
	skipEmpty()
	if next != len(lines) {
		return nil
	}
	return verified
}

func spoilerTracePage(t store.DeliveryTrace, cursor, limit int) *store.DeliveryTracePage {
	limit = min(limit, store.DeliveryTracePageMax)
	total := len(t.Trace)
	start := min(cursor, total)
	end := start + min(limit, total-start)
	t.Trace = t.Trace[start:end]
	page := &store.DeliveryTracePage{DeliveryTrace: t, RowCursor: cursor, RowLimit: limit, RowTotal: total}
	if end < total {
		page.NextCursor = &end
	}
	return page
}

func (s *status) maskedTraceViews(w http.ResponseWriter, r *http.Request, chat, view string, limit int, role *store.SpoilerRole) {
	window := r.URL.Query().Get("summary") == "never_selected"
	if window || view == "heatmap" || view == "changes" && limit == 0 {
		limit = 50
	}
	limit = min(max(limit, 1), 50)
	traces, err := s.db.DeliveryTraces("chat:"+chat, limit)
	if err != nil {
		storeFailed(w, 500, err)
		return
	}
	for i := range traces {
		traces[i] = maskedDeliveryTrace(traces[i], role)
	}
	out := map[string]any{"chat": chat}
	switch {
	case window:
		out["window_candidates"] = store.SpoilerTraceCandidateWindow(traces)
	case view == "changes":
		out["changes"] = store.SpoilerTraceChanges(traces, limit)
	case view == "heatmap":
		rows := make([]store.DeliveryHeatmapRow, 0, len(traces))
		for _, t := range traces {
			rows = append(rows, store.DeliveryHeatmapRow{ID: t.ID, At: t.At, Locator: t.Summary.Locator, IDs: t.Summary.IDs})
		}
		out["deliveries"] = rows
	case view == "index":
		index := make([]store.DeliveryTraceIndex, 0, len(traces))
		for _, t := range traces {
			p := t.Summary
			index = append(index, store.DeliveryTraceIndex{ID: t.ID, At: t.At, Locator: p.Locator,
				Candidates: p.Candidates, Items: len(p.IDs), RowTotal: len(t.Trace), Chars: p.Chars, CharsMax: p.CharsMax,
				SecretChars: p.SecretChars, SecretMax: p.SecretMax})
		}
		out["deliveries"] = index
	default:
		out["deliveries"] = traces
	}
	v2JSON(w, out)
}

func tracePageNumber(r *http.Request, key string, fallback int) (int, error) {
	if raw := r.URL.Query().Get(key); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return 0, err
		}
		if n < 0 {
			return 0, strconv.ErrRange
		}
		return n, nil
	}
	return fallback, nil
}
