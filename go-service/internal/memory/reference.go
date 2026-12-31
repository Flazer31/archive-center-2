package memory

import (
	"regexp"
	"strconv"
	"strings"
)

var persistentReference = regexp.MustCompile(`^([MNSRLmnsrl])(\d+)(?:\.(\d+))?$`)

// CanonicalReference normalizes a stored coordinate and preserves literal text.
func CanonicalReference(ref string) string {
	// Stored references normally already have this spelling. Leave padded,
	// lowercase, or long coordinates to the existing normalization below.
	if len(ref) >= 2 && strings.IndexByte("MNSRL", ref[0]) >= 0 {
		base, slot, effect := strings.Cut(ref[1:], ".")
		if shortCanonicalNumber(base) && (!effect || shortCanonicalNumber(slot)) {
			return ref
		}
	}
	m := persistentReference.FindStringSubmatch(strings.TrimSpace(ref))
	if m == nil {
		return ref
	}
	id, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil || id <= 0 {
		return ref
	}
	base := strings.ToUpper(m[1]) + strconv.FormatInt(id, 10)
	if m[3] == "" {
		return base
	}
	slot, err := strconv.ParseInt(m[3], 10, 64)
	if err != nil || slot <= 0 {
		return ref
	}
	return base + "." + strconv.FormatInt(slot, 10)
}

func shortCanonicalNumber(s string) bool {
	if len(s) == 0 || len(s) > 18 || s[0] == '0' {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// PersistentCase returns the persistent spelling of a lowercase name/memory
// ID. Callers must check exact temporary IDs and existence before using it.
func PersistentCase(id string) string {
	if len(id) < 2 || (id[0] != 'n' && id[0] != 'm') {
		return id
	}
	for _, c := range id[1:] {
		if c < '0' || c > '9' {
			return id
		}
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// ReferenceName prefers an exact entry, including a colliding lowercase ID.
func ReferenceName(names map[string]string, id string) string {
	if name, ok := names[id]; ok {
		return name
	}
	if name, ok := names[PersistentCase(id)]; ok {
		return name
	}
	return id
}
