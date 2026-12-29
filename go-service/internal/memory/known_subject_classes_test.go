package memory

import (
	"reflect"
	"slices"
	"testing"
)

func TestSubjectClassesSameAnswerAliases(t *testing.T) {
	for _, personType := range []string{"Person", "인물", "사람"} {
		t.Run(personType, func(t *testing.T) {
			names := []KnownName{{ID: "N1", Type: personType}, {ID: "N2"}, {ID: "N3", Type: "place"}, {ID: "hidden"}}
			rels := []KnownRelation{{Name: "N2", SameAs: "N1"}, {Name: "N1", SameAs: "N2"}, {Name: "untouched"}}
			k := Known{Names: names[:3], Relations: rels[:2]}
			beforeNames, beforeRels := slices.Clone(names), slices.Clone(rels)
			aliases := []Entity{{ID: "alias", SameAs: "N2", How: "an alias"}, {ID: "reverse", SameAs: "alias"}, {ID: "alias", SameAs: "reverse"}}
			a := newSubjectClassesWith(k, aliases)
			slices.Reverse(aliases)
			b := newSubjectClassesWith(k, aliases)
			if !reflect.DeepEqual(a, b) || a.key("reverse,alias,N1") != "N1" || !a.person["N1"] || a.person["N3"] {
				t.Fatalf("alias classes: %+v vs %+v", a, b)
			}
			if !reflect.DeepEqual(names, beforeNames) || !reflect.DeepEqual(rels, beforeRels) {
				t.Fatal("extended subjects overwrote input backing arrays")
			}
		})
	}
}
