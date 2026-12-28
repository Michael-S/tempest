package spk

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestSpkDevHelperProcess is re-executed as the fake app process by the dev
// tests. It only serves when GO_WANT_SPK_DEV_HELPER is set, so a normal test
// run treats it as a no-op.
func TestSpkDevHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SPK_DEV_HELPER") != "1" {
		return
	}
	port := os.Getenv("SPK_DEV_APP_PORT")
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Sandstorm-App-Reply", "ok")
		w.Header().Set("X-Sandstorm-Secret", "must-not-reach-the-browser")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"username":    r.Header.Get("X-Sandstorm-Username"),
			"userId":      r.Header.Get("X-Sandstorm-User-Id"),
			"permissions": r.Header.Get("X-Sandstorm-Permissions"),
			"sessionType": r.Header.Get("X-Sandstorm-Session-Type"),
			"basePath":    r.Header.Get("X-Sandstorm-Base-Path"),
			"handle":      r.Header.Get("X-Sandstorm-Preferred-Handle"),
			"appCustom":   r.Header.Get("X-Sandstorm-App-Custom"),
			"host":        r.Host,
			"url":         r.URL.Path,
		})
	})
	srv := &http.Server{Handler: mux}
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func copyTestBinary(t *testing.T, dest string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestSpkDevStartsProxyAndStopsOnContextCancel(t *testing.T) {
	workDir := t.TempDir()
	copyTestBinary(t, filepath.Join(workDir, "fakeapp"))
	appPort := freeLoopbackPort(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess, err := StartDev(ctx, DevOptions{
		WorkDir: workDir,
		Argv: []string{
			"/sandstorm-http-bridge", strconv.Itoa(appPort), "--",
			"/fakeapp", "-test.run=^TestSpkDevHelperProcess$",
		},
		Env: []string{
			"GO_WANT_SPK_DEV_HELPER=1",
			"SPK_DEV_APP_PORT=" + strconv.Itoa(appPort),
		},
		ProxyPort:   0,
		Identity:    "Dev Tester",
		Permissions: []string{"editor", "viewer"},
		Stdout:      io.Discard,
		Stderr:      io.Discard,
	})
	if err != nil {
		t.Fatalf("StartDev: %v", err)
	}
	if !strings.HasPrefix(sess.URL, "http://127.0.0.1:") {
		t.Fatalf("dev URL = %q, want loopback http URL", sess.URL)
	}

	client := &http.Client{
		Timeout:   500 * time.Millisecond,
		Transport: &http.Transport{Proxy: nil},
	}
	deadline := time.Now().Add(15 * time.Second)
	var got map[string]string
	var respHeader http.Header
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, sess.URL+"hello", nil)
		if err != nil {
			t.Fatal(err)
		}
		// These must be stripped/overridden by the dev proxy.
		req.Header.Set("X-Sandstorm-Username", "Mallory")
		req.Header.Set("X-Sandstorm-User-Id", "spoofed")
		req.Header.Set("X-Sandstorm-App-Custom", "kept")
		resp, err := client.Do(req)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				got = map[string]string{}
				decErr := json.NewDecoder(resp.Body).Decode(&got)
				_ = resp.Body.Close()
				if decErr != nil {
					t.Fatalf("decoding app response: %v", decErr)
				}
				respHeader = resp.Header.Clone()
				break
			}
			_ = resp.Body.Close()
		}
		if time.Now().After(deadline) {
			t.Fatalf("dev proxy never reached the fake app (last error: %v)", err)
		}
		time.Sleep(25 * time.Millisecond)
	}

	if got["username"] != "Dev Tester" {
		t.Errorf("X-Sandstorm-Username = %q, want Dev Tester (spoofed header must be dropped)", got["username"])
	}
	if got["permissions"] != "editor,viewer" {
		t.Errorf("X-Sandstorm-Permissions = %q, want editor,viewer", got["permissions"])
	}
	if len(got["userId"]) != 32 {
		t.Errorf("X-Sandstorm-User-Id = %q, want 32 hex characters", got["userId"])
	}
	if got["sessionType"] != "normal" {
		t.Errorf("X-Sandstorm-Session-Type = %q, want normal", got["sessionType"])
	}
	if got["basePath"] != strings.TrimSuffix(sess.URL, "/") {
		t.Errorf("X-Sandstorm-Base-Path = %q, want %q", got["basePath"], strings.TrimSuffix(sess.URL, "/"))
	}
	if got["appCustom"] != "kept" {
		t.Errorf("X-Sandstorm-App-Custom = %q, want kept (whitelisted header must pass)", got["appCustom"])
	}
	if got["url"] != "/hello" {
		t.Errorf("app request path = %q, want /hello", got["url"])
	}
	if respHeader.Get("X-Sandstorm-App-Reply") != "ok" {
		t.Errorf("response X-Sandstorm-App-Reply = %q, want ok", respHeader.Get("X-Sandstorm-App-Reply"))
	}
	if v := respHeader.Get("X-Sandstorm-Secret"); v != "" {
		t.Errorf("response X-Sandstorm-Secret = %q, want filtered by response whitelist", v)
	}

	cancel()
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Wait after context cancel: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("dev session did not stop after context cancel")
	}
	if conn, err := net.DialTimeout("tcp", sess.Addr, 500*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("dev proxy is still listening after context cancel")
	}
}

func TestResolveDevCommandRefusesPathsOutsideWorkDir(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	writeExec := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec(filepath.Join(workDir, "app"))
	writeExec(filepath.Join(outside, "outside"))
	if err := os.Symlink(filepath.Join(outside, "outside"), filepath.Join(workDir, "link")); err != nil {
		t.Fatal(err)
	}

	valid := []string{"/sandstorm-http-bridge", "8000", "--", "/app"}
	got, err := resolveDevCommand(workDir, valid)
	if err != nil {
		t.Fatalf("resolveDevCommand(valid): %v", err)
	}
	if got.appPort != 8000 || got.exe != filepath.Join(workDir, "app") {
		t.Errorf("resolved = %+v", got)
	}

	badCases := [][]string{
		{"/sandstorm-http-bridge", "8000", "--", "../../bin/sh"},
		{"/sandstorm-http-bridge", "8000", "--", "/link"},
		{"/sandstorm-http-bridge", "8000", "--", "/etc/passwd"},
		{"/sandstorm-http-bridge", "8000", "--", "/bin/sh"},
		{"/sandstorm-http-bridge", "notaport", "--", "/app"},
		{"/sandstorm-http-bridge", "8000"},
		{"/app"},
	}
	for _, argv := range badCases {
		if _, err := resolveDevCommand(workDir, argv); err == nil {
			t.Errorf("resolveDevCommand(%q) succeeded, want refusal", argv)
		}
	}
}
