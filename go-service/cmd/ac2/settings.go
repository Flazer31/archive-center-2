package main

import (
	"encoding/json"
	"net/http"

	"archivecenter2/goservice/internal/store"
)

func v2SettingsWithProps(settings http.HandlerFunc, db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result := newV2Response()
		settings(result, r)
		if result.Code >= 400 {
			v2Finish(w, result)
			return
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
			v2PropError(w, err)
			return
		}
		enabled, err := db.PropsEnabled(r.Context())
		if err != nil {
			v2PropError(w, err)
			return
		}
		body["props_enabled"], _ = json.Marshal(enabled)
		awareness, err := db.AwarenessViewsEnabled(r.Context())
		if err != nil {
			v2PropError(w, err)
			return
		}
		body["awareness_views_enabled"], _ = json.Marshal(awareness)
		v2JSON(w, body)
	}
}
