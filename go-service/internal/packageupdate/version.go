package packageupdate

import (
	"regexp"
	"strconv"
	"strings"
)

// SameVersion compares nonempty version tags using the shared parser.
func SameVersion(left, right string) bool {
	return strings.TrimSpace(left) != "" && strings.TrimSpace(right) != "" && CompareVersions(left, right) == 0
}

// CompareVersions orders release tags by numeric release and prerelease.
func CompareVersions(left, right string) int {
	lv, lp := ParseVersion(left)
	rv, rp := ParseVersion(right)
	for i := range lv {
		if lv[i] > rv[i] {
			return 1
		}
		if lv[i] < rv[i] {
			return -1
		}
	}
	if lp == rp {
		return 0
	}
	if lp == "" {
		return 1
	}
	if rp == "" {
		return -1
	}
	return ComparePrerelease(lp, rp)
}

var numberedPrerelease = regexp.MustCompile(`([A-Za-z]+)([0-9]+)`)

// ComparePrerelease orders prerelease identifiers for the release check and installer.
func ComparePrerelease(a, b string) int {
	if a == b {
		return 0
	}
	left, right := prereleaseParts(a), prereleaseParts(b)
	for i := 0; i < len(left) || i < len(right); i++ {
		if i >= len(left) {
			return -1
		}
		if i >= len(right) {
			return 1
		}
		ln, lnum := strconv.Atoi(left[i])
		rn, rnum := strconv.Atoi(right[i])
		switch {
		case lnum == nil && rnum == nil:
			if ln < rn {
				return -1
			}
			if ln > rn {
				return 1
			}
		case lnum == nil && rnum != nil:
			return -1
		case lnum != nil && rnum == nil:
			return 1
		case left[i] != right[i]:
			return strings.Compare(left[i], right[i])
		}
	}
	return 0
}

func prereleaseParts(value string) []string {
	value = numberedPrerelease.ReplaceAllString(value, `$1.$2`)
	return strings.FieldsFunc(value, func(r rune) bool { return r == '.' || r == '-' || r == '_' })
}

// ParseVersion accepts release tags and compact prerelease spellings.
func ParseVersion(value string) ([3]int, string) {
	clean := VersionFromTag(value)
	clean, _, _ = strings.Cut(clean, "+")
	var parsed [3]int
	for i := range parsed {
		n := strings.IndexFunc(clean, func(r rune) bool { return r < '0' || r > '9' })
		if n < 0 {
			n = len(clean)
		}
		parsed[i], _ = strconv.Atoi(clean[:n])
		clean = clean[n:]
		if !strings.HasPrefix(clean, ".") || i == len(parsed)-1 {
			break
		}
		clean = clean[1:]
	}
	return parsed, strings.ToLower(strings.TrimLeft(strings.TrimSpace(clean), "-."))
}

// VersionFromTag preserves the machine version spelling while removing tag prefixes.
func VersionFromTag(value string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(value), "refs/tags/")
	return strings.TrimPrefix(strings.TrimPrefix(clean, "v"), "V")
}
