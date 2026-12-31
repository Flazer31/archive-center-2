package store

import (
	"context"
	"database/sql"
	"hash"
	"slices"
)

// VectorSpaceOwnership identifies an exclusively owned space in a shared
// dimension table. A shared space must be cleaned by document key instead.
type VectorSpaceOwnership struct {
	Dimension int
	SpaceKey  string
}

// Extension registers table lifecycle operations in caller transaction order.
type Extension struct {
	Name                  string
	OwnedTables           []string // session-keyed tables exclusively owned by the extension
	VectorSpaces          []VectorSpaceOwnership
	resetData             func(context.Context, *sql.Tx) error
	jobTables             []chatTable
	copyChatOwned         func(*sql.Tx, string, string, *resolver, bool) error
	copyPropBindings      func(*sql.Tx, []propCopy, *resolver, map[string]int64) error
	copyOwnedNameRefs     func(*sql.Tx, string, map[string]bool) error
	copyNameReferences    func(*sql.Tx, string, *resolver) error
	replayNameReferences  func(*sql.Tx, int64, func(string) int64, *resolver) error
	previewNameReferences func(*DB, string, map[referenceJob]bool) error
	scrubJob              func(*sql.Tx, int64, func(string) bool) error
	revisionMark          func(context.Context, *sql.Tx, hash.Hash, []any) error
}

// TableLifecycleRegistry preserves declaration order and owns its descriptors.
type TableLifecycleRegistry struct {
	extensions []Extension
}

func newTableLifecycleRegistry(extensions ...Extension) TableLifecycleRegistry {
	r := TableLifecycleRegistry{extensions: slices.Clone(extensions)}
	for i := range r.extensions {
		e := &r.extensions[i]
		e.OwnedTables = slices.Clone(e.OwnedTables)
		e.VectorSpaces = slices.Clone(e.VectorSpaces)
		e.jobTables = slices.Clone(e.jobTables)
		for i := range e.jobTables {
			e.jobTables[i].refs = slices.Clone(e.jobTables[i].refs)
		}
	}
	return r
}

var storeLifecycleRegistry = newTableLifecycleRegistry(Extension{
	Name:        "body",
	OwnedTables: []string{"body_events", "body_settings"},
	jobTables: []chatTable{{name: "body_events", refs: []string{"who"},
		detailRefs: bodyEventRefs, remapDetail: remapBodyEvent}},
	copyChatOwned:         copyBodyOwned,
	copyOwnedNameRefs:     copyBodyOwnedNameRefs,
	copyNameReferences:    remapBodySettings,
	replayNameReferences:  replayBodyReferences,
	previewNameReferences: previewBodyReferenceJobs,
	scrubJob:              scrubBodyJob,
	revisionMark:          writeBodyRevision,
}, Extension{
	Name:        "ltm",
	OwnedTables: ltmTables,
	scrubJob:    scrubLTMJob,
	copyChatOwned: func(tx *sql.Tx, _, to string, _ *resolver, _ bool) error {
		return discardSceneIndex(context.Background(), tx, to)
	},
}, Extension{
	Name:                  "props",
	OwnedTables:           []string{"prop_archives"},
	copyPropBindings:      copyPropBindings,
	copyNameReferences:    remapPropReferences,
	replayNameReferences:  replayPropReferences,
	previewNameReferences: previewPropReferenceJobs,
	// Scrub needs no hook: archive rows hold coordinates and user metadata only.
}, Extension{
	Name:                  "spoiler_roles",
	OwnedTables:           []string{"chat_spoiler_roles"},
	copyChatOwned:         copySpoilerRoles,
	copyOwnedNameRefs:     copySpoilerRoleRefs,
	copyNameReferences:    remapSpoilerRoles,
	replayNameReferences:  replaySpoilerRoles,
	previewNameReferences: previewSpoilerRoles,
})

func lifecycleRegistry() TableLifecycleRegistry { return storeLifecycleRegistry }

func (r TableLifecycleRegistry) each(run func(Extension) error) error {
	for _, e := range r.extensions {
		if err := run(e); err != nil {
			return err
		}
	}
	return nil
}

func (r TableLifecycleRegistry) ownedTables(base []string) []string {
	tables := slices.Clone(base)
	for _, e := range r.extensions {
		tables = append(tables, e.OwnedTables...)
	}
	return tables
}

// reset deletes only the extension-owned application tables. Dimension
// tables are shared, so only the application-wide reset clears those.
func (r TableLifecycleRegistry) reset(ctx context.Context, tx *sql.Tx) error {
	return r.each(func(e Extension) error {
		for _, table := range e.OwnedTables {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+quote16(table)); err != nil {
				return err
			}
		}
		if e.resetData != nil {
			return e.resetData(ctx, tx)
		}
		return nil
	})
}

func (r TableLifecycleRegistry) chatJobTables() []chatTable {
	tables := slices.Clone(coreChatItemTables)
	for _, e := range r.extensions {
		tables = append(tables, e.jobTables...)
	}
	return tables
}

func (r TableLifecycleRegistry) writeRevision(ctx context.Context, tx *sql.Tx, h hash.Hash, args []any) error {
	return r.each(func(e Extension) error {
		if e.revisionMark == nil {
			return nil
		}
		return e.revisionMark(ctx, tx, h, args)
	})
}
