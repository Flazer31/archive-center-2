package main

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

type graphRecord struct {
	ID               string                  `json:"id"`
	Turn             int                     `json:"turn,omitempty"`
	Preview          string                  `json:"preview,omitempty"`
	Kind             string                  `json:"kind"`
	Participants     []string                `json:"participants"`
	EntityRefs       []string                `json:"entity_refs"`
	PersonAwareness  map[string]string       `json:"person_awareness"`
	FullPeople       []string                `json:"full_people"`
	PartialPeople    []string                `json:"partial_people"`
	HiddenPeople     []string                `json:"hidden_people"`
	HiddenFrom       []string                `json:"hidden_from"`
	Protected        bool                    `json:"protected"`
	Inherited        bool                    `json:"inherited"`
	MaskTitle        bool                    `json:"mask_title"`
	MaskEditor       bool                    `json:"mask_editor"`
	MaskDetail       bool                    `json:"mask_detail"`
	PartialAwareness []memory.KnownAwareness `json:"partial_awareness"`
	Boundaries       []memory.KnownAwareness `json:"boundaries"`
	Scene            string                  `json:"scene,omitempty"`
}

func graphPreview(body string) string {
	preview := strings.Join(strings.Fields(body), " ")
	runes := []rune(preview)
	if len(runes) > 96 {
		return string(runes[:95]) + "…"
	}
	return preview
}

type graphEdge struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	Shared      []string `json:"shared"`
	Partial     []string `json:"partial"`
	Concealment []string `json:"concealment"`
	MaskDetail  bool     `json:"mask_detail"`
}

func graphView(k memory.Known, query url.Values, turnIDs map[int64]int) map[string]any {
	places := query.Get("include_places") == "1" || query.Get("places") == "true"
	other := query.Get("include_other") == "1"
	book := store.NewAwarenessBook(k)
	nodes := make([]map[string]any, 0)
	allowed := map[string]bool{}
	people := []string{}
	entityCounts := map[string]int{"person": 0, "place": 0, "other": 0}
	for _, n := range k.Names {
		person := memory.PersonType(n.Type)
		category := "other"
		if person {
			category = "person"
		} else if n.Type == "place" {
			category = "place"
		}
		entityCounts[category]++
		if person || places && category == "place" || other && category == "other" {
			id := book.PersonKey(n.ID)
			if allowed[id] {
				continue
			}
			p := book.RecordProtection(n.ID, store.AwarenessPlacement{})
			label := n.Name
			if p.Protected() {
				label = ""
			}
			nodes = append(nodes, map[string]any{"id": id, "name": label, "type": n.Type, "mask_title": p.Protected(), "mask_editor": p.Protected(), "hidden_from": book.Hidden(p)})
			allowed[id] = true
			if person {
				people = append(people, id)
			}
		}
	}
	records := make([]graphRecord, 0, len(k.Memories))
	edges := make([]graphEdge, 0)
	byPair := map[[2]string]int{}
	edge := func(a, b string) *graphEdge {
		if a > b {
			a, b = b, a
		}
		key := [2]string{a, b}
		if i, ok := byPair[key]; ok {
			return &edges[i]
		}
		byPair[key] = len(edges)
		edges = append(edges, graphEdge{From: a, To: b, Shared: []string{}, Partial: []string{}, Concealment: []string{}})
		return &edges[len(edges)-1]
	}
	for _, m := range k.Memories {
		p := book.RecordProtection(m.ID, store.AwarenessPlacement{})
		hidden := book.Hidden(p)
		participants := []string{}
		for _, ref := range memory.NameRefs(m.Memory) {
			id := book.PersonKey(ref)
			if allowed[id] && !slices.Contains(participants, id) {
				participants = append(participants, id)
			}
		}
		partial := []memory.KnownAwareness{}
		rows := book.RecordAwarenessRows(m.ID)
		entityRefs := slices.Clone(participants)
		status := book.PersonAwareness(m.ID, people, participants, p, rows)
		fullPeople, partialPeople, hiddenPeople := []string{}, []string{}, []string{}
		for _, who := range people {
			switch status[who] {
			case "full":
				fullPeople = append(fullPeople, who)
			case "partial":
				partialPeople = append(partialPeople, who)
			}
			if slices.Contains(hidden, who) {
				hiddenPeople = append(hiddenPeople, who)
			}
		}
		for _, a := range rows {
			a.Who = book.PersonKey(a.Who)
			if a.Kind == "knows" && allowed[a.Who] && !slices.Contains(participants, a.Who) {
				participants = append(participants, a.Who)
			}
			if a.Kind == "knows" && !store.IsFullKnowledge(a) {
				// The scene graph does not transmit the partial knowledge's
				// evidence text. It remains in the memory editor.
				a.Q, a.Part = "", ""
				partial = append(partial, a)
			}
		}
		// A referenced non-person entity joins the edge as an association.
		// Only people have an evaluated awareness status.
		edgeStatus := func(id string) string {
			if s, ok := status[id]; ok {
				return s
			}
			if slices.Contains(entityRefs, id) {
				return "full"
			}
			return ""
		}
		for i, a := range participants {
			for _, b := range participants[i+1:] {
				e := edge(a, b)
				e.MaskDetail = e.MaskDetail || p.Protected()
				aStatus, bStatus := edgeStatus(a), edgeStatus(b)
				if slices.Contains(hidden, a) != slices.Contains(hidden, b) {
					e.Concealment = append(e.Concealment, m.ID)
				} else if aStatus == "full" && bStatus == "full" {
					e.Shared = append(e.Shared, m.ID)
				} else if (aStatus == "partial" && (bStatus == "full" || bStatus == "partial")) ||
					(aStatus == "full" && bStatus == "partial") {
					e.Partial = append(e.Partial, m.ID)
				}
			}
			if !slices.Contains(hidden, a) {
				for _, b := range hidden {
					if allowed[b] && !slices.Contains(participants, b) {
						e := edge(a, b)
						e.MaskDetail = true
						e.Concealment = append(e.Concealment, m.ID)
					}
				}
			}
		}
		boundaries := slices.Clone(p.Unresolved)
		for i := range boundaries {
			boundaries[i].Q, boundaries[i].Part = "", ""
		}
		inherited := p.Inherited || p.Protected() && len(book.RecordProvenance(m.ID)) > 0
		preview := ""
		if !p.Protected() {
			preview = graphPreview(m.Body)
		}
		turn, ok := turnIDs[m.Job]
		if !ok {
			turn = m.Turn
		}
		records = append(records, graphRecord{ID: m.ID, Turn: turn, Preview: preview, Kind: m.Kind, Participants: participants, EntityRefs: entityRefs, PersonAwareness: status,
			FullPeople: fullPeople, PartialPeople: partialPeople, HiddenPeople: hiddenPeople, HiddenFrom: hidden,
			Protected: p.Protected(), Inherited: inherited, MaskTitle: p.Protected(), MaskEditor: p.Protected(),
			MaskDetail: p.Protected(), PartialAwareness: partial, Boundaries: boundaries, Scene: m.Scene})
	}
	currentScene := ""
	for _, scene := range k.Scenes {
		switch scene.Change {
		case "open", "continue":
			currentScene = scene.ID
		case "close":
			if currentScene == scene.ID {
				currentScene = ""
			}
		}
	}
	return map[string]any{"nodes": nodes, "edges": edges, "records": records, "entity_counts": entityCounts, "current_scene": currentScene, "open_obligations": memory.OpenObligationCount(k)}
}

func v2Graph(pipe *pipeline.Pipeline, db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		chat := r.URL.Query().Get("chat_id")
		if chat == "" {
			settingsError(w, 400, "chat_required")
			return
		}
		var k memory.Known
		var turnIDs map[int64]int
		var readErr error
		err := pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) { k, turnIDs, readErr = db.CurrentKnownWithTurnIDs(s) })
		if err == nil {
			err = readErr
		}
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		v2JSON(w, graphView(k, r.URL.Query(), turnIDs))
	}
}
