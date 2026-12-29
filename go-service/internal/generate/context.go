package generate

import (
	"context"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

// The production DB uses context-aware SQL. A wrapper that embeds DB may
// override a legacy Store method, so a promoted context method alone does
// not opt the wrapper in.
func useSQLContexts(st Store) bool {
	switch st.(type) {
	case *store.DB, interface{ workerSQLContexts() }:
		return true
	default:
		return false
	}
}

func loadSession(ctx context.Context, st Store, key string) (*lifecycle.Session, bool, error) {
	if s, ok := st.(interface {
		LoadSessionContext(context.Context, string) (*lifecycle.Session, bool, error)
	}); ok && useSQLContexts(st) {
		return s.LoadSessionContext(ctx, key)
	}
	return st.LoadSession(key)
}

func currentJobs(ctx context.Context, st Store, sources []memory.Source) ([]int64, error) {
	if s, ok := st.(interface {
		CurrentJobsContext(context.Context, []memory.Source) ([]int64, error)
	}); ok && useSQLContexts(st) {
		return s.CurrentJobsContext(ctx, sources)
	}
	return st.CurrentJobs(sources)
}

func jobFor(ctx context.Context, st Store, src memory.Source) (store.Job, error) {
	if s, ok := st.(interface {
		JobForContext(context.Context, memory.Source) (store.Job, error)
	}); ok && useSQLContexts(st) {
		return s.JobForContext(ctx, src)
	}
	return st.JobFor(src)
}

func doneKeys(ctx context.Context, st Store, session string) (map[string]bool, error) {
	if s, ok := st.(interface {
		DoneKeysContext(context.Context, string) (map[string]bool, error)
	}); ok && useSQLContexts(st) {
		return s.DoneKeysContext(ctx, session)
	}
	return st.DoneKeys(session)
}

func grants(ctx context.Context, st Store, session string) (map[int]bool, error) {
	if s, ok := st.(interface {
		GrantsContext(context.Context, string) (map[int]bool, error)
	}); ok && useSQLContexts(st) {
		return s.GrantsContext(ctx, session)
	}
	return st.Grants(session)
}

func ungrant(ctx context.Context, st Store, session string, src memory.Source) error {
	if s, ok := st.(interface {
		UngrantContext(context.Context, string, memory.Source) error
	}); ok && useSQLContexts(st) {
		return s.UngrantContext(ctx, session, src)
	}
	return st.Ungrant(session, src)
}

func sessionKeys(ctx context.Context, st Store) ([]string, error) {
	if s, ok := st.(interface {
		SessionKeysContext(context.Context) ([]string, error)
	}); ok && useSQLContexts(st) {
		return s.SessionKeysContext(ctx)
	}
	return st.SessionKeys()
}

func rearmFailedJobs(ctx context.Context, st Store) (int64, error) {
	if s, ok := st.(interface {
		RearmFailedJobsContext(context.Context) (int64, error)
	}); ok && useSQLContexts(st) {
		return s.RearmFailedJobsContext(ctx)
	}
	return st.RearmFailedJobs()
}

func startAttempt(ctx context.Context, st Store, j store.Job) error {
	if s, ok := st.(interface {
		StartAttemptContext(context.Context, store.Job) error
	}); ok && useSQLContexts(st) {
		return s.StartAttemptContext(ctx, j)
	}
	return st.StartAttempt(j)
}

func criticPrompt(ctx context.Context, st Store) (string, error) {
	if s, ok := st.(interface {
		CriticPromptContext(context.Context) (string, error)
	}); ok && useSQLContexts(st) {
		return s.CriticPromptContext(ctx)
	}
	if s, ok := st.(interface{ CriticPrompt() (string, error) }); ok {
		return s.CriticPrompt()
	}
	return "", nil
}

func bodyTracking(ctx context.Context, st Store) (body.Toggles, error) {
	if s, ok := st.(interface {
		BodyTrackingContext(context.Context) (body.Toggles, error)
	}); ok && useSQLContexts(st) {
		return s.BodyTrackingContext(ctx)
	}
	if s, ok := st.(interface{ BodyTracking() (body.Toggles, error) }); ok {
		return s.BodyTracking()
	}
	return body.Toggles{}, nil
}

func sameRequestAnswer(ctx context.Context, st Store, src memory.Source, request string, job int64) (string, string, bool, error) {
	if s, ok := st.(interface {
		SameRequestAnswerContext(context.Context, string, int, string, int64) (string, string, bool, error)
	}); ok && useSQLContexts(st) {
		return s.SameRequestAnswerContext(ctx, src.Session, src.Turn, request, job)
	}
	if s, ok := st.(interface {
		SameRequestAnswer(string, int, string, int64) (string, string, bool, error)
	}); ok {
		return s.SameRequestAnswer(src.Session, src.Turn, request, job)
	}
	return "", "", false, nil
}

func interruptedRequest(ctx context.Context, st Store, job store.Job) (string, string, error) {
	if s, ok := st.(interface {
		InterruptedGenerationRequestContext(context.Context, store.Job) (string, string, error)
	}); ok && useSQLContexts(st) {
		return s.InterruptedGenerationRequestContext(ctx, job)
	}
	if s, ok := st.(interface {
		InterruptedGenerationRequest(store.Job) (string, string, error)
	}); ok {
		return s.InterruptedGenerationRequest(job)
	}
	return job.Model, job.Request, nil
}
