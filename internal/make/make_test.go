package main

import (
	"reflect"
	"testing"
	"time"
)

// TestLdflagsForTempest: `tempest` always carries the build date and carries
// the pinned release key / manifest URL only when the build-time env vars are
// set; other executables get no ldflags (M5-05a R1, R3).
func TestLdflagsForTempest(t *testing.T) {
	now := time.Date(2026, 12, 14, 21, 30, 0, 0, time.UTC)
	t.Setenv("TEMPEST_BUILD_RELEASE_KEY", "")
	t.Setenv("TEMPEST_BUILD_MANIFEST_URL", "")

	got := ldflagsFor("tempest", now)
	want := []string{"-ldflags", "-X main.buildDate=2026-12-14T21:30:00Z"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ldflagsFor(tempest) = %q, want %q", got, want)
	}

	t.Setenv("TEMPEST_BUILD_RELEASE_KEY", "00112233")
	t.Setenv("TEMPEST_BUILD_MANIFEST_URL", "https://releases.example.test/{channel}.json")
	got = ldflagsFor("tempest", now)
	want = []string{"-ldflags", "-X main.buildDate=2026-12-14T21:30:00Z" +
		" -X zenhack.net/go/tempest/internal/server/update.pinnedReleaseKey=00112233" +
		" -X zenhack.net/go/tempest/internal/server/update.pinnedManifestURL=https://releases.example.test/{channel}.json"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ldflagsFor(tempest) with env = %q, want %q", got, want)
	}

	if got := ldflagsFor("test-app", now); got != nil {
		t.Errorf("ldflagsFor(test-app) = %q, want nil", got)
	}

	// The go command rejects build flags that appear after the package path,
	// so goBuildArgs must place -ldflags before ./cmd/tempest.
	got = goBuildArgs("tempest", now)
	want = []string{"build", "-v", "-o", "_build/tempest",
		"-ldflags", "-X main.buildDate=2026-12-14T21:30:00Z" +
			" -X zenhack.net/go/tempest/internal/server/update.pinnedReleaseKey=00112233" +
			" -X zenhack.net/go/tempest/internal/server/update.pinnedManifestURL=https://releases.example.test/{channel}.json",
		"./cmd/tempest"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("goBuildArgs(tempest) = %q, want %q", got, want)
	}
}

func TestSpkPackArgsWithoutInclude(t *testing.T) {
	got := spkPackArgs("", "./sandstorm-keyring", "../../_build/test-app.spk")
	want := []string{
		"pack",
		"--keyring", "./sandstorm-keyring",
		"../../_build/test-app.spk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spkPackArgs() = %q, want %q", got, want)
	}
}

func TestSpkPackArgsWithInclude(t *testing.T) {
	got := spkPackArgs("/opt/sandstorm/usr/include", "keyring", "out.spk")
	want := []string{
		"pack",
		"-I", "/opt/sandstorm/usr/include",
		"--keyring", "keyring",
		"out.spk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spkPackArgs() = %q, want %q", got, want)
	}
}

// TestTestAppSpkArgsReadsIncludeEnv proves the SANDSTORM_INCLUDE environment
// variable is wired through to the spk invocation, not just accepted by the
// helper.
func TestTestAppSpkArgsReadsIncludeEnv(t *testing.T) {
	t.Setenv("SANDSTORM_INCLUDE", "/sandstorm/src/bundle/usr/include")

	got := testAppSpkArgs()
	want := []string{
		"pack",
		"-I", "/sandstorm/src/bundle/usr/include",
		"--keyring", "./sandstorm-keyring",
		"../../_build/test-app.spk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("testAppSpkArgs() = %q, want %q", got, want)
	}
}
