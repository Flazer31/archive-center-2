package main

import (
	"net/http"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func backfillHandler(pipe *pipeline.Pipeline, worker *generate.Worker, db *store.DB) http.HandlerFunc {
	h, _ := backfillHandlers(pipe, worker, db, nil)
	return h
}

func decisionStateKey(dec *provider.Decider, state string) decisionDigest {
	service, endpoint, model := dec.Connection()
	return decisionHash(service, endpoint, model, state)
}

// Conversion consumes the already selected final block; it cannot alter delivery.
func selectedMemoryTransport(mode, block string, settingsErr error) *memoryTransport {
	return selectedDeliveryTransport(mode, store.Delivery{Block: block, PDFBlock: block}, settingsErr)
}

func selectedDeliveryTransport(mode string, d store.Delivery, settingsErr error) *memoryTransport {
	return (&memoryTransportBuilder{}).selected(mode, d, settingsErr)
}

// deliveryLines are a delivery's rendered record lines, by id, as Go
// rendered each record (one record may hold line breaks).
func deliveryLines(d store.Delivery) map[string]string {
	out := map[string]string{}
	for i, id := range d.IDs {
		if i < len(d.Lines) {
			out[id] = d.Lines[i]
		}
	}
	return out
}
