package servermain

import (
	"io"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"testing"

	"zenhack.net/go/tempest/internal/server/settings"
)

func TestListenAddress(t *testing.T) {
	t.Parallel()

	cases := []struct {
		bind, port string
		want       string
	}{
		{"", "6080", ":6080"},
		{"127.0.0.1", "6080", "127.0.0.1:6080"},
		{"0.0.0.0", "6080", "0.0.0.0:6080"},
		{"::", "6080", "[::]:6080"},
		{"[::]", "6080", "[::]:6080"},
		{"2001:db8::1", "6080", "[2001:db8::1]:6080"},
		{"[2001:db8::1]", "6080", "[2001:db8::1]:6080"},
		{"  ::  ", "6080", "[::]:6080"},
		{"example.com", "6080", "example.com:6080"},
	}

	for _, c := range cases {
		if got := listenAddress(c.bind, c.port); got != c.want {
			t.Errorf("listenAddress(%q, %q) = %q, want %q", c.bind, c.port, got, c.want)
		}
	}
}

func TestHTTPConfigBaseURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		cfg  HTTPConfig
		want string
	}{
		{HTTPConfig{RootDomain: "example.com", DefaultTLS: false}, "http://example.com"},
		{HTTPConfig{RootDomain: "example.com", DefaultTLS: true}, "https://example.com"},
		{HTTPConfig{RootDomain: "[::1]:6080", DefaultTLS: false}, "http://[::1]:6080"},
	}

	for _, c := range cases {
		if got := c.cfg.BaseURL(); got != c.want {
			t.Errorf("BaseURL() = %q, want %q", got, c.want)
		}
	}
}

type fakeSource map[string]string

func (f fakeSource) GetString(name string) string { return f[name] }
func (f fakeSource) GetUint16(string) uint16      { return 0 }
func (f fakeSource) GetBool(name string) bool     { return f[name] == "true" }
func (f fakeSource) GetInt(name string) int {
	n, _ := strconv.Atoi(f[name])
	return n
}
func (f fakeSource) Names() []string {
	ret := make([]string, 0, len(f))
	for name := range f {
		ret = append(ret, name)
	}
	sort.Strings(ret)
	return ret
}

func TestHTTPConfigFromSettings(t *testing.T) {
	t.Parallel()

	src := fakeSource{
		"BASE_URL":     "https://example.com",
		"BIND_ADDRESS": "::1",
		"HTTP_PORT":    "6080",
		"HTTPS_PORT":   "6443",
	}
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := HTTPConfigFromSettings(lg, src)

	if cfg.BindAddress != "::1" {
		t.Errorf("BindAddress = %q, want %q", cfg.BindAddress, "::1")
	}
	if got, want := listenAddress(cfg.BindAddress, cfg.Port), "[::1]:6080"; got != want {
		t.Errorf("HTTP listen address = %q, want %q", got, want)
	}
	if got, want := cfg.BaseURL(), "https://example.com"; got != want {
		t.Errorf("BaseURL = %q, want %q", got, want)
	}
}

// TestHTTP3Setting: HTTP3_ENABLED defaults to false, an env override reaches
// HTTPConfig.HTTP3, and the setting is restart-required (M15-01 R2, R7).
func TestHTTP3Setting(t *testing.T) {
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	unset := settings.NewLayeredWithEnv(func(string) string { return "" }, nil)
	if unset.GetBool("HTTP3_ENABLED") {
		t.Error("HTTP3_ENABLED default = true, want false")
	}
	cfg := HTTPConfigFromSettings(lg, unset)
	if cfg.HTTP3 {
		t.Error("HTTPConfig.HTTP3 = true by default, want false")
	}

	env := settings.NewLayeredWithEnv(func(name string) string {
		if name == "HTTP3_ENABLED" {
			return "true"
		}
		return ""
	}, nil)
	cfg = HTTPConfigFromSettings(lg, env)
	if !cfg.HTTP3 {
		t.Error("HTTPConfig.HTTP3 = false, want true from the HTTP3_ENABLED env override")
	}
	if !settings.RestartRequired("HTTP3_ENABLED") {
		t.Error("RestartRequired(HTTP3_ENABLED) = false, want true")
	}
}

// TestHTTP3SettingEnvOverride covers M15-03 R3: HTTP3_ENABLED is read through
// the real layered source (env > database > schema default) into
// HTTPConfig.HTTP3, and a stored database value applies at startup because the
// setting is restart-required.
func TestHTTP3SettingEnvOverride(t *testing.T) {
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))

	emptyEnv := func(string) string { return "" }
	src := settings.NewLayeredWithEnv(emptyEnv, db)
	cfg := HTTPConfigFromSettings(lg, src)
	if cfg.HTTP3 {
		t.Error("HTTPConfig.HTTP3 = true with no env or stored value, want the schema default false")
	}

	// A value stored in the database takes effect at the next startup.
	if err := db.SetSettingValue("HTTP3_ENABLED", "true", ""); err != nil {
		t.Fatalf("SetSettingValue(HTTP3_ENABLED) = %v", err)
	}
	cfg = HTTPConfigFromSettings(lg, src)
	if !cfg.HTTP3 {
		t.Error("HTTPConfig.HTTP3 = false, want true from the stored database value")
	}
	if !settings.RestartRequired("HTTP3_ENABLED") {
		t.Error("RestartRequired(HTTP3_ENABLED) = false, want true (startup listener setting)")
	}

	// The environment still wins over the database.
	envOff := settings.NewLayeredWithEnv(func(name string) string {
		if name == "HTTP3_ENABLED" {
			return "false"
		}
		return ""
	}, db)
	cfg = HTTPConfigFromSettings(lg, envOff)
	if cfg.HTTP3 {
		t.Error("HTTPConfig.HTTP3 = true, want false when the environment overrides the stored true")
	}
}

func TestListenAddressIPv6Loopback(t *testing.T) {
	t.Parallel()

	l, err := net.Listen("tcp", listenAddress("::1", "0"))
	if err != nil {
		t.Skipf("IPv6 loopback is not available: %v", err)
	}
	defer func() { _ = l.Close() }()
	if !strings.HasPrefix(l.Addr().String(), "[::1]:") {
		t.Errorf("listener bound to %q, want an [::1] address", l.Addr())
	}
}
