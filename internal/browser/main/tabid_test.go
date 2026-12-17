//go:build js && wasm

// These tests only build and run for the wasm shell. Run them with
// ./scripts/run-wasm-tests.sh (or GOOS=js GOARCH=wasm go test -exec=...);
// plain `go test` on the host cannot build syscall/js packages.
package browsermain

import (
	"strings"
	"testing"
)

func TestValidTabID(t *testing.T) {
	cases := []struct {
		name string
		id   string
		want bool
	}{
		{"22-char base64url", "AAAAAAAAAAAAAAAAAAAAAA", true},
		{"minimum 16 chars", "AAAAAAAAAAAAAAAA", true},
		{"maximum 64 chars", strings.Repeat("a", 64), true},
		{"url alphabet", "abcdEFGH01234567_-ijkl", true},
		{"empty", "", false},
		{"short", "abc", false},
		{"15 chars", strings.Repeat("A", 15), false},
		{"longer than 64", strings.Repeat("A", 65), false},
		{"padding", "AAAAAAAAAAAAAAAAAAAAA=", false},
		{"invalid char", "AAAAAAAAAAAAAAAAAAAAA!", false},
		{"leading newline", "\nAAAAAAAAAAAAAAAAAAAAAA", false},
		{"trailing crlf", "AAAAAAAAAAAAAAAAAAAAAA\r\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validTabID(tc.id); got != tc.want {
				t.Errorf("validTabID(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}
