package spk

// Local development runner behind `spk dev` (M17-23).
//
// Sandstorm's own `spk dev` mounts the package through FUSE and connects to a
// running Sandstorm server, which is not available outside a sandbox. Tempest's
// dev mode instead runs the manifest's app command directly in the package
// source directory and serves a loopback-only HTTP proxy that reproduces the
// identity/context headers sandstorm-http-bridge adds. It needs no root and no
// sandbox; it does not emulate the rest of the Sandstorm API (Powerbox,
// SandstormApi, sessions, cookies, or the sandbox filesystem layout).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	pkgcapnp "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/pkg/exp/websession"
)

// DevOptions configures a local dev session.
type DevOptions struct {
	// WorkDir is the app manifest working directory. The command executable
	// must resolve inside it, and it is the process working directory.
	WorkDir string

	// Argv is the manifest command (action or continueCommand), in the form
	// stored in the package definition, including the sandstorm-http-bridge
	// wrapper. Its bridge port is the app's listening port.
	Argv []string

	// Env is the manifest command's complete environment (KEY=VALUE).
	Env []string

	// ProxyPort is the loopback port for the dev proxy. Zero picks an
	// ephemeral port; the actual URL is available on DevSession.URL.
	ProxyPort int

	// Identity is the mock display name injected into the X-Sandstorm-*
	// headers. Empty defaults to "Dev User".
	Identity string

	// Permissions are the permission names granted to the mock user, joined
	// with commas in X-Sandstorm-Permissions. The dev user owns the grain, so
	// callers normally pass every manifest permission name.
	Permissions []string

	// Stdout and Stderr receive the app process's output. Empty defaults to
	// os.Stdout and os.Stderr.
	Stdout io.Writer
	Stderr io.Writer
}

// DevSession is a running `spk dev` app process and its loopback proxy.
type DevSession struct {
	// URL is the proxy base URL, e.g. http://127.0.0.1:43210/.
	URL string
	// Addr is the proxy listener address (127.0.0.1:port).
	Addr string

	ctx      context.Context
	cmd      *exec.Cmd
	srv      *http.Server
	listener net.Listener

	waitDone chan struct{}
	waitErr  error

	serveDone chan struct{}
	serveErr  error

	stopOnce sync.Once
	stopErr  error
}

type devCommand struct {
	exe     string
	args    []string
	appPort int
}

// DecodeManifestCommand extracts the argv and environment from a manifest
// command. The environment is the complete environment of the app process.
func DecodeManifestCommand(cmd pkgcapnp.Manifest_Command) (argv, env []string, err error) {
	argvList, err := cmd.Argv()
	if err != nil {
		return nil, nil, err
	}
	for i := 0; i < argvList.Len(); i++ {
		arg, err := argvList.At(i)
		if err != nil {
			return nil, nil, err
		}
		argv = append(argv, arg)
	}
	envList, err := cmd.Environ()
	if err != nil {
		return nil, nil, err
	}
	for i := 0; i < envList.Len(); i++ {
		kv := envList.At(i)
		k, err := kv.Key()
		if err != nil {
			return nil, nil, err
		}
		v, err := kv.Value()
		if err != nil {
			return nil, nil, err
		}
		env = append(env, k.Text()+"="+v.Text())
	}
	return argv, env, nil
}

// StartDev resolves the manifest command, starts the app process and serves
// its loopback dev proxy. Cancel ctx or call Stop to shut it down.
func StartDev(ctx context.Context, opts DevOptions) (*DevSession, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.WorkDir == "" {
		return nil, errors.New("spk dev: app working directory is empty")
	}
	workDir, err := filepath.Abs(opts.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("spk dev: resolving app directory: %w", err)
	}
	if real, err := filepath.EvalSymlinks(workDir); err == nil {
		workDir = real
	}
	if info, err := os.Stat(workDir); err != nil {
		return nil, fmt.Errorf("spk dev: app directory %s: %w", workDir, err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("spk dev: app directory %s is not a directory", workDir)
	}
	if opts.ProxyPort < 0 || opts.ProxyPort > 65535 {
		return nil, fmt.Errorf("spk dev: invalid port %d", opts.ProxyPort)
	}
	resolved, err := resolveDevCommand(workDir, opts.Argv)
	if err != nil {
		return nil, err
	}
	identity := opts.Identity
	if identity == "" {
		identity = "Dev User"
	}
	if err := validateHeaderValue("identity", identity); err != nil {
		return nil, err
	}
	for _, perm := range opts.Permissions {
		if err := validateHeaderValue("permission name", perm); err != nil {
			return nil, err
		}
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.ProxyPort)))
	if err != nil {
		return nil, fmt.Errorf("spk dev: listening on 127.0.0.1:%d: %w", opts.ProxyPort, err)
	}
	addr := listener.Addr().String()
	publicURL := "http://" + addr + "/"
	basePath := "http://" + addr

	target, err := url.Parse("http://127.0.0.1:" + strconv.Itoa(resolved.appPort))
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	handler := newDevProxyHandler(target, basePath, identity, opts.Permissions)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	d := &DevSession{
		URL:       publicURL,
		Addr:      addr,
		ctx:       ctx,
		srv:       srv,
		listener:  listener,
		serveDone: make(chan struct{}),
	}
	go func() {
		err := srv.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		d.serveErr = err
		close(d.serveDone)
	}()

	cmd := exec.Command(resolved.exe, resolved.args...)
	cmd.Dir = workDir
	cmd.Env = append([]string{}, opts.Env...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = srv.Close()
		<-d.serveDone
		return nil, fmt.Errorf("spk dev: starting %s: %w", resolved.exe, err)
	}
	d.cmd = cmd
	d.waitDone = make(chan struct{})
	go func() {
		d.waitErr = cmd.Wait()
		close(d.waitDone)
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = d.Stop()
		case <-d.waitDone:
		}
	}()
	return d, nil
}

// Wait blocks until the context is cancelled or the app exits. A context
// cancellation is a clean shutdown and returns nil.
func (d *DevSession) Wait() error {
	select {
	case <-d.ctx.Done():
		return d.Stop()
	case <-d.waitDone:
		if err := d.Stop(); err != nil {
			return err
		}
		if d.ctx.Err() != nil {
			return nil
		}
		if d.waitErr != nil {
			return fmt.Errorf("app exited: %w", d.waitErr)
		}
		return nil
	}
}

// Stop terminates the app process and shuts down the proxy. It is safe to call
// more than once.
func (d *DevSession) Stop() error {
	d.stopOnce.Do(func() {
		if d.cmd != nil && d.cmd.Process != nil {
			pid := d.cmd.Process.Pid
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-d.waitDone:
			case <-time.After(5 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				<-d.waitDone
			}
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := d.srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.stopErr = err
		}
		<-d.serveDone
		if err := d.serveErr; err != nil {
			d.stopErr = err
		}
	})
	return d.stopErr
}

func validateHeaderValue(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("spk dev: %s must not contain a newline", name)
	}
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("spk dev: %s must not contain NUL", name)
	}
	return nil
}

// resolveDevCommand unwraps the manifest's sandstorm-http-bridge command and
// resolves the app executable strictly inside workDir. Sandstorm-absolute paths
// such as "/hello" map to the package root (<workDir>/hello), as they do in the
// packed app; paths that escape workDir, including through symlinks, are
// refused.
func resolveDevCommand(workDir string, argv []string) (devCommand, error) {
	if len(argv) == 0 {
		return devCommand{}, errors.New("spk dev: manifest command has no argv")
	}
	if filepath.Base(argv[0]) != "sandstorm-http-bridge" {
		return devCommand{}, fmt.Errorf(
			"spk dev: manifest command %q does not use sandstorm-http-bridge; "+
				"spk dev requires an app command wrapped in the HTTP bridge", argv[0])
	}
	if len(argv) < 2 {
		return devCommand{}, errors.New("spk dev: sandstorm-http-bridge command is missing the app port")
	}
	port, err := strconv.Atoi(argv[1])
	if err != nil || port < 1 || port > 65535 {
		return devCommand{}, fmt.Errorf("spk dev: invalid app port %q in manifest command", argv[1])
	}
	appArgv := argv[2:]
	if len(appArgv) > 0 && appArgv[0] == "--" {
		appArgv = appArgv[1:]
	}
	if len(appArgv) == 0 {
		return devCommand{}, errors.New("spk dev: sandstorm-http-bridge command has no app command")
	}

	exeArg := appArgv[0]
	if exeArg == "" || strings.ContainsRune(exeArg, 0) {
		return devCommand{}, errors.New("spk dev: manifest command has an invalid executable path")
	}
	var candidate string
	if strings.HasPrefix(exeArg, "/") {
		candidate = filepath.Join(workDir, filepath.FromSlash(strings.TrimLeft(exeArg, "/")))
	} else {
		candidate = filepath.Join(workDir, filepath.FromSlash(exeArg))
	}
	candidate = filepath.Clean(candidate)
	if !pathWithin(workDir, candidate) {
		return devCommand{}, fmt.Errorf("spk dev: refusing path outside the app directory: %s", exeArg)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return devCommand{}, fmt.Errorf("spk dev: app command %q: %w", exeArg, err)
	}
	if !pathWithin(workDir, resolved) {
		return devCommand{}, fmt.Errorf("spk dev: refusing path outside the app directory: %s", exeArg)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return devCommand{}, fmt.Errorf("spk dev: app command %q: %w", exeArg, err)
	}
	if !info.Mode().IsRegular() {
		return devCommand{}, fmt.Errorf("spk dev: app command %q is not a regular file", exeArg)
	}
	if info.Mode()&0o111 == 0 {
		return devCommand{}, fmt.Errorf("spk dev: app command %q is not executable", exeArg)
	}
	return devCommand{
		exe:     resolved,
		args:    append([]string{}, appArgv[1:]...),
		appPort: port,
	}, nil
}

func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func newDevProxyHandler(target *url.URL, basePath, identity string, permissions []string) http.Handler {
	userID := mockIdentityID(identity)
	handle := mockHandle(identity)
	permHeader := strings.Join(permissions, ",")
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			// Drop any client-supplied X-Sandstorm-* header that the bridge
			// protocol does not forward (app-prefixed headers and other
			// whitelisted context headers survive), so callers cannot spoof
			// identity headers in dev mode.
			for name := range pr.Out.Header {
				if isSandstormHeader(name) && !websession.ContextHeaderFilter.Allows(http.CanonicalHeaderKey(name)) {
					pr.Out.Header.Del(name)
				}
			}
			h := pr.Out.Header
			h.Set("X-Sandstorm-User-Id", userID)
			h.Set("X-Sandstorm-Username", identity)
			h.Set("X-Sandstorm-Preferred-Handle", handle)
			h.Set("X-Sandstorm-Permissions", permHeader)
			h.Set("X-Sandstorm-Session-Type", "normal")
			h.Set("X-Sandstorm-Session-Id", "spk-dev-session")
			h.Set("X-Sandstorm-Tab-Id", "spk-dev-tab")
			h.Set("X-Sandstorm-Base-Path", basePath)
			if host, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
				h.Set("X-Real-IP", host)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			for name := range resp.Header {
				if isSandstormHeader(name) && !websession.ResponseHeaderFilter.Allows(http.CanonicalHeaderKey(name)) {
					resp.Header.Del(name)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "spk dev: app is not accepting requests: "+err.Error(), http.StatusBadGateway)
		},
	}
	return rp
}

func isSandstormHeader(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), "x-sandstorm-")
}

func mockIdentityID(identity string) string {
	sum := sha256.Sum256([]byte("tempest-spk-dev\x00" + identity))
	return hex.EncodeToString(sum[:16])
}

func mockHandle(identity string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(identity) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case !lastDash:
			b.WriteByte('-')
			lastDash = true
		}
	}
	h := strings.Trim(b.String(), "-")
	if h == "" {
		return "dev"
	}
	return h
}
