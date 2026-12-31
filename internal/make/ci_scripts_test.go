package main

import (
	"bytes"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "zenhack.net/go/tempest/internal/server/database" // registers the sqlite3 driver for the session scrub test
)

// TestCheckTestSkipsGate covers the M7-02 fail-on-skip gate:
// scripts/check-test-skips.sh must reject a skipped sandbox-required test (or
// a run where no TestSandbox* test passed), while allowing the legitimate
// TestProjectQuotaAssigned skip on a filesystem without project quotas.
func TestCheckTestSkipsGate(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "check-test-skips.sh")

	const sandboxPass = "=== RUN   TestSandboxDropsPrivileges\n--- PASS: TestSandboxDropsPrivileges (0.10s)\n"
	cases := []struct {
		name    string
		log     string
		wantErr bool
		wantOut string
	}{
		{
			name: "passing sandbox suite with allowed quota skip",
			log: sandboxPass +
				"=== RUN   TestProjectQuotaAssigned\n" +
				"    diskquota_privileged_test.go:51: /usr/local/var/lib/sandstorm/grains is not on a filesystem mounted with project quotas\n" +
				"--- SKIP: TestProjectQuotaAssigned (0.00s)\nPASS\n",
			wantErr: false,
			wantOut: "OK (1 TestSandbox* passed, 1 skip(s) allowed)",
		},
		{
			name: "sandbox test skipped with env unset",
			log: "=== RUN   TestSandboxDropsPrivileges\n" +
				"    sandbox_privileged_test.go:347: set TEMPEST_PRIVILEGED_TESTS=1 to run the sandbox tests\n" +
				"--- SKIP: TestSandboxDropsPrivileges (0.00s)\nPASS\n",
			wantErr: true,
			wantOut: "disallowed SKIP: TestSandboxDropsPrivileges",
		},
		{
			name: "privileged test skipped with missing state directory",
			log: sandboxPass +
				"=== RUN   TestProjectQuotaAssigned\n" +
				"    diskquota_privileged_test.go:50: cannot use state directory /usr/local/var/lib/tmp/tempest: permission denied\n" +
				"--- SKIP: TestProjectQuotaAssigned (0.00s)\n",
			wantErr: true,
			wantOut: "disallowed SKIP: TestProjectQuotaAssigned",
		},
		{
			name: "cgroup test skipped on host without cgroup v2",
			log: sandboxPass +
				"=== RUN   TestCgroupCreatedWithLimits\n" +
				"    sandbox_privileged_test.go:481: cgroup v2 is not available on this host\n" +
				"--- SKIP: TestCgroupCreatedWithLimits (0.00s)\n",
			wantErr: true,
			wantOut: "disallowed SKIP: TestCgroupCreatedWithLimits",
		},
		{
			name:    "no TestSandbox test ran",
			log:     "=== RUN   TestSomethingElse\n--- PASS: TestSomethingElse (0.00s)\nPASS\n",
			wantErr: true,
			wantOut: "no TestSandbox* test passed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "test.log")
			if err := os.WriteFile(logPath, []byte(tc.log), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script, logPath)
			out, err := cmd.CombinedOutput()
			if tc.wantErr && err == nil {
				t.Fatalf("check-test-skips.sh accepted a disallowed log:\n%s", out)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("check-test-skips.sh rejected an allowed log: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), tc.wantOut) {
				t.Fatalf("output %q does not contain %q", out, tc.wantOut)
			}
		})
	}
}

// TestRunPrivilegedTestsRequiresEnv covers the M7-02 DoD clause that the
// privileged job fails when TEMPEST_PRIVILEGED_TESTS is unset: the wrapper
// refuses before running any tests, so a missing env var cannot become a green
// all-skipped run.
func TestRunPrivilegedTestsRequiresEnv(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "run-privileged-tests.sh")
	cmd := exec.Command("bash", script)
	// Keep only PATH/HOME: the wrapper must not see TEMPEST_PRIVILEGED_TESTS.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("run-privileged-tests.sh ran without TEMPEST_PRIVILEGED_TESTS:\n%s", out)
	}
	if !strings.Contains(string(out), "TEMPEST_PRIVILEGED_TESTS=1 is required") {
		t.Fatalf("failure does not explain the missing env var:\n%s", out)
	}
}

// TestCollectCIArtifactsScrubsSessionKey covers M7-02 R5 and the pitfall "do
// not upload the session key": the collector copies the database, redacts
// secret settings, deletes session rows, vacuums replaced values out of the
// file, and never copies the session-key file.
func TestCollectCIArtifactsScrubsSessionKey(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "collect-ci-artifacts.sh")

	stateDir := t.TempDir()
	sandstormDir := filepath.Join(stateDir, "sandstorm")
	grainDir := filepath.Join(sandstormDir, "grains", "g1")
	if err := os.MkdirAll(grainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const sessionKey = "SESSION-KEY-MUST-NOT-LEAK"
	if err := os.WriteFile(filepath.Join(sandstormDir, "session-key"), []byte(sessionKey), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(grainDir, "debug.log"), []byte("app debug output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testLog := filepath.Join(t.TempDir(), "test-output.log")
	if err := os.WriteFile(testLog, []byte("--- FAIL: TestSomething\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const (
		secretSetting = "hunter2-smtp-password" //nolint:gosec // fixture value for secret-display tests, not a credential
		publicSetting = "public-trust-root"
		sessionID     = "session-row-id-must-be-deleted"
	)
	dbPath := filepath.Join(sandstormDir, "sandstorm.sqlite3")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE settings(name TEXT PRIMARY KEY NOT NULL, value TEXT NOT NULL, updatedAt INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE sessions(id TEXT PRIMARY KEY NOT NULL, accountId TEXT NOT NULL)`,
		`INSERT INTO settings(name, value) VALUES ('BASE_URL', 'https://tempest.example')`,
		`INSERT INTO settings(name, value) VALUES ('SMTP_PASSWORD', '` + secretSetting + `')`,
		`INSERT INTO settings(name, value) VALUES ('APP_INDEX_PUBLIC_KEY', '` + publicSetting + `')`,
		`INSERT INTO sessions(id, accountId) VALUES ('` + sessionID + `', 'acc1')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(t.TempDir(), "artifacts")
	cmd := exec.Command("bash", script, outDir)
	cmd.Env = append(os.Environ(),
		"TEMPEST_LOCALSTATEDIR="+stateDir,
		"CI_TEST_LOG="+testLog,
		"CI_E2E_LOG=",
		"SUDO_UID=",
		"SUDO_GID=",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("collect-ci-artifacts.sh failed: %v\n%s", err, out)
	}

	if _, err := os.Stat(filepath.Join(outDir, "session-key")); !os.IsNotExist(err) {
		t.Fatalf("the session key was copied into the artifacts (stat err = %v)", err)
	}
	if got, err := os.ReadFile(filepath.Join(outDir, "test-output.log")); err != nil ||
		string(got) != "--- FAIL: TestSomething\n" {
		t.Fatalf("test-output.log = %q (err %v), want the captured run log", got, err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "app-logs")); err != nil {
		t.Fatalf("app-logs directory missing: %v", err)
	}
	readme, err := os.ReadFile(filepath.Join(outDir, "README.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "session-key") {
		t.Fatalf("README does not say the session key is excluded:\n%s", readme)
	}

	// The collected database: secret redacted, public key intact, sessions gone,
	// and the original values absent from the file bytes (VACUUM).
	copied := filepath.Join(outDir, "sandstorm.sqlite3")
	raw, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{secretSetting, sessionID, sessionKey} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Errorf("collected database still contains %q in its file bytes", forbidden)
		}
	}
	cdb, err := sql.Open("sqlite3", copied)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cdb.Close() }()
	var smtp, pub string
	if err := cdb.QueryRow(`SELECT value FROM settings WHERE name = 'SMTP_PASSWORD'`).Scan(&smtp); err != nil {
		t.Fatal(err)
	}
	if smtp != "[REDACTED]" {
		t.Errorf("SMTP_PASSWORD = %q, want [REDACTED]", smtp)
	}
	if err := cdb.QueryRow(`SELECT value FROM settings WHERE name = 'APP_INDEX_PUBLIC_KEY'`).Scan(&pub); err != nil {
		t.Fatal(err)
	}
	if pub != publicSetting {
		t.Errorf("APP_INDEX_PUBLIC_KEY = %q, want %q", pub, publicSetting)
	}
	var sessions int
	if err := cdb.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Errorf("sessions rows = %d, want 0", sessions)
	}
}
