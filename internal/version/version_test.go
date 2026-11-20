package version_test

import (
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/version"
)

// setBuildInfo overrides the package variables for a test and restores them on
// cleanup. Tests using it must NOT call t.Parallel(): the variables are
// package globals.
func setBuildInfo(t *testing.T, v, bt string) {
	t.Helper()

	origV, origBT := version.Version, version.BuildTime

	t.Cleanup(func() {
		version.Version = origV
		version.BuildTime = origBT
	})

	version.Version = v
	version.BuildTime = bt
}

//nolint:paralleltest // mutates package globals Version/BuildTime
func TestStringWithBuildTime(t *testing.T) {
	setBuildInfo(t, "v1.2.3", "2026-11-20T18:04:11Z")

	want := "v1.2.3 (built 2026-11-20T18:04:11Z)"
	if got := version.String(); got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

//nolint:paralleltest // mutates package globals Version/BuildTime
func TestStringWithoutBuildTime(t *testing.T) {
	setBuildInfo(t, "dev", "")

	if got := version.String(); got != "dev" {
		t.Errorf("String() = %q, want %q", got, "dev")
	}
}

//nolint:paralleltest // mutates package globals Version/BuildTime
func TestBuildTimeParsed(t *testing.T) {
	setBuildInfo(t, "v1.2.3", "not-a-time")

	if _, ok := version.BuildTimeParsed(); ok {
		t.Error("BuildTimeParsed() ok = true for invalid BuildTime, want false")
	}

	setBuildInfo(t, "v1.2.3", "2026-11-20T18:04:11Z")

	got, ok := version.BuildTimeParsed()
	if !ok {
		t.Fatal("BuildTimeParsed() ok = false, want true")
	}

	if got.Year() != 2026 || got.Hour() != 18 {
		t.Errorf("BuildTimeParsed() = %v, want 2026-11-20T18:04:11Z", got)
	}
}
