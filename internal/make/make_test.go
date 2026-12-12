package main

import (
	"reflect"
	"testing"
)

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
