package main

import (
	"encoding/json"
	"io"
	"net/http"

	"archivecenter2/goservice/internal/store"
)

func v2Storage(db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result, err := db.InspectStorage(r.Context())
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		v2JSON(w, result)
	}
}

func v2StorageCleanup(db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var choice store.StorageCleanup
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&choice); err != nil {
			v2Error(w, 400, "invalid_request", "expected cleanup options")
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
			v2Error(w, 400, "invalid_request", "expected one cleanup options object")
			return
		}
		result, err := db.CleanupStorage(r.Context(), choice)
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		v2JSON(w, result)
	}
}
