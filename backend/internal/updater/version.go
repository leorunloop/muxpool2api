// Package updater implements release discovery, background checking and
// install/rollback for the muxpool2api Go gateway.
//
// Long-lived goroutines created here are owned by a Service and joined by Close.
package updater

import (
	"os"
	"regexp"
	"runtime"
	"strings"

	"golang.org/x/mod/semver"
)

// Version is the gateway version reported by /updates and compared against
// GitHub releases. It is a var so release builds (or tests) can override it
// with -ldflags "-X muxpool2api/backend/internal/updater.Version=1.2.3".
var Version = "1.0.0"

var (
	stableTagRE  = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	numericVerRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	repositoryRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	defaultAsset = "muxpool2api-" + runtime.GOOS + "-" + runtime.GOARCH + map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"]
)

// IsStableTag reports whether tag is exactly a stable, canonical vX.Y.Z tag.
// Prereleases, build metadata, leading zeros, missing or doubled "v" prefixes
// are all rejected. Semver comparison always goes through x/mod/semver.
func IsStableTag(tag string) bool {
	if !stableTagRE.MatchString(tag) || !strings.HasPrefix(tag, "v") {
		return false
	}
	return semver.IsValid(tag) && semver.Canonical(tag) == tag && semver.Prerelease(tag) == "" && semver.Build(tag) == ""
}

// tagOf accepts either "1.2.3" or "v1.2.3" and returns the canonical tag, or
// "" when the input is not a pure stable release.
func tagOf(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "v") {
		if IsStableTag(v) {
			return v
		}
		return ""
	}
	if IsStableTag("v" + v) {
		return "v" + v
	}
	return ""
}

// IsNewer reports whether candidate is a strictly higher stable version than
// current. Either side may carry an optional "v" prefix; anything that is not
// a pure X.Y.Z version (drafts, prereleases, "dev") never compares as newer.
func IsNewer(candidate, current string) bool {
	a, b := tagOf(candidate), tagOf(current)
	if a == "" || b == "" {
		return false
	}
	return semver.Compare(a, b) > 0
}

// normalizeTarget accepts the rollback payload's version ("1.2.3" or
// "v1.2.3") and returns "1.2.3". It is stricter than Python's lstrip("v") on
// purpose: only one lowercase v is allowed and prereleases are rejected.
func normalizeTarget(input string) (string, bool) {
	s := strings.TrimSpace(input)
	s = strings.TrimPrefix(s, "v")
	if !numericVerRE.MatchString(s) || !IsStableTag("v"+s) {
		return "", false
	}
	return s, true
}

// ValidRepository reports whether the MUXPOOL2API_UPDATE_REPO override is acceptable.
func ValidRepository(repo string) bool {
	return repositoryRE.MatchString(repo)
}

// RepositoryFromEnv returns MUXPOOL2API_UPDATE_REPO when it is valid, else fallback.
// The environment value is never trimmed: whitespace makes it invalid.
func RepositoryFromEnv(fallback string) string {
	if env, ok := os.LookupEnv("MUXPOOL2API_UPDATE_REPO"); ok && ValidRepository(env) {
		return env
	}
	if ValidRepository(fallback) {
		return fallback
	}
	return DefaultRepository
}
