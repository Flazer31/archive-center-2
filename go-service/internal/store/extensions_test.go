package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"hash"
	"slices"
	"testing"
)

func TestExtensionRegistryOrderAndIsolation(t *testing.T) {
	a := Extension{Name: "a", OwnedTables: []string{"a_records"}, VectorSpaces: []VectorSpaceOwnership{{Dimension: 4, SpaceKey: "space-a"}}}
	b := Extension{Name: "b", OwnedTables: []string{"b_records"}, VectorSpaces: []VectorSpaceOwnership{{Dimension: 4, SpaceKey: "space-b"}}}
	r := newTableLifecycleRegistry(b, a)
	a.OwnedTables[0] = "changed"
	b.VectorSpaces[0].SpaceKey = "changed"
	if got := r.ownedTables([]string{"core"}); !slices.Equal(got, []string{"core", "b_records", "a_records"}) {
		t.Fatalf("table order or isolation: %v", got)
	}
	var names, spaces []string
	if err := r.each(func(e Extension) error {
		names = append(names, e.Name)
		spaces = append(spaces, e.VectorSpaces[0].SpaceKey)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"b", "a"}) || !slices.Equal(spaces, []string{"space-b", "space-a"}) {
		t.Fatalf("registered names %v, spaces %v", names, spaces)
	}
}

func TestExtensionRevisionNeutralityAndError(t *testing.T) {
	ctx := context.Background()
	write := func(text string) func(context.Context, *sql.Tx, hash.Hash, []any) error {
		return func(_ context.Context, _ *sql.Tx, h hash.Hash, _ []any) error {
			_, err := h.Write([]byte(text))
			return err
		}
	}
	empty := Extension{Name: "empty", revisionMark: write("")}
	a := Extension{Name: "a", revisionMark: write("a")}
	b := Extension{Name: "b", revisionMark: write("b")}
	halt := errors.New("stop revision")
	broken := Extension{Name: "error", revisionMark: func(context.Context, *sql.Tx, hash.Hash, []any) error { return halt }}
	for _, tc := range []struct {
		list []Extension
		want string
		err  error
	}{
		{[]Extension{a, b}, "ab", nil},
		{[]Extension{a, empty, {Name: "disabled"}, b}, "ab", nil},
		{[]Extension{b, a}, "ba", nil},
		{[]Extension{a, broken, b}, "a", halt},
	} {
		h := sha256.New()
		if err := newTableLifecycleRegistry(tc.list...).writeRevision(ctx, nil, h, nil); !errors.Is(err, tc.err) {
			t.Fatalf("revision error = %v, want %v", err, tc.err)
		}
		want := sha256.Sum256([]byte(tc.want))
		if !slices.Equal(h.Sum(nil), want[:]) {
			t.Fatalf("extension revision stream did not hash %q", tc.want)
		}
	}
}

func TestBodyExtensionRegistration(t *testing.T) {
	r := lifecycleRegistry()
	body := r.extensions[0]
	if body.Name != "body" || !slices.Equal(body.OwnedTables, []string{"body_events", "body_settings"}) ||
		body.copyChatOwned == nil || body.copyOwnedNameRefs == nil || body.copyNameReferences == nil ||
		body.replayNameReferences == nil || body.previewNameReferences == nil || body.scrubJob == nil ||
		body.revisionMark == nil {
		t.Fatalf("incomplete body registration: %+v", body)
	}
	tables := r.chatJobTables()
	events := tables[len(tables)-1]
	const bad = "{malformed"
	if events.name != "body_events" || events.detailRefs == nil || events.remapDetail(bad, nil) != bad {
		t.Fatalf("missing body job table or malformed detail passthrough: %+v", events)
	}
}
