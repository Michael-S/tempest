package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestSpkDevCLIHelperProcess is re-executed as the fake app binary by
// TestSpkDevCLIStartsManifestApp. It is a no-op in a normal test run.
func TestSpkDevCLIHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SPK_DEV_CLI_HELPER") != "1" {
		return
	}
	port := os.Getenv("SPK_DEV_APP_PORT")
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"username":    r.Header.Get("X-Sandstorm-Username"),
			"permissions": r.Header.Get("X-Sandstorm-Permissions"),
			"userId":      r.Header.Get("X-Sandstorm-User-Id"),
		})
	})
	if err := (&http.Server{Handler: h}).Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func TestSpkDevCLIStartsManifestApp(t *testing.T) {
	setupSpkTest(t)
	requirePackTools(t)

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	appPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	_, stderr, code := runCLI("init", "--port", strconv.Itoa(appPort), "--", "/hello")
	if code != 0 {
		t.Fatalf("spk init: code=%d stderr=%q", code, stderr)
	}
	pkgDef, err := os.ReadFile("sandstorm-pkgdef.capnp")
	if err != nil {
		t.Fatal(err)
	}
	src := string(pkgDef)
	envOld := `(key = "SANDSTORM", value = "1")`
	envNew := envOld + ",\n    (key = \"GO_WANT_SPK_DEV_CLI_HELPER\", value = \"1\"),\n" +
		"    (key = \"SPK_DEV_APP_PORT\", value = \"" + strconv.Itoa(appPort) + "\")"
	if strings.Count(src, envOld) != 1 {
		t.Fatalf("generated pkgdef has %d occurrences of the environment anchor", strings.Count(src, envOld))
	}
	src = strings.Replace(src, envOld, envNew, 1)
	argvOld := `"/hello"`
	argvNew := `"/hello", "-test.run=^TestSpkDevCLIHelperProcess$"`
	if strings.Count(src, argvOld) != 1 {
		t.Fatalf("generated pkgdef has %d occurrences of the command anchor", strings.Count(src, argvOld))
	}
	src = strings.Replace(src, argvOld, argvNew, 1)
	if err := os.WriteFile("sandstorm-pkgdef.capnp", []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	// The helper process is the test binary copied into the app directory.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mustGetwd(t), "hello"), bin, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stdout := &lockedBuffer{}
	stderrBuf := &lockedBuffer{}
	done := make(chan int, 1)
	go func() { done <- runContext(ctx, []string{"dev", "--port", "0"}, stdout, stderrBuf) }()
	finished := false
	t.Cleanup(func() {
		cancel()
		if !finished {
			<-done
		}
	})

	urlRe := regexp.MustCompile(`http://127\.0\.0\.1:\d+/`)
	var devURL string
	deadline := time.Now().Add(15 * time.Second)
	for {
		if m := urlRe.FindString(stdout.String()); m != "" {
			devURL = m
			break
		}
		select {
		case code := <-done:
			finished = true
			t.Fatalf("spk dev exited early with code %d; stdout=%q stderr=%q", code, stdout.String(), stderrBuf.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("spk dev printed no URL; stdout=%q stderr=%q", stdout.String(), stderrBuf.String())
		}
		time.Sleep(25 * time.Millisecond)
	}

	client := &http.Client{Timeout: 500 * time.Millisecond, Transport: &http.Transport{Proxy: nil}}
	var got map[string]string
	deadline = time.Now().Add(15 * time.Second)
	for {
		resp, err := client.Get(devURL)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				_ = json.NewDecoder(resp.Body).Decode(&got)
				_ = resp.Body.Close()
				break
			}
			_ = resp.Body.Close()
		}
		if time.Now().After(deadline) {
			t.Fatalf("dev proxy never served the app (last error: %v); stderr=%q", err, stderrBuf.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got["username"] != "Dev User" {
		t.Errorf("X-Sandstorm-Username = %q, want Dev User", got["username"])
	}
	if len(got["userId"]) != 32 {
		t.Errorf("X-Sandstorm-User-Id = %q, want 32 hex characters", got["userId"])
	}

	cancel()
	select {
	case code := <-done:
		finished = true
		if code != 0 {
			t.Fatalf("spk dev exit code after cancel = %d, want 0 (stderr=%q)", code, stderrBuf.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("spk dev did not exit after cancel")
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
