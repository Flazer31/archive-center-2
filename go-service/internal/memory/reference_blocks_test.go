package memory

import (
	"reflect"
	"testing"
)

func TestFormatReferenceBlocks(t *testing.T) {
	const legacy = "[Archive Center: memory | legacy]\noriginal\n"
	formatted, prefix := FormatReferenceBlocks(legacy, nil)
	if formatted != legacy || prefix != nil {
		t.Fatalf("empty extensions changed legacy text: %q, %+v", formatted, prefix)
	}
	blocks := []ReferenceBlock{
		{Source: "capsule", Content: "static capsule", Placement: ReferenceStaticPrefix, Priority: 1},
		{Source: "late", Content: "last", Placement: ReferenceSubSection, Priority: 3},
		{Source: "canon", SubSectionHeader: "Canon", Content: "first", Placement: ReferenceSubSection, Priority: 2},
		{Source: "equal", Content: "second", Placement: ReferenceSubSection, Priority: 2},
	}
	formatted, prefix = FormatReferenceBlocks(legacy, blocks)
	if formatted != legacy+"\n\nCanon\nfirst\n\nsecond\n\nlast" || !reflect.DeepEqual(prefix, blocks[:1]) || blocks[1].Source != "late" {
		t.Fatalf("reference rendering or order: %q, %+v", formatted, prefix)
	}
}

func TestFormatReferenceBlocksKeepsSecretOut(t *testing.T) {
	for _, visibility := range []string{ReferenceSecret, "Secret", " secret ", "secrt", "private"} {
		blocks := []ReferenceBlock{
			{Source: "a", SubSectionHeader: "Vault", Content: "hidden heir", Placement: ReferenceSubSection, Visibility: visibility},
			{Source: "b", Content: "hidden prefix", Placement: ReferenceStaticPrefix, Visibility: visibility},
		}
		text, prefix := FormatReferenceBlocks("envelope", blocks)
		if text != "envelope" || prefix != nil {
			t.Errorf("visibility %q reached a public envelope: %q %+v", visibility, text, prefix)
		}
	}
	for _, visibility := range []string{"", ReferencePublic, "Public"} {
		text, _ := FormatReferenceBlocks("envelope", []ReferenceBlock{{Content: "open", Placement: ReferenceSubSection, Visibility: visibility}})
		if text != "envelope\n\nopen" {
			t.Errorf("visibility %q: %q", visibility, text)
		}
	}
}
