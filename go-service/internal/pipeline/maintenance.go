package pipeline

import (
	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
)

// Reset clears observation-derived memory only after the database reset
// succeeds. The existing text-loader closure still refers to this pipeline.
func (p *Pipeline) Reset(reset func() error) error {
	p.gate.Lock()
	defer p.gate.Unlock()
	if err := reset(); err != nil {
		return err
	}
	load := p.texts.Load
	p.texts = ingest.NewTextCache()
	p.texts.Load = load
	p.bases = ingest.NewBases()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessions = map[string]*lifecycle.Session{}
	p.used = map[string]uint64{}
	p.shown = map[string]*ingest.Shown{}
	p.unmatched = map[string][2]string{}
	p.labels = nil
	p.applied, p.resent, p.failures, p.lastError = 0, 0, 0, ""
	return nil
}
