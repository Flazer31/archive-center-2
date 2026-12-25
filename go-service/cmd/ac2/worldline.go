package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

const (
	// worldlineRecent is how many of the newest turns the map always shows.
	worldlineRecent = 20
	// worldlineOpenMax is the most turns one opened range shows (the screen
	// opens a fold this many turns at a time).
	worldlineOpenMax = 50
	// previewRunes is the length of a turn's texts on the map.
	previewRunes = 80
)

// wlNode is a turn on the map, or a folded range of turns (Fold).
type wlNode struct {
	Turn        int        `json:"turn,omitempty"`
	DisplayTurn int        `json:"display_turn,omitempty"`
	TurnID      int        `json:"turn_id,omitempty"`
	User        string     `json:"user,omitempty"`
	Reply       string     `json:"reply,omitempty"`
	Inherited   bool       `json:"inherited,omitempty"` // the parent chat's turn, copied
	Off         bool       `json:"off,omitempty"`       // turned off in the host
	Versions    int        `json:"versions,omitempty"`  // other versions (rerolls, edits)
	Memories    int        `json:"memories,omitempty"`
	Branches    []wlBranch `json:"branches,omitempty"` // chats branched after this turn
	Fold        *[2]int    `json:"fold,omitempty"`     // first and last folded turn
	Cut         *wlCut     `json:"cut,omitempty"`
}

type wlCut struct {
	Partial      bool     `json:"partial"`
	All          bool     `json:"all"`
	Members      []string `json:"members"`
	Responses    []string `json:"responses"`
	OffMembers   []string `json:"off_members"`
	OffResponses []string `json:"off_responses"`
}

func worldlineCut(t *lifecycle.Turn) *wlCut {
	c := &wlCut{Members: []string{}, Responses: []string{}, OffMembers: []string{}, OffResponses: []string{}}
	var active int
	for _, m := range t.Members {
		if m.State != lifecycle.Active {
			continue
		}
		active++
		if m.Cut {
			c.Members = append(c.Members, m.Key)
		}
		if m.Off {
			c.OffMembers = append(c.OffMembers, m.Key)
		}
	}
	for _, r := range t.Responses {
		if r.State != lifecycle.Active {
			continue
		}
		active++
		if r.Cut {
			c.Responses = append(c.Responses, r.Key)
		}
		if r.Off {
			c.OffResponses = append(c.OffResponses, r.Key)
		}
	}
	count := len(c.Members) + len(c.Responses)
	c.Partial = count > 0 && count < active
	c.All = count > 0 && count == active
	return c
}

type wlBranch struct {
	Chat   string `json:"chat"`
	Turns  int    `json:"turns"`
	TurnID int    `json:"turn_id"`
}

type wlVersion struct {
	Kind string `json:"kind"` // reroll | edit
	Text string `json:"text"`
}

// worldlineHandler is the worldline (step 9): a chat's turns as a map
// growing from turn 1, with the chats branched from it and the chat it
// branched from.
//   - GET /worldline?chat_id=&open=a-b : the map. The first turn, the newest
//     worldlineRecent turns, the turns where a branch splits and one opened
//     range (its newest worldlineOpenMax turns) are turns; the rest is folded
//     into ranges, so a long chat stays a short map however far it is opened
//     (for the browser's memory).
//   - GET /worldline/turn?chat_id=&turn= : one turn's texts and its other
//     versions.
//
// Turns are numbered as the memory screen numbers them (memory.Own). What
// the answer shows of the chat is read under the session's lock, so one
// answer is one observation of it.
func worldlineHandler(pipe *pipeline.Pipeline, db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		q := r.URL.Query()
		chat := q.Get("chat_id")
		if chat == "" {
			settingsError(w, http.StatusBadRequest, "chat_required")
			return
		}
		key := "chat:" + chat
		detail := strings.HasSuffix(r.URL.Path, "/turn")
		var children []store.Branch
		var err error
		if !detail {
			if children, err = db.BranchesOf(key); err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
		}
		n, _ := strconv.Atoi(q.Get("turn"))
		id, _ := strconv.Atoi(q.Get("turn_id"))
		if q.Has("turn_id") {
			n = 0
		}
		cut := q.Get("view") == "v2"
		lo, hi := parseOpen(q.Get("open"))
		var own []memory.ScopedTurn
		var parent [2]string
		var nodes []wlNode // turns shown, and folds
		var start []wlBranch
		var one map[string]any // the turn asked for
		err = pipe.WithSession(key, func(s *lifecycle.Session) {
			turns := s.ActiveTurns()
			own, parent = memory.Own(s), s.BranchOf
			if detail {
				if i := turnPosition(own, id, n); i >= 0 {
					user, reply, others := turnTexts(turns[i])
					one = map[string]any{"chat": chat, "turn": i + 1, "display_turn": i + 1, "turn_id": turns[i].ID, "user": user, "reply": reply,
						"inherited": own[i].Inherited, "off": turns[i].Off, "versions": others}
					if cut {
						one["cut"] = worldlineCut(turns[i])
					}
				}
				return
			}
			shown := map[int]bool{1: true}
			for i := max(1, len(turns)-worldlineRecent+1); i <= len(turns); i++ {
				shown[i] = true
			}
			branches := map[int][]wlBranch{}
			for _, c := range children {
				at, id := forkTurn(s, c.TurnID)
				b := wlBranch{Chat: strings.TrimPrefix(c.Key, "chat:"), Turns: c.Turns, TurnID: id}
				if at == 0 { // branched before the first turn (the greeting), or where the chat does not show
					start = append(start, b)
					continue
				}
				branches[at] = append(branches[at], b)
				shown[at] = true
			}
			for i, t := range own { // where this chat leaves its parent
				if t.Inherited && (i+1 == len(own) || !own[i+1].Inherited) {
					shown[i+1], shown[i+2] = true, true
				}
			}
			for i, last := openedTurns(lo, hi, len(turns)); i <= last; i++ {
				shown[i] = true
			}
			fold := 0 // first turn of the fold being gathered
			for i := 1; i <= len(turns); i++ {
				if !shown[i] {
					if fold == 0 {
						fold = i
					}
					continue
				}
				if fold > 0 {
					nodes = append(nodes, wlNode{Fold: &[2]int{fold, i - 1}})
					fold = 0
				}
				user, reply, others := turnTexts(turns[i-1])
				node := wlNode{Turn: i, DisplayTurn: i, TurnID: turns[i-1].ID, User: preview(user), Reply: preview(reply), Inherited: own[i-1].Inherited,
					Off: turns[i-1].Off, Versions: len(others), Branches: branches[i]}
				if cut {
					node.Cut = worldlineCut(turns[i-1])
				}
				nodes = append(nodes, node)
			}
		})
		if err != nil {
			storeFailed(w, http.StatusInternalServerError, err)
			return
		}
		if detail {
			if one == nil {
				settingsError(w, http.StatusNotFound, "turn_not_found")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(one)
			return
		}

		if r.URL.Query().Get("memory_dots") != "false" {
			count, err := db.MemoryCounts(own)
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			for i := range nodes {
				nodes[i].Memories = count[nodes[i].Turn]
			}
		}
		var from map[string]any
		if parent[0] != "" {
			at, turnID := 0, 0
			branchID, err := db.BranchPoint(parent[0], parent[1])
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			if err := pipe.WithSession(parent[0], func(p *lifecycle.Session) {
				at, turnID = forkTurn(p, branchID)
			}); err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			from = map[string]any{"chat": strings.TrimPrefix(parent[0], "chat:"), "turn": at, "display_turn": at, "turn_id": turnID}
		}
		if nodes == nil {
			nodes = []wlNode{}
		}
		lastAt, err := db.ChatActivity(key)
		if err != nil {
			storeFailed(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"chat": chat, "turns": len(own), "parent": from,
			"start_branches": start, "nodes": nodes, "last_at": lastAt})
	}
}

// parseOpen reads the range asked to be opened ("a-b"); one that cannot be
// read is empty.
func parseOpen(open string) (lo, hi int) {
	a, b, ok := strings.Cut(open, "-")
	if !ok {
		return 1, 0
	}
	lo, err1 := strconv.Atoi(a)
	hi, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil {
		return 1, 0
	}
	return lo, hi
}

// openedTurns gives the first and last turn an opened range shows of a chat
// of n turns: its newest worldlineOpenMax turns as it was asked for, those
// the chat has. first is after last when that is none. A range that goes on
// past the chat's last turn is not moved back to it.
func openedTurns(lo, hi, n int) (first, last int) {
	if hi < 1 {
		return 1, 0
	}
	return max(lo, hi-worldlineOpenMax+1, 1), min(hi, n)
}

// forkTurn returns the display place and immutable ID of the turn holding
// a row: a branch made at that row splits after it. A row of a turn deleted
// since is placed at the active turn before it; the greeting, or a row the
// chat does not hold, is 0.
func forkTurn(s *lifecycle.Session, turnID int) (int, int) {
	place := 0
	for _, t := range s.Turns {
		if !t.Greeting && !t.Inactive {
			place++
		}
		if t.ID == turnID {
			return place, t.ID
		}
	}
	return 0, 0
}

// turnTexts are a turn's input and current reply as the host holds them,
// and the reply's other versions still stored: since 1.1 only the newest
// reply text is kept, so these are texts kept from before 1.1 (a reroll's
// replaced reply, a reply's earlier text), each text once.
func turnTexts(t *lifecycle.Turn) (user, reply string, others []wlVersion) {
	var in, out []string
	for _, m := range t.Members {
		if m.State == lifecycle.Active {
			in = append(in, m.Data)
		}
	}
	seen := map[string]bool{}
	for _, r := range t.Responses {
		// a blank text is an emptied reply's marker, not a reply
		if r.State == lifecycle.Active && len(r.Revisions) > 0 && r.Revisions[len(r.Revisions)-1].Data != "" {
			cur := r.Revisions[len(r.Revisions)-1].Data
			out = append(out, cur)
			seen[cur] = true
		}
	}
	for _, r := range t.Responses {
		if r.State == lifecycle.Deleted {
			continue
		}
		n := len(r.Revisions)
		for j, rev := range r.Revisions {
			// an emptied replaced reply (only the newest value is kept) has
			// no text to show
			if (r.State == lifecycle.Active && j == n-1) || seen[rev.Data] || rev.Data == "" {
				continue
			}
			seen[rev.Data] = true
			kind := "edit"
			if r.State == lifecycle.Replaced || (rev.GenerationID != "" && rev.GenerationID != r.Revisions[n-1].GenerationID) {
				kind = "reroll"
			}
			others = append(others, wlVersion{Kind: kind, Text: rev.Data})
		}
	}
	if others == nil {
		others = []wlVersion{}
	}
	return strings.Join(in, "\n"), strings.Join(out, "\n"), others
}

func preview(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > previewRunes {
		return string(r[:previewRunes]) + "…"
	}
	return s
}
