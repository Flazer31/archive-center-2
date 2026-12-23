package generate

// takeBacklog takes a chat's index request.
func (w *Worker) takeBacklog(session string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	asked := w.backlog[session]
	delete(w.backlog, session)
	return asked
}
