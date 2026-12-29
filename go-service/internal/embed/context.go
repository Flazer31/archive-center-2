package embed

import (
	"context"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

// indexStore binds the production DB to the indexing run's context. Stores
// that wrap DB can still override the original Store methods.
type indexStore struct {
	db  *store.DB
	ctx context.Context
}

func withIndexContext(ctx context.Context, st Store) Store {
	if db, ok := st.(*store.DB); ok {
		return indexStore{db: db, ctx: ctx}
	}
	return st
}
func (s indexStore) KnownOf(jobs []int64) (memory.Known, error) {
	return s.db.KnownOfContext(s.ctx, jobs)
}

func (s indexStore) DocumentNames(job int64, ids []string) (map[string]string, error) {
	return s.db.DocumentNamesContext(s.ctx, job, ids)
}

func (s indexStore) DocumentNamesBatchContext(ctx context.Context, refsByJob map[int64][]string) (map[int64]map[string]string, error) {
	return s.db.DocumentNamesBatchContext(ctx, refsByJob)
}

func (s indexStore) JobsNeedingVectorsContext(ctx context.Context, model string, jobs []int64) ([]int64, error) {
	return s.db.JobsNeedingVectorsContext(ctx, model, jobs)
}

func documentNamesBatchContext(ctx context.Context, st Store, refsByJob map[int64][]string) (map[int64]map[string]string, error) {
	if s, ok := st.(interface {
		DocumentNamesBatchContext(context.Context, map[int64][]string) (map[int64]map[string]string, error)
	}); ok {
		return s.DocumentNamesBatchContext(ctx, refsByJob)
	}
	out := make(map[int64]map[string]string, len(refsByJob))
	for job, refs := range refsByJob {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names, err := st.DocumentNames(job, refs)
		if err != nil {
			return nil, err
		}
		out[job] = names
	}
	return out, nil
}

func jobsNeedingVectorsContext(ctx context.Context, st Store, model string, jobs []int64) ([]int64, error) {
	if s, ok := st.(interface {
		JobsNeedingVectorsContext(context.Context, string, []int64) ([]int64, error)
	}); ok {
		return s.JobsNeedingVectorsContext(ctx, model, jobs)
	}
	return jobs, nil
}

func (s indexStore) SetSpaceDocHashes(model string, hashes map[string]string, expected map[string]int64) error {
	return s.db.SetSpaceDocHashesContext(s.ctx, model, hashes, expected)
}

func (s indexStore) JobSources(jobs []int64) (map[int64]memory.Source, error) {
	return s.db.JobSourcesContext(s.ctx, jobs)
}

func (s indexStore) HaveEmbeddings(model string, hashes []string) (map[string]bool, error) {
	return s.db.HaveEmbeddingsContext(s.ctx, model, hashes)
}

func (s indexStore) SaveEmbeddings(model string, hashes []string, vectors [][]float32) error {
	return s.db.SaveEmbeddingsContext(s.ctx, model, hashes, vectors)
}
