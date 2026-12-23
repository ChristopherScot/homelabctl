package main

import (
	"testing"
)

// The updater treats "dev" as a local build and leaves it alone.
func TestVersionAlwaysAnswers(t *testing.T) {
	if version() == "" {
		t.Error("version() is empty; it must fall back to the build info, then to \"dev\"")
	}
}

func TestPickVersion(t *testing.T) {
	for _, tc := range []struct {
		name, ldflags, module, want string
	}{
		{"release binary", "v1.2.3", "v1.2.3", "v1.2.3"},
		// go install embeds the module version without the release
		// flags.
		{"go install", "", "v1.2.3", "v1.2.3"},
		{"local go build", "", "(devel)", "dev"},
		{"no build info at all", "", "", "dev"},
		// Preserve builds from untagged commits during self-update.
		{"pseudo-version", "", "v1.21.1-0.20261026015910-0fa740d72a1f", "dev"},
		// A module with no tags can use a v0.0.0 prefix.
		{"untagged pseudo-version", "", "v0.0.0-20261026020159-df3906439210", "dev"},
		{"prerelease tag", "", "v1.2.3-rc1", "v1.2.3-rc1"},
		{"dirty working tree", "", "v1.21.1-0.20261026015910-0fa740d72a1f+dirty", "dev"},
		// IsPseudoVersion returns false here. Canonical strips +dirty
		// so pickVersion can spot a modified checkout.
		{"tagged but dirty", "", "v0.1.0+dirty", "dev"},
		{"not a version at all", "", "garbage", "dev"},
		{"ldflags wins", "v9.9.9", "v1.2.3", "v9.9.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pickVersion(tc.ldflags, tc.module); got != tc.want {
				t.Errorf("pickVersion(%q, %q) = %q, want %q",
					tc.ldflags, tc.module, got, tc.want)
			}
		})
	}
}

func TestIsNewer(t *testing.T) {
	for _, tc := range []struct {
		latest, current string
		want            bool
		why             string
	}{
		{"v1.2.0", "v1.1.0", true, "ordinary bump"},
		{"v1.1.0", "v1.2.0", false, "older is not newer"},
		{"v1.1.0", "v1.1.0", false, "equal is not newer"},
		{"v1.1.1", "v1.1", true, "an omitted patch reads as .0"},

		// String comparison would put v1.10.0 before v1.2.0.
		{"v1.10.0", "v1.2.0", true, "10 is newer than 2, not older"},
		{"v1.2.0", "v1.10.0", false, "and the reverse still holds"},
		{"v2.0.0", "v1.99.99", true, "major wins over any minor"},

		{"v1.0.0", "v1.0.0-rc1", true, "release supersedes its rc"},
		{"v1.0.0-rc1", "v1.0.0", false, "an rc does not supersede the release"},

		{"not-a-version", "v1.0.0", false, "unparseable latest"},
		{"v1.0.0", "garbage", false, "unparseable current"},
		{"dev", "v1.0.0", false, "a dev build is not a version"},
	} {
		if got := isNewer(tc.latest, tc.current); got != tc.want {
			t.Errorf("isNewer(%q, %q) = %v, want %v (%s)",
				tc.latest, tc.current, got, tc.want, tc.why)
		}
	}
}

// semver.IsValid requires a leading v. Tags and linker flags can omit it.
func TestEnsureVAcceptsEitherSpelling(t *testing.T) {
	for _, in := range []string{"1.2.3", "v1.2.3"} {
		if got := ensureV(in); got != "v1.2.3" {
			t.Errorf("ensureV(%q) = %q, want %q", in, got, "v1.2.3")
		}
	}
	if !isNewer(ensureV("1.10.0"), ensureV("v1.2.0")) {
		t.Error("a mixed-spelling comparison did not reach semver intact")
	}
}
