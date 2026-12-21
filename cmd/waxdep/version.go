package main

import (
	"strconv"
	"strings"
)

// Version grammar fragments, declared as named constants: the technical
// vocabulary of the Go module version grammar the eligibility rules parse.
const (
	versionPrefix    = "v"       // Go module versions are v-prefixed
	componentSep     = "."       // separates major, minor and patch
	prereleaseSep    = "-"       // starts the prerelease suffix
	buildSep         = "+"       // starts the build metadata
	versionParts     = 3         // major, minor and patch
	pseudoBasePrefix = "v0.0.0-" // the canonical pseudo-version base
	pseudoSegmentLen = 14        // hex characters of a pseudo-version's timestamp segment
)

// patchEligible reports whether the current→update step is a safe
// patch-level step: both parse as semantic versions with the same major and
// minor, neither carries a prerelease suffix, and neither is a
// pseudo-version. Equal versions are eligible too: a no-op step is still a
// well-formed one, and applying it changes nothing.
func patchEligible(current, update string) bool {
	return patchSkipReason(current, update) == reasonEligible
}

// patchSkipReason names the rule that blocks the current→update step, or
// returns the eligible token when the step is a safe patch-level one.
// Pseudo-versions are judged first, then prereleases, then the version
// shape: a version that does not parse is not a patch step.
func patchSkipReason(current, update string) string {
	if isPseudoVersion(current) || isPseudoVersion(update) {
		return skipPseudo
	}
	if hasPrerelease(current) || hasPrerelease(update) {
		return skipPrerelease
	}
	currentMajor, currentMinor, currentOK := semverMajorMinor(current)
	updateMajor, updateMinor, updateOK := semverMajorMinor(update)
	if !currentOK || !updateOK || currentMajor != updateMajor || currentMinor != updateMinor {
		return skipNotPatch
	}
	return reasonEligible
}

// semverMajorMinor parses the major and minor components of a canonical Go
// module version: a leading v, then three numeric components, then an
// optional prerelease and build suffix. A prerelease version still parses,
// because eligibility and shape are separate questions. The boolean reports
// whether the version has the canonical shape at all.
func semverMajorMinor(version string) (int, int, bool) {
	rest, ok := strings.CutPrefix(version, versionPrefix)
	if !ok || rest == "" || !isDigit(rest[0]) {
		return 0, 0, false
	}
	if core, _, found := strings.Cut(rest, buildSep); found {
		rest = core
	}
	if core, _, found := strings.Cut(rest, prereleaseSep); found {
		rest = core
	}
	parts := strings.Split(rest, componentSep)
	if len(parts) != versionParts {
		return 0, 0, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	if _, err := strconv.Atoi(parts[2]); err != nil {
		return 0, 0, false
	}
	return major, minor, true
}

// hasPrerelease reports whether version carries a prerelease suffix between
// its core and any build metadata: "v1.1.0-rc1" does, "v1.1.0" does not, and
// "v1.1.0+build-1" does not, because build metadata is not a prerelease.
func hasPrerelease(version string) bool {
	if core, _, found := strings.Cut(version, buildSep); found {
		version = core
	}
	return strings.Contains(version, prereleaseSep)
}

// isPseudoVersion reports whether version is a Go pseudo-version: the
// canonical v0.0.0- base, or any version containing a 14-hex-character
// segment — the timestamp every pseudo-version is built from — however the
// segments are punctuated. Pseudo-versions move with the underlying commit
// rather than the module's tags, so they are never treated as patch steps.
func isPseudoVersion(version string) bool {
	if strings.HasPrefix(version, pseudoBasePrefix) {
		return true
	}
	for _, segment := range strings.FieldsFunc(version, isPseudoSeparator) {
		if len(segment) == pseudoSegmentLen && isLowerHex(segment) {
			return true
		}
	}
	return false
}

// isPseudoSeparator reports whether a rune separates the segments a
// pseudo-version is punctuated with: the prerelease and the component
// separators.
func isPseudoSeparator(r rune) bool {
	return strings.ContainsRune(prereleaseSep+componentSep, r)
}

// isLowerHex reports whether s is non-empty lowercase hexadecimal.
func isLowerHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// isDigit reports whether b is an ASCII digit.
func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}
