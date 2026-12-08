package memory

import "strings"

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
