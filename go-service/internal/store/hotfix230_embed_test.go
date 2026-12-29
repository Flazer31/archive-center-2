package store_test

import (
	"testing"

	"archivecenter2/goservice/internal/embed"
	"archivecenter2/goservice/internal/store"
)

func TestSmallJobChunksPreserveDeliveryAndHashes(t *testing.T) {
	store.CheckSmallJobChunks(t, func(db *store.DB, jobs []int64) (map[string]string, error) {
		return embed.Documents(db, "voyage-context-4", jobs)
	})
}
