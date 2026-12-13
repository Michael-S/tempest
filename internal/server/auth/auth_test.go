package auth

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"zenhack.net/go/tempest/internal/server/settings"
)

type fakeProvider struct {
	typ string
}

func (p fakeProvider) Type() string { return p.typ }

func (p fakeProvider) LoginURL(state State) (string, error) {
	return "https://provider.example/authorize?state=" + state.Value, nil
}

func (p fakeProvider) HandleCallback(r *http.Request, state State) (Result, error) {
	return Result{}, errors.New("not configured")
}

// fakeSettings is a settings.Source backed by a map, for provider factories.
type fakeSettings map[string]string

func (f fakeSettings) GetString(name string) string { return f[name] }
func (f fakeSettings) GetUint16(name string) uint16 { return 0 }
func (f fakeSettings) GetBool(name string) bool     { return false }
func (f fakeSettings) GetInt(name string) int       { return 0 }
func (f fakeSettings) Names() []string {
	names := make([]string, 0, len(f))
	for name := range f {
		names = append(names, name)
	}
	return names
}

func TestRegistryRegisterAndGet(t *testing.T) {
	reg := NewRegistry()
	p := fakeProvider{typ: "fake"}
	reg.Register(p)

	got, ok := reg.Get("fake")
	if !ok {
		t.Fatal("Get must find a registered provider")
	}
	if got.Type() != "fake" {
		t.Fatalf("Get returned provider %q", got.Type())
	}
	if _, ok := reg.Get("other"); ok {
		t.Fatal("Get must not invent a provider")
	}
	if all := reg.All(); len(all) != 1 || all[0].Type() != "fake" {
		t.Fatalf("All returned %v", all)
	}
}

func TestRegistryRejectsDuplicateAndEmptyTypes(t *testing.T) {
	reg := NewRegistry()
	reg.Register(fakeProvider{typ: "fake"})
	mustPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s did not panic", name)
			}
		}()
		fn()
	}
	mustPanic("duplicate type", func() { reg.Register(fakeProvider{typ: "fake"}) })
	mustPanic("empty type", func() { reg.Register(fakeProvider{typ: ""}) })
}

func TestMissingSettingsDisablesProvider(t *testing.T) {
	var buf bytes.Buffer
	lg := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reg := NewRegistry()
	reg.Load(fakeSettings{}, lg, Factory{
		Type: "google",
		Build: func(src settings.Source) (Provider, error) {
			if src.GetString("GOOGLE_CLIENT_ID") == "" {
				return nil, &MissingSettingsError{Names: []string{"GOOGLE_CLIENT_ID"}}
			}
			return fakeProvider{typ: "google"}, nil
		},
	})

	if _, ok := reg.Get("google"); ok {
		t.Fatal("a provider with missing settings must not be registered")
	}
	out := buf.String()
	if !strings.Contains(out, "google login disabled: GOOGLE_CLIENT_ID not set") {
		t.Fatalf("warning missing from log: %q", out)
	}
	if n := strings.Count(out, "level=WARN"); n != 1 {
		t.Fatalf("expected exactly one warning, got %d: %q", n, out)
	}
}

func TestLoadRegistersConfiguredProvider(t *testing.T) {
	reg := NewRegistry()
	lg := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	reg.Load(fakeSettings{"FAKE_CLIENT_ID": "id"}, lg, Factory{
		Type: "fake",
		Build: func(src settings.Source) (Provider, error) {
			if src.GetString("FAKE_CLIENT_ID") == "" {
				return nil, &MissingSettingsError{Names: []string{"FAKE_CLIENT_ID"}}
			}
			return fakeProvider{typ: "fake"}, nil
		},
	})
	if _, ok := reg.Get("fake"); !ok {
		t.Fatal("a provider with complete settings must be registered")
	}
}

func TestPKCEChallengeMatchesRFC7636(t *testing.T) {
	// RFC 7636 Appendix B.
	st := State{
		Value:        "state",
		PKCEVerifier: "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk",
	}
	const want = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := st.PKCEChallenge(); got != want {
		t.Fatalf("PKCEChallenge() = %q, want %q", got, want)
	}
}

func TestNewStateIsRandomAndCarriesInvite(t *testing.T) {
	a, err := NewState("invite-token")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewState("invite-token")
	if err != nil {
		t.Fatal(err)
	}
	if a.Value == "" || a.PKCEVerifier == "" {
		t.Fatal("NewState must fill Value and PKCEVerifier")
	}
	if a.Value == b.Value || a.PKCEVerifier == b.PKCEVerifier {
		t.Fatal("two states must not share random values")
	}
	if a.InviteToken != "invite-token" {
		t.Fatalf("InviteToken = %q", a.InviteToken)
	}
}
