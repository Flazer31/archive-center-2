package pipeline

import "strings"

// ForgetLocked invalidates a stored session after a chat operation commits.
// Call only inside Locked, or inside WithSession of the same chat (the
// chat's observation lock is already held).
func (p *Pipeline) ForgetLocked(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drop(key)
	p.parentChanged(key)
	p.texts.Forget(strings.TrimPrefix(key, "chat:"))
}
