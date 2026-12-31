package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/store"
)

type propsRequest struct {
	ChatID   string              `json:"chat_id"`
	ID       int64               `json:"id"`
	Enabled  *bool               `json:"enabled"`
	MemoryID string              `json:"memory_id"`
	Locator  store.SourceLocator `json:"locator"`
	store.PropPatch
}

func registerV2Props(routes map[string]http.HandlerFunc, db *store.DB) {
	routes["/v2/props"] = v2PropRoute("GET POST", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			v2ListProps(db, w, r)
			return
		}
		v2CreateProp(db, w, r)
	})
	routes["/v2/props/open"] = v2PropRoute("GET", func(w http.ResponseWriter, r *http.Request) { v2OpenProp(db, w, r) })
	routes["/v2/props/turn-rows"] = v2PropRoute("GET", func(w http.ResponseWriter, r *http.Request) { v2PropTurnRows(db, w, r) })
	routes["/v2/props/update"] = v2PropRoute("POST", func(w http.ResponseWriter, r *http.Request) { v2ChangeProp(db, w, r, false) })
	routes["/v2/props/delete"] = v2PropRoute("POST", func(w http.ResponseWriter, r *http.Request) { v2ChangeProp(db, w, r, true) })
	routes["/v2/props/settings"] = v2PropRoute("POST", func(w http.ResponseWriter, r *http.Request) { v2PropSettings(db, w, r) })
}

func v2PropRoute(methods string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(" "+methods+" ", " "+r.Method+" ") {
			w.Header().Set("Allow", strings.ReplaceAll(methods, " ", ", "))
			v2Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "")
			return
		}
		handler(w, r)
	}
}

func v2PropError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrPropSecret):
		v2Error(w, http.StatusForbidden, "secret_hidden", "")
	case errors.Is(err, store.ErrPropNotFound):
		v2Error(w, http.StatusNotFound, "prop_not_found", "")
	case errors.Is(err, store.ErrPropInvalid):
		v2Error(w, http.StatusBadRequest, "invalid_prop", "")
	case errors.Is(err, store.ErrPropsDisabled):
		v2Error(w, http.StatusConflict, "props_disabled", "")
	default:
		v2Error(w, http.StatusInternalServerError, "store_failed", "")
	}
}

func v2PropBody(w http.ResponseWriter, r *http.Request, req any) bool {
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(req); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		v2PropError(w, store.ErrPropInvalid)
		return false
	}
	return true
}

func v2PropChat(chat string) (string, bool) {
	id := strings.TrimPrefix(chat, "chat:")
	return "chat:" + id, strings.TrimSpace(id) != ""
}

func v2ListProps(db *store.DB, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	chat, ok := v2PropChat(q.Get("chat_id"))
	if !ok {
		v2Error(w, http.StatusBadRequest, "chat_required", "")
		return
	}
	includeSecret := q.Get("include_secret") == "1"
	useSavedRole := !(includeSecret && q.Get("unmask_spoiler") == "1")
	enabled, props, err := db.ListPropsForSavedRole(r.Context(), chat, includeSecret, useSavedRole)
	if err != nil {
		v2PropError(w, err)
		return
	}
	v2JSON(w, map[string]any{"enabled": enabled, "chat": strings.TrimPrefix(chat, "chat:"), "props": props, "total": len(props)})
}

func v2OpenProp(db *store.DB, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	chat, ok := v2PropChat(q.Get("chat_id"))
	id, err := strconv.ParseInt(q.Get("id"), 10, 64)
	if !ok || err != nil || id <= 0 {
		v2PropError(w, store.ErrPropInvalid)
		return
	}
	includeSecret := q.Get("include_secret") == "1"
	useSavedRole := !(includeSecret && q.Get("unmask_spoiler") == "1")
	prop, err := db.OpenPropForSavedRole(r.Context(), chat, id, includeSecret, useSavedRole)
	if err != nil {
		v2PropError(w, err)
		return
	}
	v2JSON(w, prop)
}

func v2CreateProp(db *store.DB, w http.ResponseWriter, r *http.Request) {
	var req propsRequest
	if !v2PropBody(w, r, &req) {
		return
	}
	chat, ok := v2PropChat(req.ChatID)
	if !ok || req.Title == nil {
		v2PropError(w, store.ErrPropInvalid)
		return
	}
	if loc, ok := v2PropChat(req.Locator.ChatID); ok {
		req.Locator.ChatID = loc
	}
	if source, ok := v2PropChat(req.Locator.SourceSession); ok {
		req.Locator.SourceSession = source
	}
	p := store.Prop{Title: *req.Title, MemoryID: req.MemoryID, Locator: req.Locator}
	if req.Kind != nil {
		p.Kind = *req.Kind
	}
	if req.Secret != nil {
		p.Secret = *req.Secret
	}
	if req.OwnerRef != nil {
		p.OwnerRef = *req.OwnerRef
	}
	sealed, status, err := db.CreateProp(r.Context(), chat, p)
	if err != nil {
		v2PropError(w, err)
		return
	}
	if status != store.SourceAvailable {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		v2JSON(w, map[string]any{"status": status})
		return
	}
	v2JSON(w, store.PropListItem{Prop: sealed, Status: status})
}

func v2ChangeProp(db *store.DB, w http.ResponseWriter, r *http.Request, remove bool) {
	var req propsRequest
	if !v2PropBody(w, r, &req) {
		return
	}
	chat, ok := v2PropChat(req.ChatID)
	if !ok || req.ID <= 0 {
		v2PropError(w, store.ErrPropInvalid)
		return
	}
	if remove {
		if err := db.DeleteProp(r.Context(), chat, req.ID); err != nil {
			v2PropError(w, err)
			return
		}
		v2JSON(w, map[string]bool{"deleted": true})
		return
	}
	if _, err := db.UpdateProp(r.Context(), chat, req.ID, req.PropPatch); err != nil {
		v2PropError(w, err)
		return
	}
	v2JSON(w, map[string]bool{"updated": true})
}

func v2PropTurnRows(db *store.DB, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	chat, ok := v2PropChat(q.Get("chat_id"))
	id, err := strconv.Atoi(q.Get("turn_id"))
	if !ok || err != nil || id <= 0 {
		v2PropError(w, store.ErrPropInvalid)
		return
	}
	includeSecret := q.Get("include_secret") == "1"
	useSavedRole := !(includeSecret && q.Get("unmask_spoiler") == "1")
	rows, err := db.PropTurnRowsForSavedRole(r.Context(), chat, id, includeSecret, useSavedRole)
	if err != nil {
		v2PropError(w, err)
		return
	}
	v2JSON(w, map[string]any{"rows": rows})
}

func v2PropSettings(db *store.DB, w http.ResponseWriter, r *http.Request) {
	var req propsRequest
	if !v2PropBody(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		v2PropError(w, store.ErrPropInvalid)
		return
	}
	if err := db.SetPropsEnabled(r.Context(), *req.Enabled); err != nil {
		v2PropError(w, err)
		return
	}
	v2JSON(w, map[string]bool{"enabled": *req.Enabled})
}
