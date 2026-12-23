package config

import (
	"regexp"
	"strings"
)

// The generated workflow does not publish short Git SHA tags. Using one in a
// manifest can leave the pod in ImagePullBackOff.
var abbreviatedSHA = regexp.MustCompile(`:[0-9a-f]{7,12}$`)

// IsAbbreviatedSHA reports whether ref ends in a tag of 7 to 12 lowercase
// hexadecimal digits. It skips SHA-256 digest references.
func IsAbbreviatedSHA(ref string) bool {
	ref = strings.TrimSpace(ref)
	if strings.Contains(ref, "@sha256:") {
		return false
	}
	return abbreviatedSHA.MatchString(ref)
}

var imageLine = regexp.MustCompile(`^\s*image:\s*(\S+)\s*$`)

// ImageRefInLine extracts the reference from a line containing an image field
// and one value without spaces.
func ImageRefInLine(line string) (string, bool) {
	m := imageLine.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	return m[1], true
}
