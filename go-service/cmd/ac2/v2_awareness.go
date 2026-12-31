package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

func spoilerMask(db *store.DB, r *http.Request, chat string) (*store.SpoilerRole, error) {
	if chat == "" || db == nil {
		return nil, nil
	}
	ctx := r.Context()
	enabled, err := db.AwarenessViewsEnabled(ctx)
	if err != nil || !enabled {
		return nil, err
	}
	refs, err := db.SpoilerPlayerRefs(ctx, chat)
	if err != nil || len(refs) == 0 {
		return nil, err
	}
	snapshot, err := db.ReadAwareness(ctx, chat)
	if err != nil {
		return nil, err
	}
	return store.NewSpoilerRole(snapshot.Evaluator, refs), nil
}

func registerV2Awareness(routes map[string]http.HandlerFunc, db *store.DB) {
	routes["/v2/awareness/settings"] = v2PropRoute("POST", func(w http.ResponseWriter, r *http.Request) {
		var req propsRequest
		if !v2PropBody(w, r, &req) {
			return
		}
		if req.Enabled == nil {
			v2Error(w, 400, "enabled_required", "")
			return
		}
		if err := db.SetAwarenessViewsEnabled(r.Context(), *req.Enabled); err != nil {
			v2PropError(w, err)
			return
		}
		v2JSON(w, map[string]bool{"enabled": *req.Enabled})
	})
	routes["/v2/awareness/turn-diff"] = v2PropRoute("GET", func(w http.ResponseWriter, r *http.Request) {
		ctx, q := r.Context(), r.URL.Query()
		chat, ok := v2PropChat(q.Get("chat_id"))
		if !ok {
			v2Error(w, 400, "chat_required", "")
			return
		}
		enabled, err := db.AwarenessViewsEnabled(ctx)
		if err != nil {
			v2PropError(w, err)
			return
		}
		body := map[string]any{"enabled": enabled, "chat": strings.TrimPrefix(chat, "chat:"), "items": []store.TurnAwarenessItem{}}
		if enabled {
			id := 0
			if q.Has("turn_id") {
				id, err = strconv.Atoi(q.Get("turn_id"))
				if err != nil || id <= 0 {
					v2Error(w, 400, "invalid_turn_id", "")
					return
				}
			}
			role, err := spoilerMask(db, r, chat)
			if err != nil {
				v2PropError(w, err)
				return
			}
			diff, err := db.ReadTurnAwarenessDiff(ctx, chat, id, role)
			if err != nil {
				v2PropError(w, err)
				return
			}
			body["turn_id"], body["turn"], body["items"] = diff.TurnID, diff.Turn, diff.Items
		}
		v2JSON(w, body)
	})
	routes["/v2/awareness/character"] = v2PropRoute("GET", func(w http.ResponseWriter, r *http.Request) {
		ctx, q := r.Context(), r.URL.Query()
		chat, ok := v2PropChat(q.Get("chat_id"))
		person := q.Get("person_ref")
		if !ok || !strings.HasPrefix(person, "N") {
			v2Error(w, 400, "invalid_character_request", "")
			return
		}
		enabled, err := db.AwarenessViewsEnabled(ctx)
		if err != nil {
			v2PropError(w, err)
			return
		}
		body := map[string]any{"enabled": enabled, "chat": strings.TrimPrefix(chat, "chat:"), "person_ref": person, "person_name": "",
			"known_secrets": []store.CharacterSecret{}, "unknown_secrets": []store.CharacterSecret{}}
		if enabled {
			refs, err := db.SpoilerPlayerRefs(ctx, chat)
			if err != nil {
				v2PropError(w, err)
				return
			}
			snapshot, err := db.ReadAwareness(ctx, chat)
			if err != nil {
				v2PropError(w, err)
				return
			}
			canonical := snapshot.Evaluator.PersonKey(person)
			found := false
			for _, n := range snapshot.Known.Names {
				found = found || n.ID == person && memory.PersonType(n.Type)
			}
			role := store.NewSpoilerRole(snapshot.Evaluator, refs)
			if !found || !role.Allows(person) || !role.Allows(canonical) {
				v2Error(w, 404, "character_not_found", "")
				return
			}
			for _, p := range snapshot.People(role) {
				if p.ID == canonical {
					body["person_name"] = p.Name
					break
				}
			}
			body["person_ref"] = canonical
			known, unknown := snapshot.CharacterKnowledge(canonical, q.Get("include_secret") == "1", role)
			body["known_secrets"], body["unknown_secrets"] = known, unknown
		}
		v2JSON(w, body)
	})
	routes["/v2/awareness/spoiler-role"] = v2PropRoute("GET POST", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := r.URL.Query().Get("chat_id")
		if r.Method == http.MethodPost {
			var req struct {
				ChatID string    `json:"chat_id"`
				Refs   *[]string `json:"player_refs"`
			}
			if !v2PropBody(w, r, &req) {
				return
			}
			chat, ok := v2PropChat(req.ChatID)
			if !ok || req.Refs == nil {
				v2Error(w, 400, "invalid_spoiler_role", "")
				return
			}
			if err := db.SetSpoilerPlayerRefs(ctx, chat, *req.Refs); err != nil {
				if errors.Is(err, store.ErrSpoilerPlayer) {
					v2Error(w, 400, "invalid_player_ref", "")
				} else {
					v2PropError(w, err)
				}
				return
			}
			id = req.ChatID
		}
		chat, ok := v2PropChat(id)
		if !ok {
			v2Error(w, 400, "chat_required", "")
			return
		}
		enabled, err := db.AwarenessViewsEnabled(ctx)
		if err != nil {
			v2PropError(w, err)
			return
		}
		refs, err := db.SpoilerPlayerRefs(ctx, chat)
		if err != nil {
			v2PropError(w, err)
			return
		}
		people := []store.AwarenessPerson{}
		if enabled {
			snapshot, err := db.ReadAwareness(ctx, chat)
			if err != nil {
				v2PropError(w, err)
				return
			}
			people = snapshot.People(store.NewSpoilerRole(snapshot.Evaluator, refs))
		}
		v2JSON(w, map[string]any{"enabled": enabled, "active": enabled && len(refs) > 0,
			"chat": strings.TrimPrefix(chat, "chat:"), "player_refs": refs, "people": people})
	})
}
