package ingest

// Forget removes a chat's acknowledged texts, its lazy-load marker and the
// fingerprints of its dropped bodies (the chat itself is gone).
func (c *TextCache) Forget(chat string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseLocked(chat)
	delete(c.dropped, chat)
}

// Release lets go of a chat's texts to bound memory; the chat still exists.
// They are loaded again the first time a fingerprint is not found, and the
// bodies a reroll dropped stay dropped.
func (c *TextCache) Release(chat string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseLocked(chat)
}

func (c *TextCache) releaseLocked(chat string) {
	for key := range c.texts {
		if key.Chat == chat {
			delete(c.texts, key)
		}
	}
	delete(c.loaded, chat)
}
