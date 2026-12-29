package memory

import (
	"slices"
	"strings"
)

type ReferencePlacement string

const (
	ReferenceSubSection   ReferencePlacement = "sub_section"
	ReferenceStaticPrefix ReferencePlacement = "static_prefix"
)

// The visibility of a reference block. An empty one is public; any value that
// is not public is treated as secret.
const (
	ReferencePublic = "public"
	ReferenceSecret = "secret"
)

type ReferenceBlock struct {
	Source string `json:"source"`
	// Visibility says who may read the block ("" is public).
	Visibility       string             `json:"visibility,omitempty"`
	SubSectionHeader string             `json:"sub_section_header,omitempty"`
	Content          string             `json:"content"`
	Placement        ReferencePlacement `json:"placement"`
	BudgetChars      int                `json:"budget_chars"`
	UsedChars        int                `json:"used_chars"`
	Priority         int                `json:"priority"`
}

// Public reports a block that may be written into a public envelope. An
// unknown visibility is not public, so a misspelled one never shows a secret.
func (b ReferenceBlock) Public() bool {
	switch strings.ToLower(strings.TrimSpace(b.Visibility)) {
	case "", ReferencePublic:
		return true
	}
	return false
}

// FormatReferenceBlocks appends subsections to an existing public envelope
// and returns prefix blocks as metadata. Lower priorities come first, with
// ties retaining the caller's order. A block that is not public is in neither
// the text nor the returned blocks.
func FormatReferenceBlocks(envelope string, blocks []ReferenceBlock) (string, []ReferenceBlock) {
	ordered := slices.Clone(blocks)
	slices.SortStableFunc(ordered, func(a, b ReferenceBlock) int {
		if a.Priority < b.Priority {
			return -1
		}
		if a.Priority > b.Priority {
			return 1
		}
		return 0
	})
	var out strings.Builder
	out.WriteString(envelope)
	var prefix []ReferenceBlock
	for _, block := range ordered {
		if block.Content == "" || !block.Public() {
			continue
		}
		switch block.Placement {
		case ReferenceStaticPrefix:
			prefix = append(prefix, block)
		case ReferenceSubSection:
			if out.Len() != 0 {
				out.WriteString("\n\n")
			}
			if block.SubSectionHeader != "" {
				out.WriteString(block.SubSectionHeader)
				out.WriteByte('\n')
			}
			out.WriteString(block.Content)
		}
	}
	return out.String(), prefix
}
