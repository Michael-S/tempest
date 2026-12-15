package logging

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestIsSecret(t *testing.T) {
	for _, name := range []string{
		"GITHUB_CLIENT_SECRET",
		"SMTP_PASSWORD",
		"GOOGLE_CLIENT_SECRET",
		"github_client_secret",
	} {
		if !IsSecret(name) {
			t.Errorf("%s must be treated as a secret", name)
		}
	}
	for _, name := range []string{
		"GOOGLE_CLIENT_ID",
		"BASE_URL",
		"HTTPS_CERT_FILE",
		"SECRETARY",
		"APP_INDEX_PUBLIC_KEY",
		"app_index_public_key",
	} {
		if IsSecret(name) {
			t.Errorf("%s must not be treated as a secret", name)
		}
	}
}

// TestSecretsNotLogged covers R1: a secret logged under its setting name never
// reaches the output, while a non-secret attribute keeps its value.
func TestSecretsNotLogged(t *testing.T) {
	const secret = "ghs_super-secret-value"
	var buf bytes.Buffer
	lg := NewLoggerTo(&buf)

	// Trigger an error path of the kind a provider factory or login handler
	// logs, and include both a secret and a harmless attribute.
	lg.Error("auth: google login disabled",
		"GOOGLE_CLIENT_SECRET", secret,
		"GITHUB_CLIENT_SECRET", secret,
		"reason", "missing client id",
	)

	out := buf.String()
	if strings.Contains(out, secret) {
		t.Fatalf("log output contains the secret:\n%s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("log output does not show the redaction marker:\n%s", out)
	}
	if !strings.Contains(out, "missing client id") {
		t.Fatalf("redaction must not hide non-secret attributes:\n%s", out)
	}
	// The key stays visible so an operator knows which setting was involved.
	if !strings.Contains(out, "GOOGLE_CLIENT_SECRET") {
		t.Fatalf("redaction must keep the attribute key:\n%s", out)
	}
}

// TestSecretValueTypeRedacts checks the belt-and-braces wrapper: a Secret
// never prints, whatever formatting verb is used.
func TestSecretValueTypeRedacts(t *testing.T) {
	const raw = "top-secret"
	s := Secret(raw)
	for _, got := range []string{
		s.String(),
		fmt.Sprint(s),
		fmt.Sprintf("%v %s %+v %#v", s, s, s, s),
	} {
		if strings.Contains(got, raw) {
			t.Fatalf("Secret formatting leaked the value: %q", got)
		}
	}
	if s.Reveal() != raw {
		t.Fatalf("Reveal must return the raw value")
	}

	var buf bytes.Buffer
	lg := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: RedactAttr}))
	lg.Info("config", "secret", s, "CLIENT_SECRET", s)
	if strings.Contains(buf.String(), raw) {
		t.Fatalf("structured logging leaked the secret:\n%s", buf.String())
	}
}
