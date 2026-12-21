package e2e

// Package e2e runs the real Tempest server in-process and drives it through
// the same protocols a browser and a grain use: capnp-over-websocket for the
// shell API and plain HTTP for root and grain routes (M7-01a).
//
// The sandboxed app itself is an in-process test double (see app.go): a
// clean-checkout run is unprivileged and cannot start the real sandbox, and
// the C launcher's data paths are compile-time constants. Everything else in
// the journey is real: the installed .spk, the database, package and grain
// directories under a temporary root, session cookies, the HTTP router and the
// WebSession boundary.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	"capnproto.org/go/capnp/v3/rpc/transport"
	"github.com/gobwas/ws"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/capnplimit"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	servermain "zenhack.net/go/tempest/internal/server/main"
	"zenhack.net/go/tempest/internal/server/session"
)

// Options configures a Harness. The zero value uses a fresh t.TempDir() and
// the synthetic root domain "tempest.test".
type Options struct {
	// Dir is the localstatedir root. Empty means create one with t.TempDir().
	Dir string
	// RootDomain is the external base host (BASE_URL's host). Empty means
	// "tempest.test"; the harness's HTTP transport dials the httptest server
	// regardless of the host name, so no DNS is needed.
	RootDomain string
	// Log, when non-nil, receives the server's log output. nil discards it.
	Log io.Writer
	// RealSandbox runs the real sandboxed app instead of the in-process test
	// double (M7-01b). The C sandbox launcher resolves packages and grains
	// from its compile-time LOCALSTATEDIR, so this mode points the server's
	// app-data directories at the configured install paths (config.PackagesDir,
	// config.GrainsDir, ...) and leaves the real container factories in place.
	// The database and session key still live under Dir. The caller must have
	// checked the sandbox preconditions first (see RequireRealSandbox in
	// apps_test.go).
	RealSandbox bool
}

const defaultRootDomain = "tempest.test"

// TestMain enables the dev login for the package: the journey tests sign in
// through POST /login/dev, and DEV_LOGIN_ENABLED defaults to false.
func TestMain(m *testing.M) {
	os.Setenv("DEV_LOGIN_ENABLED", "true")
	os.Exit(m.Run())
}

// Harness is one isolated Tempest server: a temporary localstatedir, a
// SQLite database, a session key, an httptest server and the in-process app
// double. Every test creates its own, so tests are independent and safe to run
// in parallel.
type Harness struct {
	Server  *servermain.Server
	BaseURL *url.URL
	DB      database.DB
	Dir     string

	t          *testing.T
	rootDomain string
	addr       string
	httpServer *httptest.Server
	store      session.Store

	// Data directories (all under Dir), passed to the server as Config.Dirs.
	tempDir     string
	packagesDir string
	grainsDir   string
	backupsDir  string
	avatarsDir  string
	orgsDir     string
	indexDir    string

	mu              sync.Mutex
	primary         *http.Client
	accountByClient map[*http.Client]types.AccountID
	clients         []*http.Client
	shells          map[*http.Client]*shell
	shellList       []*shell
	pkgControllers  map[string]external.Package_Controller
	closed          bool

	// fakeContainers caches one in-process container per grain, like
	// ContainerSet does for real ones, so a new tab does not conjure a new
	// container; a killed container's Bootstrap becomes invalid and the
	// next request starts a fresh instance (M7-01b).
	fakeContainers map[types.GrainID]container.Container

	// nextInstancePID hands each in-process container instance a distinct
	// synthetic pid (M7-01b): the double has no OS process, so the pid is
	// just an identity handle for restart assertions.
	nextInstancePID atomic.Int64
}

// New starts a Harness and registers its teardown with t.Cleanup.
func New(t *testing.T, opts Options) *Harness {
	t.Helper()
	dir := opts.Dir
	if dir == "" {
		dir = t.TempDir()
	}
	root := opts.RootDomain
	if root == "" {
		root = defaultRootDomain
	}

	h := &Harness{
		Dir:             dir,
		t:               t,
		rootDomain:      root,
		accountByClient: make(map[*http.Client]types.AccountID),
		shells:          make(map[*http.Client]*shell),
		pkgControllers:  make(map[string]external.Package_Controller),
		fakeContainers:  make(map[types.GrainID]container.Container),
	}
	dirsToCreate := []string{filepath.Join(dir, "sandstorm")}
	if opts.RealSandbox {
		// The C launcher resolves packages and grains from its
		// compile-time LOCALSTATEDIR, so the real sandbox can only see
		// the configured install directories, not a temp tree.
		h.tempDir = config.TempDir
		h.packagesDir = config.PackagesDir
		h.grainsDir = config.GrainsDir
		h.backupsDir = config.BackupsDir
		h.avatarsDir = config.AvatarsDir
		h.orgsDir = config.OrgsDir
		h.indexDir = config.IndexDir
	} else {
		h.tempDir = filepath.Join(dir, "tmp", "tempest")
		h.packagesDir = filepath.Join(dir, "sandstorm", "apps")
		h.grainsDir = filepath.Join(dir, "sandstorm", "grains")
		h.backupsDir = filepath.Join(dir, "sandstorm", "backups")
		h.avatarsDir = filepath.Join(dir, "sandstorm", "avatars")
		h.orgsDir = filepath.Join(dir, "sandstorm", "orgs")
		h.indexDir = filepath.Join(dir, "sandstorm", "index")
		dirsToCreate = append(dirsToCreate,
			h.tempDir, h.packagesDir, h.grainsDir, h.backupsDir, h.avatarsDir,
			h.orgsDir, h.indexDir, filepath.Join(dir, "sandstorm"),
		)
	}
	for _, d := range dirsToCreate {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("creating %s: %v", d, err)
		}
	}

	// One session key per harness, written under the temp dir. Cookies are
	// sealed with it; the developer's compiled-in key is never read.
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatalf("generating session key: %v", err)
	}
	keyFile := make([]byte, 64)
	copy(keyFile[:32], key[:])
	copy(keyFile[32:], key[:])
	if err := os.WriteFile(filepath.Join(dir, "sandstorm", "session-key"), keyFile, 0o600); err != nil {
		t.Fatalf("writing session key: %v", err)
	}
	h.store = session.NewStore([][32]byte{key})

	dbPath := filepath.Join(dir, "sandstorm", "sandstorm.sqlite3")
	db, err := database.OpenPath(dbPath)
	if err != nil {
		t.Fatalf("opening database at %s: %v", dbPath, err)
	}
	h.DB = db

	cfg := servermain.Config{
		HTTP: servermain.HTTPConfig{
			RootDomain: root,
		},
		Dirs: servermain.Dirs{
			TempDir:          h.tempDir,
			PackagesDir:      h.packagesDir,
			GrainsDir:        h.grainsDir,
			BackupsDir:       h.backupsDir,
			AvatarsDir:       h.avatarsDir,
			OrgsDir:          h.orgsDir,
			IndexDir:         h.indexDir,
			DemoSandstormDir: filepath.Join(dir, "sandstorm"),
		},
	}
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	if opts.Log != nil {
		lg = slog.New(slog.NewTextHandler(opts.Log, nil))
	}
	h.Server = servermain.NewForTest(cfg, lg, db, h.store)

	if !opts.RealSandbox {
		// Inject the in-process app double as both container seams. The
		// container is cached per grain and registered with the server so
		// restart/trash/purge kill it like a real one; each fresh start
		// gets a synthetic pid (M7-01b), observable through /pid.
		startFake := func(grainID types.GrainID) (container.Container, error) {
			h.mu.Lock()
			if c, ok := h.fakeContainers[grainID]; ok && c.Bootstrap.IsValid() {
				h.mu.Unlock()
				return c, nil
			}
			pid := int(h.nextInstancePID.Add(1))
			view := grain.MainView_ServerToClient(&fakeAppMainView{
				h:           h,
				grainID:     grainID,
				instancePID: pid,
			})
			c := container.NewTestContainerWithPid(capnp.Client(view), pid)
			h.fakeContainers[grainID] = c
			h.mu.Unlock()
			return c, nil
		}
		h.Server.SetContainerFactories(
			func(_ context.Context, _ *slog.Logger, _ database.DB, grainID types.GrainID) (container.Container, error) {
				return startFake(grainID)
			},
			func(_ context.Context, _ *slog.Logger, _ database.DB, grainID types.GrainID, _ []string) (container.Container, error) {
				return startFake(grainID)
			},
		)
	}

	h.httpServer = httptest.NewServer(h.Server.Handler())
	h.addr = h.httpServer.Listener.Addr().String()
	h.BaseURL = &url.URL{Scheme: "http", Host: root}
	t.Cleanup(h.Close)
	return h
}

// Close shuts the harness down: websocket connections, stored capabilities,
// the HTTP listener and the server (which closes the database). Idempotent.
func (h *Harness) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	shells := append([]*shell(nil), h.shellList...)
	clients := append([]*http.Client(nil), h.clients...)
	ctrls := make([]external.Package_Controller, 0, len(h.pkgControllers))
	for _, c := range h.pkgControllers {
		ctrls = append(ctrls, c)
	}
	h.shells = nil
	h.shellList = nil
	h.clients = nil
	h.mu.Unlock()

	for _, s := range shells {
		s.Close()
	}
	for _, c := range ctrls {
		capnp.Client(c).Release()
	}
	for _, c := range clients {
		c.CloseIdleConnections()
	}
	if h.httpServer != nil {
		h.httpServer.Close()
	}
	if h.Server != nil {
		h.Server.Release()
	}
}

// newClient returns an HTTP client whose transport always dials the httptest
// listener, regardless of the request's URL host. That makes
// http://ui-<id>.tempest.test/... work with no DNS and no custom ports.
func (h *Harness) newClient() *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		h.t.Fatalf("creating cookie jar: %v", err)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", h.addr)
		},
	}
	c := &http.Client{Jar: jar, Transport: transport}
	h.mu.Lock()
	h.clients = append(h.clients, c)
	h.mu.Unlock()
	return c
}

func (h *Harness) rootURL(path string) string {
	return (&url.URL{Scheme: "http", Host: h.rootDomain, Path: path}).String()
}

func (h *Harness) grainURL(grainID types.GrainID, path string) string {
	host := "ui-" + string(grainID) + "." + h.rootDomain
	return (&url.URL{Scheme: "http", Host: host, Path: path}).String()
}

// AccountIDForName is the deterministic account id LoginDev seeds for a dev
// user. Tests use it to compute the expected identity header.
func AccountIDForName(name string) types.AccountID {
	return types.AccountID("id_" + name)
}

// LoginDev seeds a user-role account with a dev credential (first login only),
// then performs the real POST /login/dev HTTP flow and returns a cookie-jar
// client for that account. The first client created becomes the harness's
// primary owner for the methods that take no client.
func (h *Harness) LoginDev(name string) *http.Client {
	h.t.Helper()
	accountID := AccountIDForName(name)
	cred := types.Credential{Type: types.DevCredential, ScopedID: name}
	if err := h.seedDevAccount(accountID, cred, name); err != nil {
		h.t.Fatalf("seeding dev account %s: %v", name, err)
	}

	client := h.newClient()
	form := url.Values{"name": {name}}
	req, err := http.NewRequest(http.MethodPost, h.rootURL("/login/dev"),
		strings.NewReader(form.Encode()))
	require.NoError(h.t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	require.NoError(h.t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	require.Less(h.t, resp.StatusCode, 400, "dev login failed: %s", resp.Status)

	rootU, _ := url.Parse(h.rootURL("/"))
	require.NotEmpty(h.t, client.Jar.Cookies(rootU), "dev login set no session cookie")

	h.mu.Lock()
	h.accountByClient[client] = accountID
	if h.primary == nil {
		h.primary = client
	}
	h.mu.Unlock()
	return client
}

// seedDevAccount creates the account and credential if they do not exist yet.
// LoginDev seeds a user role because a fresh dev login through /login/dev
// would otherwise create a visitor, which cannot install or create grains.
func (h *Harness) seedDevAccount(
	accountID types.AccountID,
	cred types.Credential,
	name string,
) error {
	tx, err := h.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exists, err := tx.AccountExists(accountID)
	if err != nil {
		return err
	}
	if !exists {
		_, seg := capnp.NewSingleSegmentMessage(nil)
		profile, err := identity.NewRootProfile(seg)
		if err != nil {
			return err
		}
		dn, err := profile.NewDisplayName()
		if err != nil {
			return err
		}
		if err := dn.SetDefaultText(name); err != nil {
			return err
		}
		if err := profile.SetPreferredHandle(name); err != nil {
			return err
		}
		if err := tx.AddAccount(database.NewAccount{
			ID:      accountID,
			Role:    types.RoleUser,
			Profile: profile,
		}); err != nil {
			return err
		}
		if err := tx.AddCredential(database.NewCredential{
			AccountID:  accountID,
			Login:      true,
			Credential: cred,
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// primaryClient returns the first logged-in client, or fails the test.
func (h *Harness) primaryClient() *http.Client {
	h.mu.Lock()
	c := h.primary
	h.mu.Unlock()
	if c == nil {
		h.t.Fatalf("no primary login; call LoginDev first")
	}
	return c
}

// AccountID returns the account id a client logged in as.
func (h *Harness) AccountID(client *http.Client) types.AccountID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accountByClient[client]
}

// AnonymousClient returns a fresh client with no login. Dialling the shell
// mints a guest identity (M2-05) and stores its cookie in the client's jar,
// exactly as a private browser window does when it opens a share link.
func (h *Harness) AnonymousClient() *http.Client {
	h.t.Helper()
	client := h.newClient()
	h.shellFor(client)
	rootU, _ := url.Parse(h.rootURL("/"))
	require.NotEmpty(h.t, client.Jar.Cookies(rootU),
		"guest session cookie was not set on the websocket upgrade")
	return client
}

// Logout POSTs /logout and returns the response without following its
// redirect, so the caller can assert the status. The client's jar drops the
// session cookie; a fresh client with the old cookie is how a test proves
// the session itself was revoked rather than merely forgotten.
func (h *Harness) Logout(client *http.Client) *http.Response {
	h.t.Helper()
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	req, err := http.NewRequest(http.MethodPost, h.rootURL("/logout"), nil)
	require.NoError(h.t, err)
	resp, err := c.Do(req)
	require.NoError(h.t, err, "POST /logout")
	return resp
}

// shell is an open capnp-over-websocket connection to /_capnp-api.
type shell struct {
	conn *rpc.Conn
	api  external.ExternalApi
}

func (s *shell) Close() {
	if s == nil {
		return
	}
	if s.api.IsValid() {
		s.api.Release()
	}
	if s.conn != nil {
		s.conn.Close()
	}
}

// bufferedConn lets the websocket codec consume bytes gobwas/ws already read
// past the HTTP upgrade response.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// shellFor returns the cached websocket connection for client, dialling it if
// this is the first use. The websocket carries the client's session cookie;
// the handshake Host is the synthetic root domain (the dialer's NetDial
// ignores the host and connects to the httptest listener).
func (h *Harness) shellFor(client *http.Client) *shell {
	h.t.Helper()
	if client == nil {
		h.t.Fatalf("shellFor: nil client")
	}
	h.mu.Lock()
	if s := h.shells[client]; s != nil {
		h.mu.Unlock()
		return s
	}
	h.mu.Unlock()

	rootU, _ := url.Parse(h.rootURL("/"))
	cookies := client.Jar.Cookies(rootU)
	var header http.Header
	if len(cookies) > 0 {
		header = make(http.Header)
		var parts []string
		for _, c := range cookies {
			parts = append(parts, c.Name+"="+c.Value)
		}
		header.Set("Cookie", strings.Join(parts, "; "))
	}
	if header == nil {
		header = make(http.Header)
	}
	header.Set("Origin", "http://"+h.rootDomain)
	var setCookies []string
	dialer := ws.Dialer{
		Timeout:   30 * time.Second,
		Protocols: []string{"capnp-rpc"},
		Header:    ws.HandshakeHeaderHTTP(header),
		Host:      h.rootDomain,
		NetDial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", h.addr)
		},
		// A guest connection is minted on the upgrade request, so its
		// Set-Cookie arrives in the 101 response, not in a page load
		// (M2-05, M7-01b). Keep it in the client's jar so later requests
		// and grain opens authenticate as the same guest.
		OnHeader: func(key, value []byte) error {
			if strings.EqualFold(string(key), "Set-Cookie") {
				setCookies = append(setCookies, string(value))
			}
			return nil
		},
	}
	conn, br, _, err := dialer.Dial(context.Background(), "ws://"+h.rootDomain+"/_capnp-api")
	require.NoError(h.t, err, "dialling /_capnp-api")
	if len(setCookies) > 0 && client.Jar != nil {
		resp := &http.Response{Header: make(http.Header)}
		for _, v := range setCookies {
			resp.Header.Add("Set-Cookie", v)
		}
		client.Jar.SetCookies(rootU, resp.Cookies())
	}
	rwc := io.ReadWriteCloser(conn)
	if br != nil && br.Buffered() > 0 {
		rwc = &bufferedConn{Conn: conn, r: br}
	}
	codec := capnplimit.NewWebsocketCodec(rwc, false)
	rpcConn := rpc.NewConn(transport.New(codec), nil)
	api := external.ExternalApi(rpcConn.Bootstrap(context.Background()))
	s := &shell{conn: rpcConn, api: api}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		s.Close()
		h.t.Fatalf("shellFor: harness already closed")
	}
	h.shells[client] = s
	h.shellList = append(h.shellList, s)
	h.mu.Unlock()
	return s
}

// sessions returns the caller's visitor and user capabilities (one reference
// each; the caller releases them).
func (h *Harness) sessions(sh *shell) (external.VisitorSession, external.UserSession, error) {
	fut, rel := sh.api.GetSessions(context.Background(), nil)
	res, err := fut.Struct()
	if err != nil {
		rel()
		return external.VisitorSession{}, external.UserSession{}, err
	}
	visitor := res.Visitor().AddRef()
	user := res.User().AddRef()
	rel()
	return visitor, user, nil
}

// InstallSPK installs path through the shell's UserSession.installPackage
// ByteStream, as the shell does, and returns the package id. The resulting
// package controller capability is kept for CreateGrain.
func (h *Harness) InstallSPK(path string) string {
	h.t.Helper()
	f, err := os.Open(path)
	require.NoError(h.t, err)
	defer f.Close()

	sh := h.shellFor(h.primaryClient())
	visitor, user, err := h.sessions(sh)
	require.NoError(h.t, err)
	defer visitor.Release()
	defer user.Release()
	require.True(h.t, capnp.Client(user).IsValid(), "primary account must have a UserSession")

	fut, rel := user.InstallPackage(context.Background(),
		func(p external.UserSession_installPackage_Params) error {
			p.SetGlobal(false)
			return nil
		})
	defer rel()
	res, err := fut.Struct()
	require.NoError(h.t, err)
	stream := res.Stream()
	defer capnp.Client(stream).Release()

	// Write the package in bounded chunks rather than one 12 MiB call: the
	// websocket codec caps a message at 16 MiB (M6-06), and a single write
	// per 32 KiB made installing the test app needlessly slow.
	const chunkSize = 512 << 10
	buf := make([]byte, chunkSize)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			err := stream.Write(context.Background(),
				func(p utilcp.ByteStream_write_Params) error {
					return p.SetData(append([]byte(nil), buf[:n]...))
				})
			require.NoError(h.t, err, "writing package chunk")
		}
		if rerr == io.EOF {
			break
		}
		require.NoError(h.t, rerr, "reading package file")
	}
	dfut, drel := stream.Done(context.Background(), nil)
	_, err = dfut.Struct()
	drel()
	require.NoError(h.t, err, "finishing package upload")
	require.NoError(h.t, stream.WaitStreaming())

	gpfut, gprel := stream.GetPackage(context.Background(), nil)
	defer gprel()
	gpres, err := gpfut.Struct()
	require.NoError(h.t, err, "installing %s", path)
	id, err := gpres.Id()
	require.NoError(h.t, err)
	require.NotEmpty(h.t, id)

	pkg, err := gpres.Package()
	require.NoError(h.t, err)
	ctrl := pkg.Controller().AddRef()
	h.mu.Lock()
	if old, ok := h.pkgControllers[id]; ok {
		capnp.Client(old).Release()
	}
	h.pkgControllers[id] = ctrl
	h.mu.Unlock()
	return id
}

// CreateGrain creates a grain from an installed package via the shell API.
func (h *Harness) CreateGrain(pkgID, title string) types.GrainID {
	h.t.Helper()
	h.mu.Lock()
	ctrl, ok := h.pkgControllers[pkgID]
	h.mu.Unlock()
	require.True(h.t, ok, "package %q was not installed by this harness", pkgID)

	fut, rel := ctrl.Create(context.Background(),
		func(p external.Package_Controller_create_Params) error {
			if err := p.SetTitle(title); err != nil {
				return err
			}
			p.SetActionIndex(0)
			return nil
		})
	defer rel()
	res, err := fut.Struct()
	require.NoError(h.t, err)
	id, err := res.Id()
	require.NoError(h.t, err)
	require.NotEmpty(h.t, id)
	return types.GrainID(id)
}

// grainViewInfo is a plain-Go copy of the fields the harness needs from a
// UiView, plus a reference to its controller capability.
type grainViewInfo struct {
	Title        string
	SessionToken string
	Subdomain    string
	Controller   external.UiView_Controller
}

func (v *grainViewInfo) Release() {
	if v != nil && v.Controller.IsValid() {
		v.Controller.Release()
	}
}

// keyringCollector is a collection.Pusher that receives one keyring sync's
// UiViews and keeps their copied fields plus a reference to each controller.
type keyringCollector struct {
	mu    sync.Mutex
	views map[string]*grainViewInfo
}

func newKeyringCollector() *keyringCollector {
	return &keyringCollector{views: make(map[string]*grainViewInfo)}
}

func (c *keyringCollector) Upsert(_ context.Context, p collection.Pusher_upsert) error {
	kv := p.Args()
	keyPtr, err := kv.Key()
	if err != nil {
		return err
	}
	key := keyPtr.Text()
	viewPtr, err := kv.Value()
	if err != nil {
		return err
	}
	view := external.UiView{}.DecodeFromPtr(viewPtr)
	info := &grainViewInfo{}
	if info.Title, err = view.Title(); err != nil {
		return err
	}
	if info.SessionToken, err = view.SessionToken(); err != nil {
		return err
	}
	if info.Subdomain, err = view.Subdomain(); err != nil {
		return err
	}
	info.Controller = view.Controller().AddRef()
	c.mu.Lock()
	if old, ok := c.views[key]; ok {
		old.Release()
	}
	c.views[key] = info
	c.mu.Unlock()
	return nil
}

func (c *keyringCollector) take(grainID types.GrainID) *grainViewInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	view := c.views[string(grainID)]
	delete(c.views, string(grainID))
	return view
}

func (c *keyringCollector) releaseAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.views {
		v.Release()
		delete(c.views, k)
	}
}

func (c *keyringCollector) Remove(_ context.Context, p collection.Pusher_remove) error {
	ptr, err := p.Args().Key()
	if err != nil {
		return err
	}
	c.mu.Lock()
	if old, ok := c.views[ptr.Text()]; ok {
		old.Release()
		delete(c.views, ptr.Text())
	}
	c.mu.Unlock()
	return nil
}

func (c *keyringCollector) Clear(context.Context, collection.Pusher_clear) error {
	c.mu.Lock()
	for k, v := range c.views {
		v.Release()
		delete(c.views, k)
	}
	c.mu.Unlock()
	return nil
}

func (c *keyringCollector) Ready(context.Context, collection.Pusher_ready) error { return nil }

// viewForGrain looks a grain's root UiView up in the caller's keyring (or its
// trash, when trashed is true) through the real collection sync the shell
// uses. The returned view has a reference to its controller; call Release.
func (h *Harness) viewForGrain(client *http.Client, grainID types.GrainID, trashed bool) (*grainViewInfo, error) {
	sh := h.shellFor(client)
	visitor, user, err := h.sessions(sh)
	if err != nil {
		return nil, err
	}
	defer visitor.Release()
	defer user.Release()

	var views external.UiView_Keyring
	if trashed {
		fut, rel := visitor.TrashedViews(context.Background(), nil)
		res, err := fut.Struct()
		if err != nil {
			rel()
			return nil, err
		}
		views = res.Views().AddRef()
		rel()
	} else {
		fut, rel := visitor.Views(context.Background(), nil)
		res, err := fut.Struct()
		if err != nil {
			rel()
			return nil, err
		}
		views = res.Views().AddRef()
		rel()
	}
	defer views.Release()

	collector := newKeyringCollector()
	defer collector.releaseAll()
	sfut, srel := views.Sync(context.Background(),
		func(p collection.Puller_sync_Params) error {
			return p.SetInto(collection.Pusher_ServerToClient(collector))
		})
	if _, err := sfut.Struct(); err != nil {
		srel()
		return nil, err
	}
	srel()
	view := collector.take(grainID)
	if view == nil {
		return nil, fmt.Errorf("grain %s not in keyring", grainID)
	}
	return view, nil
}

// OpenGrain performs the browser's grain-open flow for the caller: resolve the
// grain's UiView, exchange its sessionToken at /_sandstorm-init on the
// ui-<id>.<root> host (which sets the grain cookie), follow the redirect to
// "/" and return the app's response. The client keeps the grain cookie, so
// later requests on that host are authorised.
func (h *Harness) OpenGrain(client *http.Client, id types.GrainID) *http.Response {
	h.t.Helper()
	view, err := h.viewForGrain(client, id, false)
	require.NoError(h.t, err, "grain %s not in keyring", id)
	defer view.Release()

	host := "ui-" + view.Subdomain + "." + h.rootDomain
	u := &url.URL{Scheme: "http", Host: host, Path: "/_sandstorm-init"}
	q := u.Query()
	q.Set("sandstorm-sid", view.SessionToken)
	q.Set("path", "/")
	u.RawQuery = q.Encode()

	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	require.NoError(h.t, err)
	resp, err := client.Do(req)
	require.NoError(h.t, err, "opening grain %s", id)
	return resp
}

// GrainRequest sends an HTTP request to the grain's ui-<id>.<root> host. The
// client must already have opened the grain once (OpenGrain), so the cookie
// jar carries its grain session.
func (h *Harness) GrainRequest(
	client *http.Client,
	id types.GrainID,
	method, path string,
	body io.Reader,
) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(method, h.grainURL(id, path), body)
	require.NoError(h.t, err)
	resp, err := client.Do(req)
	require.NoError(h.t, err, "%s grain %s%s", method, id, path)
	return resp
}

// MakeSharingToken minted by the owner through UiView.Controller.makeSharingToken.
func (h *Harness) MakeSharingToken(
	client *http.Client,
	grainID types.GrainID,
	perms []bool,
	note string,
) string {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, false)
	require.NoError(h.t, err)
	defer view.Release()

	fut, rel := view.Controller.MakeSharingToken(context.Background(),
		func(p external.UiView_Controller_makeSharingToken_Params) error {
			bits, err := p.NewPermissions(int32(len(perms)))
			if err != nil {
				return err
			}
			for i, v := range perms {
				bits.Set(i, v)
			}
			if err := p.SetNote(note); err != nil {
				return err
			}
			p.SetExpiresInSeconds(0)
			return nil
		})
	defer rel()
	res, err := fut.Struct()
	require.NoError(h.t, err)
	token, err := res.Token()
	require.NoError(h.t, err)
	require.NotEmpty(h.t, token)
	return token
}

// sharingTokenID returns the hash id of an outstanding link as
// listSharingTokens reports it: the owner-visible handle for revoke.
func (h *Harness) sharingTokenID(client *http.Client, grainID types.GrainID, note string) []byte {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, false)
	require.NoError(h.t, err)
	defer view.Release()

	fut, rel := view.Controller.ListSharingTokens(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(h.t, err)
	tokens, err := res.Tokens()
	require.NoError(h.t, err)
	for i := 0; i < tokens.Len(); i++ {
		tok := tokens.At(i)
		n, err := tok.Note()
		require.NoError(h.t, err)
		if n == note {
			id, err := tok.Id()
			require.NoError(h.t, err)
			return append([]byte(nil), id...)
		}
	}
	h.t.Fatalf("no sharing token with note %q", note)
	return nil
}

// RevokeSharingToken revokes the owner's link identified by note.
func (h *Harness) RevokeSharingToken(client *http.Client, grainID types.GrainID, note string) {
	h.t.Helper()
	id := h.sharingTokenID(client, grainID, note)
	view, err := h.viewForGrain(client, grainID, false)
	require.NoError(h.t, err)
	defer view.Release()
	fut, rel := view.Controller.RevokeSharingToken(context.Background(),
		func(p external.UiView_Controller_revokeSharingToken_Params) error {
			return p.SetId(id)
		})
	defer rel()
	_, err = fut.Struct()
	require.NoError(h.t, err)
}

// RedeemLink drives ExternalApi.restore with a sharing token string, exactly
// as the shell's #/shared/<token> route does. A nil error means the grant was
// attached to the caller's keyring.
func (h *Harness) RedeemLink(client *http.Client, token string) error {
	sh := h.shellFor(client)
	fut, rel := sh.api.Restore(context.Background(),
		func(p external.ExternalApi_restore_Params) error {
			return p.SetSturdyRef([]byte(token))
		})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	// The shell consumes the returned Getter; release it here.
	capnp.Client(res.Cap()).Release()
	return nil
}

// RenameGrain renames the grain through its UiView.Controller.
func (h *Harness) RenameGrain(client *http.Client, grainID types.GrainID, title string) {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, false)
	require.NoError(h.t, err)
	defer view.Release()
	fut, rel := view.Controller.Rename(context.Background(),
		func(p external.UiView_Controller_rename_Params) error {
			return p.SetTitle(title)
		})
	defer rel()
	_, err = fut.Struct()
	require.NoError(h.t, err)
}

// TrashGrain moves the grain to the trash.
func (h *Harness) TrashGrain(client *http.Client, grainID types.GrainID) {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, false)
	require.NoError(h.t, err)
	defer view.Release()
	fut, rel := view.Controller.Trash(context.Background(), nil)
	defer rel()
	_, err = fut.Struct()
	require.NoError(h.t, err)
}

// RestoreGrain restores the grain from the trash.
func (h *Harness) RestoreGrain(client *http.Client, grainID types.GrainID) {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, true)
	require.NoError(h.t, err)
	defer view.Release()
	fut, rel := view.Controller.Restore(context.Background(), nil)
	defer rel()
	_, err = fut.Struct()
	require.NoError(h.t, err)
}

// RestartGrain asks the server to restart the grain's app
// (UiView.Controller.restart): the container is stopped and cached sessions
// are dropped; the next request starts a fresh container.
func (h *Harness) RestartGrain(client *http.Client, grainID types.GrainID) {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, false)
	require.NoError(h.t, err)
	defer view.Release()
	fut, rel := view.Controller.Restart(context.Background(), nil)
	defer rel()
	_, err = fut.Struct()
	require.NoError(h.t, err)
}

// UpdateApp updates the grain to the newest installed version of its app
// (UiView.Controller.updateApp) and returns the reported ok/message.
func (h *Harness) UpdateApp(client *http.Client, grainID types.GrainID) (bool, string) {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, false)
	require.NoError(h.t, err)
	defer view.Release()
	fut, rel := view.Controller.UpdateApp(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(h.t, err)
	msg, err := res.Message_()
	require.NoError(h.t, err)
	return res.Ok(), msg
}

// UninstallPackage uninstalls packageID through UserSession.uninstallPackage
// and returns the server's ok/reason result.
func (h *Harness) UninstallPackage(client *http.Client, packageID string) (bool, string) {
	h.t.Helper()
	sh := h.shellFor(client)
	visitor, user, err := h.sessions(sh)
	require.NoError(h.t, err)
	defer visitor.Release()
	defer user.Release()
	require.True(h.t, capnp.Client(user).IsValid(),
		"uninstallPackage needs a user-role account")

	fut, rel := user.UninstallPackage(context.Background(),
		func(p external.UserSession_uninstallPackage_Params) error {
			return p.SetId(packageID)
		})
	defer rel()
	res, err := fut.Struct()
	require.NoError(h.t, err)
	reason, err := res.Reason()
	require.NoError(h.t, err)
	return res.Ok(), reason
}

// DeleteGrainPermanently deletes the grain and its data.
func (h *Harness) DeleteGrainPermanently(client *http.Client, grainID types.GrainID) {
	h.t.Helper()
	view, err := h.viewForGrain(client, grainID, true)
	require.NoError(h.t, err)
	defer view.Release()
	fut, rel := view.Controller.DeletePermanently(context.Background(), nil)
	defer rel()
	_, err = fut.Struct()
	require.NoError(h.t, err)
}

// TokenID returns the sha256 hash id of a token string, matching what
// listSharingTokens reports.
func TokenID(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// IdentityHeaderForAccount returns the X-Sandstorm-User-Id the real bridge
// computes for accountID: hex of the first 16 bytes of sha256(accountID).
func IdentityHeaderForAccount(accountID types.AccountID) string {
	sum := sha256.Sum256([]byte(accountID))
	return hex.EncodeToString(sum[:16])
}
