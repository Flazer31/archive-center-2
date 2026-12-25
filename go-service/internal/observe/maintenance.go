package observe

import "time"

// Reset serializes maintenance with the complete raw-write/apply operation.
// A successful reset leaves nothing of the failures before it: the streak,
// its times and what was logged of it end together. A failed one keeps all.
// Token configuration is deliberately preserved.
func (s *Server) Reset(reset func() error) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if err := reset(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq, s.received = 0, 0
	s.failures, s.consecutiveFailures = 0, 0
	s.lastError, s.lastFailureAt = "", time.Time{}
	s.lastLoggedErr, s.lastLoggedAt, s.suppressedLogs = "", time.Time{}, 0
	s.failing = nil
	return nil
}
