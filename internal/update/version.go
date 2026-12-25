// Package update keeps an installed release current: it finds newer stable
// releases, authenticates them, installs them the way the current copy was
// installed, and proves the new version starts before switching to it.
package update

import (
	"strings"

	"golang.org/x/mod/semver"
)

const repository = "synctune-open/sql-not-so-lite"

// stableVersion returns the version without its leading v when tag is a
// canonical vMAJOR.MINOR.PATCH release tag.
func stableVersion(tag string) (string, bool) {
	if !semver.IsValid(tag) || semver.Canonical(tag) != tag || semver.Prerelease(tag) != "" {
		return "", false
	}
	return strings.TrimPrefix(tag, "v"), true
}

// newer reports whether candidate is a stable version above current.
func newer(candidate, current string) bool {
	_, stable := stableVersion("v" + candidate)
	return stable && semver.IsValid("v"+current) && semver.Compare("v"+candidate, "v"+current) > 0
}

// isRelease reports whether version came from the release pipeline. Local
// builds use "dev" and snapshot packages use X.Y.Z-dev.COMMIT.
func isRelease(version string) bool {
	prerelease := semver.Prerelease("v" + version)
	return semver.IsValid("v"+version) && prerelease != "-dev" && !strings.HasPrefix(prerelease, "-dev.")
}
