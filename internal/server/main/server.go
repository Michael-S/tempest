package servermain

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/pogs"
	"capnproto.org/go/capnp/v3/rpc"
	"capnproto.org/go/capnp/v3/rpc/transport"
	"github.com/gobwas/ws"
	"github.com/gorilla/mux"
	"log/slog"
	apisession "zenhack.net/go/tempest/capnp/api-session"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/capnp/identity"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/capnplimit"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/diskquota"
	"zenhack.net/go/tempest/internal/server/embed"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/mail"
	"zenhack.net/go/tempest/internal/server/market"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/tempest/internal/server/tokenutil"
	"zenhack.net/go/util/orerr"
	"zenhack.net/go/util/sync/mutex"
	"zenhack.net/go/util/thunk"
)

type webSessionParams struct {
	BasePath            string
	UserAgent           string
	AcceptableLanguages []string
}

// ErrGrainTrashed is returned when a request names a grain that is in the
// trash. It maps to 410 Gone, which is distinct from 403: the caller may
// still have permission, but the resource is intentionally unavailable until
// the owner restores it.
var ErrGrainTrashed = errors.New("grain is in the trash")

func (p *webSessionParams) FromRequest(cfg HTTPConfig, req *http.Request) {
	scheme, host := cfg.externalRequest(req)
	p.BasePath = scheme + "://" + host
	p.UserAgent = req.Header.Get("User-Agent")
	p.AcceptableLanguages = strings.Split(
		req.Header.Get("Accept-Language"),
		",",
	)
}

func (p *webSessionParams) Insert(into websession.Params) error {
	return pogs.Insert(websession.Params_TypeID, capnp.Struct(into), p)
}

// settingsSource is the layered source the server reads settings from. It is
// settings.Source plus the display helpers the admin settings page needs
// (M3-07c): secrets must be redacted on read, and the page shows which layer
// supplied the effective value. Environ implements only Source and is not used
// here.
type settingsSource interface {
	settings.Source
	DisplayString(name string) string
	Origin(name string) string
}

// A server encapsulates the state of a running server.
type server struct {
	cfg          Config
	log          *slog.Logger
	db           database.DB
	sessionStore session.Store

	// dirs holds per-server data-directory overrides (M7-01a). Empty fields
	// fall back to the package-level variables through the helpers in dirs.go.
	dirs Dirs

	// settings is the layered env > database > schema-default source.
	// Startup-only settings go through Config; handlers that need a value
	// per request (live-editable settings, the admin page) read it here.
	settings settingsSource
	state    mutex.Mutex[serverState]

	// installURLHTTP is the server's cached SSRF-policy transport for
	// install-by-URL (M13-07, M14-04). The policy reads the live setting on
	// every check, so the transport itself is built only once.
	installURLHTTPOnce sync.Once
	installURLHTTP     *http.Transport

	// transferHTTP is the server's cached SSRF-policy transport for outgoing
	// transfer fetches (M17-08), same pattern as installURLHTTP.
	transferHTTPOnce sync.Once
	transferHTTP     *http.Transport

	// sessionValidator caches "this session is live" answers so that static
	// assets and the shell's polling do not query the sessions table on every
	// request. Its database fallback is lookupSession (sessions.go).
	sessionValidator *session.Validator

	// anonLimiter bounds how often one remote IP can mint a guest identity
	// (M2-05). It is in-memory and resets on restart, by design.
	anonLimiter *rateLimiter

	// smtpLimiter bounds POST /admin/smtp-test to one message per admin per
	// minute (M3-07c), keyed by account id. Like anonLimiter it is in-memory:
	// the limit protects the mail relay from a stuck form, not a privilege
	// boundary, so losing it on restart is fine.
	smtpLimiter *rateLimiter

	// loginEmailAddressLimiter and loginEmailSourceLimiter bound login-token
	// email delivery (M13-04): five requests per target address per 15 minutes
	// and ten per session per hour. In-memory like the other mail limiters.
	loginEmailAddressLimiter *rateLimiter
	loginEmailSourceLimiter  *rateLimiter

	// ldapSourceLimiter and ldapAccountLimiter bound LDAP form login attempts
	// (M17-02): 20/minute per source IP and 10/minute per submitted name.
	ldapSourceLimiter  *rateLimiter
	ldapAccountLimiter *rateLimiter

	// publicSiteLimiter and publicIPLimiter bound the web-publishing host
	// (M6-02 R8): 1000 requests/minute per public id and 100/minute per
	// client IP. In-memory for the same reason as the limiters above.
	publicSiteLimiter *rateLimiter
	publicIPLimiter   *rateLimiter

	// apiTokenLimiter bounds requests per API token (M6-03b R7: 600/minute),
	// apiTokenTouchLimiter gates the last-used update (R8: at most once a
	// minute) and apiTokenUseMu/apiTokenUses count requests per token for the
	// 1-in-100 audit sample (R6). In-memory like the limiters above.
	apiTokenLimiter      *rateLimiter
	apiTokenTouchLimiter *rateLimiter
	apiTokenUseMu        sync.Mutex
	apiTokenUses         map[string]uint64

	// M17-24: admin system-log download. logTokens holds the in-memory
	// single-use download tokens, logMintLimiter bounds minting per admin,
	// logDownloadSlots caps concurrent streams, and logSource reads the
	// bounded system log (journald preferred, stdout ring fallback).
	logTokens        *systemLogTokenRegistry
	logMintLimiter   *rateLimiter
	logDownloadSlots chan struct{}
	logSource        systemLogSource

	// smtpSend is the seam for the SMTP test and for app-sent email (M4-07).
	// nil means use the real SMTPConfig.SendMail; tests inject a fake so they
	// do not need a relay.
	smtpSend func(SMTPConfig, []string, []byte) error

	// emailMinuteLimiter and emailHourlyLimiter bound how much mail one grain
	// may send (M4-07 R4), keyed by grain id. In-memory like the limiters
	// above: the limits are a spam speed bump, not accounting.
	emailMinuteLimiter *rateLimiter
	emailHourlyLimiter *rateLimiter

	// authRegistry holds the login providers whose routes are installed
	// (M3-04). It is normally populated once at startup; empty means only
	// the dev and email login paths exist.
	authRegistry *auth.Registry

	// purgeCancel stops the trash-purge goroutine (purge.go). purgeDone is
	// closed when the goroutine has exited, so Release can wait for a purge
	// that is in flight before closing the database.
	purgeCancel context.CancelFunc
	purgeDone   chan struct{}

	// watchMu guards the lazy creation of watches, the registry behind
	// getSharedPermissions().subscribe (permwatch.go). It is created on first
	// use so a server built in a unit test does not need to know about it.
	watchMu sync.Mutex
	watches *permWatchRegistry

	// capMu guards the lazy creation of revocableCaps, the registry of
	// capabilities handed to apps so grant/session/view/grain mutations can
	// revoke them on an already-open connection (M17-16, capregistry.go).
	capMu         sync.Mutex
	revocableCaps *capRegistry

	// platformSaved holds the live capabilities saved through
	// SandstormApi.save for platform-owned objects (M17-19): a claimed
	// powerbox ApiSession is not an app object, so restore resolves it here
	// instead of asking the app's MainView. Keyed by the nonce in
	// system.PlatformObjectId; platformSavedMu guards the map.
	platformSavedMu sync.Mutex
	platformSaved   map[string]platformSavedCap

	// powerbox holds outstanding powerbox offer and request tokens
	// (M4-04a). It is always non-nil for a server built by newServer; the
	// sweep goroutine releases expired capabilities once a minute.
	powerbox *powerboxRegistries

	// scheduleCancel stops the scheduled-job loop (M4-05); scheduleDone is
	// closed when it exits, so Release can wait before closing the
	// database. scheduleInterval and jobStagger are fields so tests can run
	// one tick and skip the inter-job delay.
	scheduleCancel   context.CancelFunc
	scheduleDone     chan struct{}
	scheduleInterval time.Duration
	jobStagger       time.Duration

	// stayAwakes holds the in-memory stayAwake notifications (M4-05); the
	// keepalive counts live in the ContainerSet, which the registry writes
	// through. M4-06b persists a row per notification so the shell can list
	// and dismiss them.
	stayAwakes *stayAwakeRegistry

	// notifier batches mention emails (M4-06b). notifyCancel stops its loop
	// and notifyDone is closed when it exits, so Release can wait before
	// closing the database.
	notifier     *notifier
	notifyCancel context.CancelFunc
	notifyDone   chan struct{}

	// market fetches, verifies and caches the signed app index (M6-01a).
	// marketCancel stops the 6-hour refresh loop and marketDone is closed
	// when it exits, so Release can wait before closing the database.
	market       *market.Service
	marketCancel context.CancelFunc
	marketDone   chan struct{}

	// ipNet, ipDialer, ipLimits and ipConns back the IP network capability
	// (M4-09b, ipnetwork.go). ipNet is M4-09a's policy built over the live
	// settings source, so ALLOW_PRIVATE_NETWORK takes effect without a
	// restart; ipDialer is the policy-checked dialer; ipLimits holds R4's
	// per-grain counters; and ipConns tracks open connections so shutdown can
	// write the audit rows for connections that never closed.
	ipNet    networkPolicy
	ipDialer ipDialer
	ipLimits *ipLimits
	ipConns  *ipConnSet

	// udpDialer, udpLimits, udpSockets and udpIdleTimeout back UDP support in
	// the IP network capability (M17-20, ipnetwork_udp.go). udpDialer opens a
	// policy-checked relay socket; udpLimits holds R2's per-grain/session
	// counters; udpSockets tracks open relay sockets so shutdown can finish
	// them; udpIdleTimeout overrides the idle timeout (tests only).
	udpDialer      udpDialer
	udpLimits      *udpLimits
	udpSockets     *udpSocketSet
	udpIdleTimeout time.Duration

	// Demo mode (M5-07). demoMu guards demoRunning and demoKeepAdmins;
	// demoCancel stops the reset loop and demoDone is closed when it exits.
	demoMu         sync.Mutex
	demoRunning    bool
	demoKeepAdmins map[types.AccountID]struct{}
	demoCancel     context.CancelFunc
	demoDone       chan struct{}

	// Disk quota measurement (M6-05b). diskQuotaCancel stops the size-check
	// loop and diskQuotaDone is closed when it exits, so Release can wait
	// before closing the database. diskQuotaInterval is the tick period
	// (diskquota.CheckInterval in production).
	diskQuotaCancel   context.CancelFunc
	diskQuotaDone     chan struct{}
	diskQuotaInterval time.Duration

	// Grain resource sampling (M9-03). resources holds the bounded in-memory
	// usage histories every running grain is sampled into; grainResourcesCancel
	// stops the sampling loop and grainResourcesDone is closed when it exits,
	// so Release can wait for it. grainResourcesInterval is the tick period
	// (grainResourceSampleInterval in production; tests shorten it).
	resources              *resourceSampler
	grainResourcesCancel   context.CancelFunc
	grainResourcesDone     chan struct{}
	grainResourcesInterval time.Duration

	// Grain standby (M17-10). standby tracks idle time, in-flight requests
	// and sleeping grains in memory; standbyCancel stops the sweep loop and
	// standbyDone is closed when it exits, so Release can wait for it before
	// releasing containers. keepalive is the same registry the ContainerSet
	// uses, kept here so the sweep can read stayAwake leases without taking
	// the state lock.
	standby         *standbyState
	standbyCancel   context.CancelFunc
	standbyDone     chan struct{}
	standbyInterval time.Duration
	keepalive       *keepaliveRegistry

	// interfaceMetrics holds the M9-06 per-interface request/byte counters.
	// It is a value field with lazy map initialization so a minimal server
	// value in a unit test is safe.
	interfaceMetrics interfaceMetrics

	// restoreSlots bounds concurrent POST /grain/restore uploads globally and
	// per account (M13-08, M14-05, bodytimeout.go). A refused Acquire means
	// the request is answered 429 without reading the body. The zero value is
	// usable, so no constructor wiring is needed.
	restoreSlots restoreSlots

	// eventStreamsClosed is closed when the HTTP server begins shutting down,
	// so long-lived shell streams (GET /shell/api/events) return instead of
	// holding http.Server.Shutdown open until its grace period expires.
	// eventsCloseOnce makes closing idempotent across listeners.
	eventStreamsClosed chan struct{}
	eventsCloseOnce    sync.Once

	// Inbound SMTP listener (M17-05). inboundSMTP is nil when disabled;
	// stopInboundSMTP is called by Release before the database closes.
	inboundSMTPMu   sync.Mutex
	inboundSMTP     *mail.InboundServer
	inboundSMTPAddr string
	inboundSMTPTLS  bool

	// Cached HackEmailSession capabilities, one per grain, reused across
	// deliveries and released when the container stops (M17-05 R8).
	hackMailMu       sync.Mutex
	hackMailSessions map[types.GrainID]*hackMailSession

	// Incoming grain transfers (M17-08). transferCtx is cancelled by Release
	// so running workers stop before the database closes; transferWG lets
	// Release wait for them. transferMu guards transferCancels, the per-run
	// cancel funcs the cancel route calls.
	transferCtx     context.Context
	transferStop    context.CancelFunc
	transferMu      sync.Mutex
	transferCancels map[string]context.CancelFunc
	transferWG      sync.WaitGroup
}

// Server state that requires synchronization when accessed by multiple goroutines;
// this is factored out so we can put a lock around it.
type serverState struct {
	grainSessions map[grainSessionKey]grainSession
	containers    ContainerSet

	// Seams for tests: nil means "use the real sandbox". Production never
	// sets these; a test injects a fake container to avoid needing root.
	//
	// newContainer returns the container for an existing grain (the Continue
	// grain path), and startContainer starts a newly-created grain with the
	// given agent arguments (the init grain path).
	newContainer   containerFactory
	startContainer containerStarter
}

// containerFactory obtains the running container for an existing grain.
type containerFactory func(
	ctx context.Context,
	lg *slog.Logger,
	db database.DB,
	grainID types.GrainID,
) (container.Container, error)

// containerStarter starts a container for a grain that does not have one yet,
// passing args to the grain agent.
type containerStarter func(
	ctx context.Context,
	lg *slog.Logger,
	db database.DB,
	grainID types.GrainID,
	args []string,
) (container.Container, error)

func newServer(cfg Config, lg *slog.Logger, db database.DB, sessionStore session.Store) *server {
	keepalive := newKeepaliveRegistry()
	stayAwakes := newStayAwakeRegistry(lg, keepalive, db)
	standby := newStandbyState()
	settingsLayer := settings.NewLayered(db)
	s := &server{
		cfg:          cfg,
		log:          lg,
		db:           db,
		sessionStore: sessionStore,
		dirs:         cfg.Dirs,
		settings:     settingsLayer,
		authRegistry: auth.NewRegistry(),
		state: mutex.New[serverState](serverState{
			containers: ContainerSet{
				containersByGrainID: make(map[types.GrainID]container.Container),
				rings:               make(map[types.GrainID]*logging.Ring),
				views:               make(map[types.GrainID]*grainMainView),
				sessions:            sessionStore,
				keepalive:           keepalive,
				stayAwakes:          stayAwakes,
				settings:            settingsLayer,
				standby:             standby,
			},
			grainSessions: make(map[grainSessionKey]grainSession),
		}),
		purgeDone:              make(chan struct{}),
		powerbox:               newPowerboxRegistries(),
		revocableCaps:          newCapRegistry(),
		scheduleDone:           make(chan struct{}),
		scheduleInterval:       scheduleTick,
		jobStagger:             jobStaggerDefault,
		stayAwakes:             stayAwakes,
		demoDone:               make(chan struct{}),
		demoKeepAdmins:         make(map[types.AccountID]struct{}),
		diskQuotaDone:          make(chan struct{}),
		diskQuotaInterval:      diskquota.CheckInterval,
		resources:              newResourceSampler(),
		grainResourcesDone:     make(chan struct{}),
		grainResourcesInterval: grainResourceSampleInterval,
		eventStreamsClosed:     make(chan struct{}),
		standby:                standby,
		standbyDone:            make(chan struct{}),
		standbyInterval:        grainStandbySweepInterval,
		keepalive:              keepalive,
	}
	// M9-03: capture each grain's final cgroup usage just before the exit
	// path removes its cgroup directory, so a stopped container keeps its
	// last sample in the history the admin view reads.
	s.state.With(func(st *serverState) {
		st.containers.onCgroupExit = s.resources.recordFinal
		st.containers.server = s
	})
	// Take an initial sample synchronously so the admin overview never starts
	// with an empty history for a grain that was already running (R2/Design).
	s.sampleResourcesOnce()
	ctx, cancel := context.WithCancel(context.Background())
	s.purgeCancel = cancel
	// The notifier shares the purge loop's context: both are background
	// readers that must stop before the database closes.
	s.notifyCancel = cancel
	// M4-09b: the IP network capability dials through M4-09a's policy. The
	// policy reads the settings source on every check, so an admin flipping
	// ALLOW_PRIVATE_NETWORK applies to the next connection.
	s.ipNet = newNetworkPolicy(s.settings)
	s.ipDialer = newPolicyDialer(s.ipNet)
	s.ipLimits = newIPLimits()
	s.ipConns = newIPConnSet()
	s.udpDialer = newPolicyUDPDialer(s.ipNet)
	s.udpLimits = newUDPLimits()
	s.udpSockets = newUDPSocketSet()
	s.sessionValidator = session.NewValidator(sessionValidationTTL, s.lookupSession)
	s.anonLimiter = newRateLimiter(anonymousAccountLimit, anonymousAccountWindow)
	s.smtpLimiter = newRateLimiter(adminSMTPTestLimit, adminSMTPTestWindow)
	s.loginEmailAddressLimiter = newRateLimiter(loginEmailAddressLimit, loginEmailAddressWindow)
	s.loginEmailSourceLimiter = newRateLimiter(loginEmailSourceLimit, loginEmailSourceWindow)
	s.ldapSourceLimiter = newRateLimiter(ldapSourceLimit, ldapSourceWindow)
	s.ldapAccountLimiter = newRateLimiter(ldapAccountLimit, ldapAccountWindow)
	s.emailMinuteLimiter = newRateLimiter(emailPerMinuteLimit, emailMinuteWindow)
	s.emailHourlyLimiter = newRateLimiter(emailPerHourLimit, emailHourWindow)
	s.publicSiteLimiter = newRateLimiter(publicSitePerMinuteLimit, publicSiteRateWindow)
	s.publicIPLimiter = newRateLimiter(publicIPPerMinuteLimit, publicSiteRateWindow)
	// M17-24: system-log download tokens, mint rate limit, concurrency cap and
	// log source (journald with the stdout-ring fallback).
	s.logTokens = newSystemLogTokenRegistry()
	s.logMintLimiter = newRateLimiter(systemLogMintLimit, systemLogMintWindow)
	s.logDownloadSlots = make(chan struct{}, maxConcurrentSystemLogDownloads)
	s.logSource = &systemLogReader{
		journal:  runJournalTempestLog,
		fallback: ringLogSource{ring: cfg.SystemLogRing},
	}
	s.apiTokenLimiter = newRateLimiter(apiTokenPerMinuteLimit, apiTokenRateWindow)
	s.apiTokenTouchLimiter = newRateLimiter(1, apiTokenLastUsedInterval)
	s.apiTokenUses = make(map[string]uint64)
	// M4-06b: the email notifier reads SMTP from the live settings source, so
	// it takes s.settings rather than the startup Config.
	s.notifier = newNotifier(lg, db, s.settings, func() string {
		return s.cfg.HTTP.BaseURL()
	})
	s.notifyDone = make(chan struct{})
	go func() {
		defer close(s.notifyDone)
		s.notifier.run(ctx)
	}()
	// Ongoing notifications do not survive a restart (R6): the app
	// capabilities they refer to died with the previous process, so every
	// row is stale and the app re-registers by calling stayAwake again.
	if tx, err := db.BeginWrite(); err != nil {
		lg.Error("clearing stale ongoing notifications: beginning transaction", "error", err)
	} else {
		if err := tx.DeleteAllOngoingNotifications(); err != nil {
			lg.Error("clearing stale ongoing notifications", "error", err)
		}
		if err := tx.Commit(); err != nil {
			lg.Error("clearing stale ongoing notifications: commit", "error", err)
		}
	}
	go s.purgeLoop(ctx)
	go s.powerbox.sweepLoop(ctx)
	scheduleCtx, scheduleCancel := context.WithCancel(context.Background())
	s.scheduleCancel = scheduleCancel
	go s.scheduleLoop(scheduleCtx)
	// M6-01a: the app index refreshes every 6 hours. The loop starts at the
	// first tick; a first request or a manual refresh fills the cache sooner.
	s.market = market.New(s.settings, s.indexDir(), nil)
	marketCtx, marketCancel := context.WithCancel(context.Background())
	s.marketCancel = marketCancel
	s.marketDone = make(chan struct{})
	go s.marketLoop(marketCtx)
	// M6-05b: the disk-quota size check runs every 5 minutes. The grains
	// root is captured here so a test that redirects the package variable
	// cannot race the loop.
	diskCtx, diskCancel := context.WithCancel(context.Background())
	s.diskQuotaCancel = diskCancel
	go s.diskQuotaLoop(diskCtx, s.grainsDir())
	// M9-03: sample every running grain's cgroup on the resource-history
	// interval. newServer already took the initial sample; tests call
	// sampleResourcesOnce directly.
	resCtx, resCancel := context.WithCancel(context.Background())
	s.grainResourcesCancel = resCancel
	go s.grainResourceLoop(resCtx)
	// M17-10: suspend idle grains and release their containers. The loop
	// starts at the first tick; tests call sweepStandbyOnce directly.
	standbyCtx, standbyCancel := context.WithCancel(context.Background())
	s.standbyCancel = standbyCancel
	go s.standbyLoop(standbyCtx)
	// M17-08: incoming transfer workers derive from transferCtx; Release
	// cancels it and waits for transferWG before closing the database.
	s.transferCtx, s.transferStop = context.WithCancel(context.Background())
	s.transferCancels = make(map[string]context.CancelFunc)
	return s
}

type grainSessionKey struct {
	userSessionID string
	grainID       types.GrainID

	// viewID identifies the saved keyring view a session was opened from
	// (M17-18). Empty for the grain's root view. A root session and a saved
	// view session for the same grain and tab must not share one WebSession.
	viewID string

	// The browser tab the session belongs to. UiSessions are per-tab, so
	// two tabs viewing the same grain must not share one WebSession.
	tabID string

	// A digest of the account's permissions as stored in the database, so
	// that a cached session is not reused after a grant changes.
	permissions string

	// powerboxKey identifies a powerbox provider session purpose so it never
	// collides with the ordinary session for the same grain and tab (M17-12).
	// Empty for ordinary sessions.
	powerboxKey string

	// Things that go in WebSession.Params.
	basePath            string
	userAgent           string
	acceptableLanguages string

	// apiSession and remoteAddress identify an API token session (M17-19) so
	// it never shares a cached WebSession with a cookie session, and an
	// address-passthrough session never shares one with another client's.
	apiSession    bool
	remoteAddress string
}

type grainSession struct {
	webSession *thunk.Thunk[orerr.OrErr[websession.WebSession]]
}

func (s grainSession) Release() {
	sess, err := s.webSession.Force().Get()
	if err == nil {
		sess.Release()
	}
}

func (s *server) Handler() http.Handler {
	r := mux.NewRouter()

	if s.cfg.HTTP.DefaultTLS {
		// Not r.Schemes("http"): that matcher consults req.URL.Scheme /
		// req.TLS and cannot see a proxy's X-Forwarded-Proto.
		r.MatcherFunc(func(req *http.Request, _ *mux.RouteMatch) bool {
			scheme, _ := s.cfg.HTTP.externalRequest(req)
			// /health is the one path a monitor may probe over plain http
			// (M5-05a); redirecting it would make the check depend on a TLS
			// handshake. The query string is preserved by RequestURI.
			return scheme == "http" && req.URL.Path != "/health"
		}).HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			_, host := s.cfg.HTTP.externalRequest(req)
			http.Redirect(w, req,
				"https://"+host+req.URL.RequestURI(),
				http.StatusMovedPermanently)
		})
	}

	r.Host("ui-{subdomain:" + uiSubdomainLabelPattern + "}." + s.cfg.HTTP.RootDomain).
		HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// The generic Host check accepts any single label so that
			// M0-09 can widen the router without touching it; grain views
			// are the only thing served from a subdomain, and their label
			// has a fixed shape.
			if !uiSubdomainLabelRE.MatchString("ui-" + mux.Vars(req)["subdomain"]) {
				http.Error(w, "unexpected grain host", http.StatusForbidden)
				return
			}

			var sess session.GrainSession

			query := req.URL.Query()
			querySid := query.Has("sandstorm-sid")
			readCookieErr := session.ReadCookie(s.sessionStore, req, &sess)

			switch {
			case querySid && req.URL.Path == "/_sandstorm-init":
				// The shell tells us where to send the browser after
				// the cookie is set. Only a local path is acceptable;
				// anything else turns this into an open redirect.
				if !isLocalRedirectPath(query.Get("path")) {
					http.Error(w, "invalid redirect path", http.StatusBadRequest)
					return
				}
				// Transfer the token from query params to cookie:
				err := sess.Unseal(s.sessionStore, session.Payload{
					CookieName: sess.CookieName(),
					Data:       query.Get("sandstorm-sid"),
				})
				if err != nil {
					http.Error(w, "invalid session token", http.StatusUnauthorized)
					s.log.Debug("Access to grain UI denied.",
						"error", err,
						"reason", "unsealing sandstorm-sid failed",
					)
					return
				}
				// The shell puts the browser tab's id in the query. A
				// missing or malformed value gets a fresh id rather than
				// a rejection, so old bookmarks and share links work.
				sess.TabID = tabIDFromQuery(query.Get("sandstorm-tab"))
				if err := session.WriteCookie(s.sessionStore, w, sess, s.cfg.HTTP.isHTTPS(req)); err != nil {
					s.log.Error("failed to write grain session cookie",
						"error", err,
						"grainID", sess.GrainID,
					)
				}
				http.Redirect(w, req, query.Get("path"), http.StatusSeeOther)
				// TODO(perf): when doing the redirect,
				// Use http/2 push to avoid a round trip.
			case querySid:
				w.WriteHeader(http.StatusUnauthorized)
				s.log.Debug("Access to grain UI denied",
					"url path", req.URL.Path,
					"reason", []string{
						"sandstorm-sid query parameter is present",
						"path is not /_sandstorm-init",
					},
				)
			case readCookieErr != nil:
				w.WriteHeader(http.StatusUnauthorized)
				s.log.Debug("Access to grain UI denied",
					"error", readCookieErr,
					"url", req.URL,
					"reason", []string{
						"no grain session cookie",
						"no sandstorm-sid query parameter",
					},
				)
			default:
				if sess.TabID == "" {
					// A cookie minted before per-tab ids existed: assign
					// one and persist it, so reloads keep this tab's
					// session instead of minting a new one per request.
					sess.TabID = tokenutil.Gen128Base64()
					if err := session.WriteCookie(s.sessionStore, w, sess, s.cfg.HTTP.isHTTPS(req)); err != nil {
						s.log.Error("failed to rewrite grain session cookie",
							"error", err)
					}
				}
				// This request is in flight for the grain until it finishes:
				// the standby sweep must not suspend the container under it
				// (M17-10 R2). An idle open tab holds no request and does
				// not defer standby.
				endStandby := s.beginGrainActivity(sess.GrainID)
				defer endStandby()
				var wsp webSessionParams
				wsp.FromRequest(s.cfg.HTTP, req)
				// A grain over its disk quota refuses writes through the
				// app (any non-read method) while its reads stay available,
				// and getWebSession below refuses to open a new session
				// (M6-05b R2/R5).
				overQuota, qerr := s.grainOverQuota(sess.GrainID)
				if qerr != nil && !errors.Is(qerr, ErrNoAccess) {
					w.WriteHeader(http.StatusInternalServerError)
					s.log.Error("checking grain disk quota", "error", qerr,
						"grainID", sess.GrainID)
					return
				}
				if overQuota && !isReadOnlyMethod(req.Method) {
					http.Error(w, overQuotaMessage, http.StatusInsufficientStorage)
					s.log.Debug("Access to over-quota grain UI denied",
						"grainID", sess.GrainID, "accountID", sess.AccountID,
						"method", req.Method)
					return
				}
				session, err := s.getWebSession(req.Context(), wsp, sess)
				if errors.Is(err, ErrGrainTrashed) {
					w.WriteHeader(http.StatusGone)
					s.log.Debug(
						"Access to trashed grain UI denied",
						"error", err,
						"grainID", sess.GrainID,
						"accountID", sess.AccountID,
					)
					return
				}
				if errors.Is(err, ErrGrainOverQuota) {
					http.Error(w, overQuotaMessage, http.StatusInsufficientStorage)
					s.log.Debug(
						"Access to over-quota grain UI denied",
						"error", err,
						"grainID", sess.GrainID,
						"accountID", sess.AccountID,
					)
					return
				}
				if errors.Is(err, ErrNoAccess) {
					w.WriteHeader(http.StatusForbidden)
					s.log.Debug(
						"Access to grain UI denied",
						"error", err,
						"grainID", sess.GrainID,
						"accountID", sess.AccountID,
					)
					return
				}
				if err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					s.log.Error(
						"Could not get web session reference",
						"error", err,
						"grainID", sess.GrainID,
						"params", wsp,
					)
					return
				}
				defer session.Release()
				ServeApp(session, w, req, s.cfg.HTTP.RootDomain)
			}
		})

	// Public sites (M6-02) are served from <publicId>.<root>, a single label
	// with no ui- prefix. Registered after the ui- route so ui- hosts win if
	// a 22-character label ever starts with "ui-"; EnsurePublicID never
	// allocates such an id, so the two namespaces cannot collide.
	r.Host("{publicId:" + publicIDPattern + "}." + s.cfg.HTTP.RootDomain).
		HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			s.servePublic(w, req, mux.Vars(req)["publicId"])
		})

	// API token hosts (M6-03b): <token>.<root>, where the label is the
	// base64url token itself. Registered after the ui- and public-site
	// routes so those host namespaces win if a label could match more than
	// one; a generated token is 43 characters while a public id is 22.
	r.Host("{token:" + apiTokenLabelPattern + "}." + s.cfg.HTTP.RootDomain).
		HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			s.serveAPITokenHost(w, req, mux.Vars(req)["token"])
		})

	// Liveness check (M5-05a R4). Registered before the other routes so the
	// plain-HTTP redirect's /health carve-out above leads here.
	r.Host(s.cfg.HTTP.RootDomain).Path("/health").Methods("GET").
		HandlerFunc(s.handleHealth)

	// The dev login page is plain HTML so it works without the shell bundle.
	// An `org` hint (id or domain) shows that organization's branding, which
	// is how an org member is expected to arrive at the login page. Both
	// routes are unavailable unless DEV_LOGIN_ENABLED is set (default false).
	r.Host(s.cfg.HTTP.RootDomain).Path("/login/dev").Methods("GET").
		HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if !s.devLoginEnabled() {
				http.Error(w, "dev login is disabled", http.StatusNotFound)
				return
			}
			var branding *orgBranding
			if org, ok := s.resolveOrgHint(req.URL.Query().Get("org")); ok {
				branding = s.brandingForOrg(org)
			}
			banner, notice := s.demoPageBanner()
			s.renderHTML(req, w, http.StatusOK, loginDevTmpl, loginDevData{
				Branding:   branding,
				DemoBanner: banner,
				DemoNotice: notice,
			})
		})

	r.Host(s.cfg.HTTP.RootDomain).Path("/login/dev").Methods("POST").
		HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if !s.devLoginEnabled() {
				http.Error(w, "dev login is disabled", http.StatusNotFound)
				return
			}
			cred := types.Credential{
				Type:     "dev",
				ScopedID: req.FormValue("name"),
			}
			accountID, created, ok := s.loginWithCredential(w, req, cred)
			if !ok {
				return
			}
			s.finishLoginRedirect(w, req, accountID, created, s.guestConversionIntent(req))
			// loginWithCredential -> startSession -> CredentialAccount already
			// links an existing account or creates a fresh visitor account
			// for a credential it has not seen (M0-05/M3-01).
		})

	r.Host(s.cfg.HTTP.RootDomain).Path("/login/email/{token}").Methods(http.MethodGet).
		HandlerFunc(s.handleEmailLoginGet)
	r.Host(s.cfg.HTTP.RootDomain).Path("/login/email/{token}").Methods(http.MethodPost).
		HandlerFunc(s.handleEmailLoginPost)

	installAuthRoutes(r, s.cfg.HTTP.RootDomain, s.authRegistry, s)

	r.Host(s.cfg.HTTP.RootDomain).Path("/_capnp-api").
		HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// The capnp API is a hijacked WebSocket (gobwas/ws); HTTP/3 has
			// no hijacking, so reject the upgrade cleanly before the Origin
			// check or shellSessionForRequest can write a cookie or mint a
			// guest session (M15-02 R2). Browsers open WebSocket connections
			// over TCP (HTTP/1.1 or HTTP/2) automatically, so the shell keeps
			// working when HTTP/3 is enabled.
			if req.ProtoMajor >= 3 {
				http.Error(w, "the capnp API websocket requires HTTP/1.1 or HTTP/2 over TCP; do not use HTTP/3 for /_capnp-api", http.StatusBadRequest)
				return
			}
			// A browser page from any other origin must not be able to
			// open this websocket and speak the ExternalApi with the
			// user's cookies attached. SameSite is a browser-side
			// mitigation; this is the server-side check.
			if !s.cfg.HTTP.allowedCapnpOrigin(req) {
				s.log.Debug("Rejecting capnp api connection with unexpected Origin",
					"origin", req.Header.Get("Origin"),
					"host", req.Host,
				)
				http.Error(w, "unexpected Origin", http.StatusForbidden)
				return
			}
			sess, sessionErr := s.shellSessionForRequest(w, req, true)
			if errors.Is(sessionErr, errAnonymousRateLimited) {
				http.Error(w, sessionErr.Error(), http.StatusTooManyRequests)
				return
			}
			if sessionErr != nil {
				s.log.Error("failed to create guest session", "error", sessionErr)
				http.Error(w, "could not start a guest session",
					http.StatusInternalServerError)
				return
			}
			// M6-06 R2: capnp-rpc messages from the browser are capped at
			// 16 MiB and read with a 64 MiB traversal limit. The codec
			// checks the websocket frame length before allocating it.
			//
			// The upgrade hijacks the connection and writes its own 101
			// response, so Set-Cookie headers written to w above (the
			// guest cookie minted for an anonymous caller, or the expired
			// cookie for a rejected session) would otherwise be dropped.
			// Hand them to the upgrader so they ride on the handshake.
			upgrader := ws.HTTPUpgrader{
				Protocol: func(s string) bool {
					return s == "capnp-rpc"
				},
				Header: make(http.Header),
			}
			for _, cookie := range w.Header().Values("Set-Cookie") {
				upgrader.Header.Add("Set-Cookie", cookie)
			}
			codec, err := capnplimit.UpgradeWebsocketHTTP(upgrader, req, w)
			if err != nil {
				s.log.Error("Failed to upgrade http connection",
					"error", err)
				return
			}
			// M9-06 R2: count the open connection while it lives and add its
			// codec counters to the global totals when it ends. The codec's
			// per-connection counters stay bounded; only the delta at close is
			// recorded, so live frame bytes appear here on disconnect.
			s.interfaceMetrics.capnpConnectionOpened()
			defer func() {
				var stats capnplimit.CodecStats
				if sc, ok := codec.(interface{ Stats() capnplimit.CodecStats }); ok {
					stats = sc.Stats()
				}
				s.interfaceMetrics.capnpConnectionClosed(stats)
			}()
			transport := transport.New(codec)
			defer func() { _ = transport.Close() }()
			// Event subscriptions live as long as the connection: the
			// registry holds a reference to the shell's sink, and a push
			// to a connection that is gone would hang on a dead client.
			subs := newConnSubs(s, sess)
			defer subs.close()
			bootstrap := externalApiImpl{
				server:       s,
				userSession:  sess,
				sessionStore: s.sessionStore,
				subs:         subs,
				locale:       requestLocale(req),
			}
			rpcConn := rpc.NewConn(transport, &rpc.Options{
				BootstrapClient: capnp.Client(external.ExternalApi_ServerToClient(bootstrap)),
				Logger:          s.log.With("capnp-client-addr", req.RemoteAddr),
			})
			<-rpcConn.Done()
		})

	// Session management. /logout is a POST: SameSite=Strict keeps the
	// cookie off cross-site form posts, so a GET logout would be a CSRF
	// gift. The /account/sessions routes back the shell's "Active sessions"
	// page and are JSON; see sessions.go.
	r.Host(s.cfg.HTTP.RootDomain).Path("/logout").Methods("POST").
		HandlerFunc(s.handleLogout)

	r.Host(s.cfg.HTTP.RootDomain).Path("/account/sessions").Methods("GET").
		HandlerFunc(s.handleListSessions)

	r.Host(s.cfg.HTTP.RootDomain).Path("/account/sessions/revoke-all").Methods("POST").
		HandlerFunc(s.handleRevokeAllSessions)

	r.Host(s.cfg.HTTP.RootDomain).Path("/account/sessions/{id}/revoke").Methods("POST").
		HandlerFunc(s.handleRevokeSession)

	// Guest conversion and merge (M17-21). The intent POST records a live
	// guest's request; the conversion routes are bound to the target session's
	// pending cookie and the POSTs also require the shell CSRF header.
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/convert-intent").Methods("POST").
		HandlerFunc(s.handleConvertIntent)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/conversion").Methods("GET").
		HandlerFunc(s.handleConversionGet)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/conversion/confirm").Methods("POST").
		HandlerFunc(s.handleConversionConfirm)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/conversion/cancel").Methods("POST").
		HandlerFunc(s.handleConversionCancel)

	// Profile editing (M3-03). The profile routes are JSON for the shell;
	// the avatar route is public because apps embed the URL in <img>.
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/profile").Methods("GET").
		HandlerFunc(s.handleGetProfile)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/profile").Methods("POST").
		HandlerFunc(s.handleUpdateProfile)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/avatar").Methods("POST").
		HandlerFunc(s.handleAvatarUpload)
	r.Host(s.cfg.HTTP.RootDomain).Path("/avatar/{accountId}/{size}").Methods("GET").
		HandlerFunc(s.handleAvatarGet)

	// Web publishing (M6-02): the shell's Published sites page lists the
	// caller's owned grains and sites, publishes one (allocating its public
	// id if the app has not asked for one yet), and unpublishes by public id.
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/published-sites").Methods("GET").
		HandlerFunc(s.handlePublishedSitesList)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/published-sites/publish").Methods("POST").
		HandlerFunc(s.handlePublishSite)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/published-sites/{publicId}/unpublish").Methods("POST").
		HandlerFunc(s.handleUnpublishSite)

	// Inbound mail (M17-04): the grain owner's address state and mutations.
	// The shell controls are completed in M17-06; the JSON routes are here
	// with owner checks and the shell CSRF header.
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mailbox").Methods("GET").
		HandlerFunc(s.handleGrainMailboxGet)
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mailbox/rotate").Methods("POST").
		HandlerFunc(s.handleGrainMailboxRotate)
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mailbox/enable").Methods("POST").
		HandlerFunc(s.handleGrainMailboxEnable)
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mailbox/disable").Methods("POST").
		HandlerFunc(s.handleGrainMailboxDisable)

	// Grain standby overrides (M17-11): owner or admin view and update the
	// per-grain timeout/disabled override; reading never wakes a grain.
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/standby").Methods("GET").
		HandlerFunc(s.handleGrainStandbyGet)
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/standby").Methods("POST").
		HandlerFunc(s.handleGrainStandbyUpdate)

	// Inbound mail (M17-05): the grain-scoped listing and raw fetch plus the
	// session+CSRF read/delete operations. The fetch route never changes
	// read state; it always answers as a raw attachment.
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mail").Methods("GET").
		HandlerFunc(s.handleGrainMailList)
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mail/{messageId}").Methods("GET").
		HandlerFunc(s.handleGrainMailFetch)
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mail/{messageId}/read").Methods("POST").
		HandlerFunc(s.handleGrainMailRead)
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/mail/{messageId}").Methods("DELETE").
		HandlerFunc(s.handleGrainMailDelete)

	// Server-to-server grain transfers (M17-08). The /transfers/list and
	// /transfers/backup/{grainId} routes authenticate with an outgoing
	// transfer's Bearer token (dispatchBearerToken lets /transfers/ through
	// instead of treating it as an API token); the rest are session + CSRF
	// JSON routes for their owner.
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/outgoing").Methods("POST").
		HandlerFunc(s.handleTransferOutgoingCreate)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/outgoing/grains").Methods("GET").
		HandlerFunc(s.handleTransferOutgoingGrains)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/list").Methods("GET").
		HandlerFunc(s.handleTransferList)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/backup/{grainId}").Methods("GET").
		HandlerFunc(s.handleTransferBackup)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/incoming").Methods("POST").
		HandlerFunc(s.handleTransferIncoming)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers").Methods("GET").
		HandlerFunc(s.handleTransfersList)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/{id}").Methods("GET").
		HandlerFunc(s.handleTransferGet)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/incoming/{id}/cancel").Methods("POST").
		HandlerFunc(s.handleTransferCancel(database.TransferDirectionIncoming))
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/incoming/{id}/retry").Methods("POST").
		HandlerFunc(s.handleTransferRetry)
	r.Host(s.cfg.HTTP.RootDomain).Path("/transfers/outgoing/{id}/cancel").Methods("POST").
		HandlerFunc(s.handleTransferCancel(database.TransferDirectionOutgoing))

	// API tokens (M6-03a): the shell's API tokens page lists the caller's
	// tokens, creates one (the plaintext token is returned once) and revokes
	// by the token hash id. Serving requests with a token is M6-03b.
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/api-tokens").Methods("GET").
		HandlerFunc(s.handleAPITokenList)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/api-tokens").Methods("POST").
		HandlerFunc(s.handleAPITokenCreate)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/api-tokens/{id}/revoke").Methods("POST").
		HandlerFunc(s.handleAPITokenRevoke)

	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/backup").Methods(http.MethodPost).
		HandlerFunc(s.handleGrainBackup)
	// The root-host static FileServer catch-all below matches every method, so
	// gorilla/mux's method-mismatch 405 would otherwise turn into a 404 from the
	// file server. Keep the method contract explicit; the backup handler is
	// never reached for a GET.
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/{id}/backup").Methods(http.MethodGet).
		HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		})

	// Restore uploads a backup zip and creates a new grain owned by the
	// caller. The body is a raw application/zip, so a form post cannot reach
	// it; the shell sends it with fetch(). M5-08 documents both endpoints.
	r.Host(s.cfg.HTTP.RootDomain).Path("/grain/restore").Methods("POST").
		HandlerFunc(s.handleGrainRestore)

	// App icons are embedded in the installed package's manifest. The
	// shell asks for one per app; the caller's session decides which
	// package is visible (icons are per-user, like packages).
	r.Host(s.cfg.HTTP.RootDomain).Path("/app-icon/{appId}/{size}").Methods("GET").
		HandlerFunc(s.handleAppIcon)

	// App index backend (M6-01a). JSON for the shell, a local icon proxy
	// for <img>, and the manual refresh entry point (M6-01b's button).
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/apps/index").Methods("GET").
		HandlerFunc(s.handleAppIndex)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/apps/index/refresh").Methods("POST").
		HandlerFunc(s.handleAppIndexRefresh)
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/apps/index/icon/{appId}").Methods("GET").
		HandlerFunc(s.handleAppIndexIcon)
	// Install-by-URL (M6-01b R1). The account route is the shell's JSON
	// endpoint (user role, own install; admins may pass global=true); the
	// admin route is the server-rendered form below.
	r.Host(s.cfg.HTTP.RootDomain).Path("/account/apps/install-url").Methods("POST").
		HandlerFunc(s.handleAccountInstallURL)

	// Signup and invite management (M3-02). Both are plain HTML: the
	// invitee may have no shell bundle cached, and the admin page is
	// server-rendered so it does not depend on the wasm build.
	r.Host(s.cfg.HTTP.RootDomain).Path("/signup/{token}").Methods("GET").
		HandlerFunc(s.handleSignupForm)
	r.Host(s.cfg.HTTP.RootDomain).Path("/signup/{token}").Methods("POST").
		HandlerFunc(s.handleSignupSubmit)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/invites").Methods("GET").
		HandlerFunc(s.handleListInvites)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/invites").Methods("POST").
		HandlerFunc(s.handleCreateInvite)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/invites/{id}/revoke").Methods("POST").
		HandlerFunc(s.handleRevokeInvite)

	// Admin pages (M3-07b). Server-rendered HTML with a per-session CSRF
	// token; every guard re-reads the role from the database, never from a
	// cookie flag. DELETE /admin/users/{id} is the programmatic shape;
	// HTML forms post to /admin/users/{id}/delete instead.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin").Methods("GET").
		HandlerFunc(s.handleAdminHome)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/users").Methods("GET").
		HandlerFunc(s.handleAdminUsers)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/users/{id}/role").Methods("POST").
		HandlerFunc(s.handleAdminSetRole)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/users/{id}/disable").Methods("POST").
		HandlerFunc(s.handleAdminDisable)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/users/{id}/enable").Methods("POST").
		HandlerFunc(s.handleAdminEnable)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/users/{id}/delete").Methods("GET").
		HandlerFunc(s.handleAdminDeleteForm)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/users/{id}/delete").Methods("POST").
		HandlerFunc(s.handleAdminDelete)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/users/{id}").Methods("DELETE").
		HandlerFunc(s.handleAdminDelete)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/audit").Methods("GET").
		HandlerFunc(s.handleAdminAudit)

	// Admin apps and settings (M3-07c). Same guard, CSRF and audit trail as
	// the user pages above; these add the package list (including global
	// installs), live-editable settings, and the SMTP test.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/apps").Methods("GET").
		HandlerFunc(s.handleAdminApps)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/apps/{id}/uninstall").Methods("POST").
		HandlerFunc(s.handleAdminUninstallApp)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/apps/install-url").Methods("POST").
		HandlerFunc(s.handleAdminInstallURL)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/settings").Methods("GET").
		HandlerFunc(s.handleAdminSettings)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/settings").Methods("POST").
		HandlerFunc(s.handleAdminSettingsSave)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/smtp-test").Methods("POST").
		HandlerFunc(s.handleAdminSMTPTest)

	// Inbound mail status and policy (M17-06). Same admin guard, CSRF form
	// and audit trail as the other admin pages; never shows message bodies
	// or sender addresses.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/mail").Methods("GET").
		HandlerFunc(s.handleAdminMail)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/mail").Methods("POST").
		HandlerFunc(s.handleAdminMailSave)
	// Grain transfer policy and diagnostics (M17-09).
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/transfers").Methods("GET").
		HandlerFunc(s.handleAdminTransfers)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/transfers").Methods("POST").
		HandlerFunc(s.handleAdminTransfersSave)
	// Admin system-log download (M17-24): the GET pages a warning and the
	// form, POST mints a short-lived single-use token and redirects to the
	// download, GET download consumes the token and streams the bounded log.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/logs").Methods("GET").
		HandlerFunc(s.handleAdminLogs)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/logs/token").Methods("POST").
		HandlerFunc(s.handleAdminLogToken)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/logs/download/{token}").Methods("GET").
		HandlerFunc(s.handleAdminLogDownload)

	// Per-grain cgroup overrides (M6-05a R4). Like /admin/apps, one page plus
	// one POST per grain; failures are rendered, mutations are audited.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/grains").Methods("GET").
		HandlerFunc(s.handleAdminGrains)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/grains/{id}/limits").Methods("POST").
		HandlerFunc(s.handleAdminGrainLimits)
	// Per-grain process breakdown (M9-05). Read-only diagnostic; no CSRF token.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/grains/{id}/resources").Methods("GET").
		HandlerFunc(s.handleAdminGrainResources)

	// Resource overview (M9-04). Read-only admin page; no CSRF token.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/resources").Methods("GET").
		HandlerFunc(s.handleAdminResources)

	// Organizations (M3-08). Admin pages are server-rendered like the rest of
	// /admin; the branding routes are public because the signup and login
	// pages that display them are unauthenticated.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs").Methods("GET").
		HandlerFunc(s.handleAdminOrgs)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs").Methods("POST").
		HandlerFunc(s.handleAdminCreateOrg)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}").Methods("GET").
		HandlerFunc(s.handleAdminOrg)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}").Methods("POST").
		HandlerFunc(s.handleAdminUpdateOrg)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}/logo").Methods("POST").
		HandlerFunc(s.handleAdminOrgBranding("logo"))
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}/splash").Methods("POST").
		HandlerFunc(s.handleAdminOrgBranding("splash"))
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}/members/{accountId}/remove").Methods("POST").
		HandlerFunc(s.handleAdminRemoveOrgMember)
	// M17-25: re-add a removed member (verified-email check) and server-admin
	// designation/removal of organization admins.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}/members/{accountId}/readd").Methods("POST").
		HandlerFunc(s.handleAdminReaddOrgMember)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}/admins").Methods("POST").
		HandlerFunc(s.handleAdminAddOrgAdmin)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}/admins/{accountId}/remove").Methods("POST").
		HandlerFunc(s.handleAdminRemoveOrgAdmin)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/orgs/{id}/delete").Methods("POST").
		HandlerFunc(s.handleAdminDeleteOrg)

	// LDAP group-to-role mappings (M17-02). Admin-only, CSRF-protected forms,
	// audited like the other admin mutations.
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/ldap").Methods("GET").
		HandlerFunc(s.handleAdminLDAP)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/ldap/mappings").Methods("POST").
		HandlerFunc(s.handleAdminLDAPAdd)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/ldap/mappings/delete").Methods("POST").
		HandlerFunc(s.handleAdminLDAPDelete)
	r.Host(s.cfg.HTTP.RootDomain).Path("/admin/ldap/mappings/confirm").Methods("POST").
		HandlerFunc(s.handleAdminLDAPConfirm)
	r.Host(s.cfg.HTTP.RootDomain).Path("/org/logo").Methods("GET").
		HandlerFunc(s.handleOrgLogo)
	r.Host(s.cfg.HTTP.RootDomain).Path("/org/splash").Methods("GET").
		HandlerFunc(s.handleOrgSplash)

	// JavaScript shell bridge (M12-02). Root-host JSON under /shell/api/,
	// registered before the static catch-all alongside the other JSON routes.
	s.registerShellBridge(r)

	// Root HTML document. Register these before the static catch-all:
	// http.FileServer would redirect /index.html to /, and the HTML document
	// gets Cache-Control: no-cache.
	r.Host(s.cfg.HTTP.RootDomain).Path("/").Methods("GET").
		HandlerFunc(s.handleShellIndex)
	r.Host(s.cfg.HTTP.RootDomain).Path("/index.html").Methods("GET").
		HandlerFunc(s.handleShellIndex)

	r.Host(s.cfg.HTTP.RootDomain).Handler(http.FileServer(http.FS(embed.Content)))

	// A bearer token on the root host (M6-03b R2) is dispatched before the
	// router so it cannot be shadowed by a shell route of the same path. The
	// token host route above is separate; a bearer header on a token host is
	// not consulted (one delivery form per token).
	return s.securityHeaders(s.observeInterfaces(s.checkExternalHost(s.bodyReadDeadline(s.rootOriginGate(s.languageOverride(s.dispatchBearerToken(r)))))))
}

// handleShellIndex serves the JavaScript shell HTML document at / and
// /index.html. The rest of the embedded assets stay on the http.FileServer
// catch-all.
func (s *server) handleShellIndex(w http.ResponseWriter, req *http.Request) {
	content, err := embed.Content.ReadFile("index.html")
	if err != nil {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(content)
}

// dispatchBearerToken routes requests that present an `Authorization: Bearer`
// header on the root host to the API token handler (M6-03b R2). Requests
// without a Bearer scheme, and requests on any other host, go to next.
func (s *server) dispatchBearerToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		token, ok := bearerTokenFromRequest(req)
		if !ok {
			next.ServeHTTP(w, req)
			return
		}
		_, host := s.cfg.HTTP.externalRequest(req)
		if !strings.EqualFold(host, s.cfg.HTTP.RootDomain) {
			next.ServeHTTP(w, req)
			return
		}
		// M17-08: the transfer pull routes authenticate their own outgoing
		// transfer tokens by hash; an Authorization: Bearer header on them
		// must not be dispatched to API token serving (which would hide the
		// route behind a 403 for the unknown API token).
		if strings.HasPrefix(req.URL.Path, "/transfers/") {
			next.ServeHTTP(w, req)
			return
		}
		s.serveAPIToken(w, req, token, database.APITokenDeliveryBearer)
	})
}

func (s *server) getWebSession(ctx context.Context, wsp webSessionParams, sess session.GrainSession) (websession.WebSession, error) {
	return s.getWebSessionWithOptions(ctx, wsp, sess, webSessionOptions{})
}

// webSessionOptions adjusts how a web session is authorized. The zero value is
// the ordinary cookie-backed session: the account's live grant on the grain
// supplies the permissions.
type webSessionOptions struct {
	// fixed, when true, makes permissions the session's exact permission set
	// instead of the account's live grant. API tokens (M6-03b) use this for
	// grain-scoped tokens so a restricted token cannot borrow the creator's
	// wider grant. The set is padded/truncated to the app's current
	// permission list when the session is created.
	fixed       bool
	permissions []bool

	// apiSession, when true, asks the app for the ApiSession session type
	// (M17-19) with ApiSession.Params instead of WebSession. When the app
	// answers Unimplemented the session falls back to WebSession with
	// basePath "https://sandbox", like Sandstorm's gateway.
	apiSession bool

	// remoteAddress, when valid, is passed in ApiSession.Params.remoteAddress.
	// It is only set when the request opted into address passthrough with
	// X-Sandstorm-Passthrough: address, and is always the real peer address.
	remoteAddress netip.Addr
}

func (s *server) getWebSessionWithOptions(
	ctx context.Context,
	wsp webSessionParams,
	sess session.GrainSession,
	opts webSessionOptions,
) (websession.WebSession, error) {
	// Sessions are per browser tab. A cookie that carries no tab id (minted
	// before per-tab ids existed, or by a caller that did not go through
	// /_sandstorm-init) gets a fresh one; never pass "" to the app.
	if sess.TabID == "" {
		sess.TabID = tokenutil.Gen128Base64()
	}

	// The cookie carries the account that minted it; it does not carry any
	// authority. An empty id means the cookie predates the field (or was
	// not minted for an account), and grants nothing.
	accountID := types.AccountID(sess.AccountID)
	if accountID == "" {
		return websession.WebSession{}, ErrNoAccess
	}

	// A powerbox provider session is never a saved-view session (M17-18):
	// the two purposes are separate and mixing them fails closed.
	if sess.Powerbox != nil && sess.ViewID != "" {
		return websession.WebSession{}, ErrNoAccess
	}

	// A trashed grain is gone from the user's point of view, even for its
	// owner and an admin. Check before resolving permissions or starting a
	// container: an open tab must start failing on its next request.
	trashed, err := s.grainTrashed(sess.GrainID)
	if err != nil {
		return websession.WebSession{}, err
	}
	if trashed {
		return websession.WebSession{}, ErrGrainTrashed
	}

	// A grain over its disk quota refuses new sessions (M6-05b R2/R5). The
	// check is applied only when a session has to be created below, so an
	// already-open tab (a cached session) keeps working; writes through it
	// are refused by the request gate in the ui-host handler / serveAPIToken.
	overQuota, err := s.grainOverQuota(sess.GrainID)
	if err != nil {
		return websession.WebSession{}, err
	}

	// A saved-view session (M17-18) must resolve to the caller's live
	// keyring view on every request, before the session cache is consulted:
	// dropping the view or revoking access makes the next request from an
	// open view iframe fail closed instead of returning the cached session.
	var view database.KeyringView
	if sess.ViewID != "" {
		view, err = s.viewForWebSession(accountID, sess.GrainID, types.ViewID(sess.ViewID))
		if err != nil {
			return websession.WebSession{}, err
		}
	}

	// A powerbox provider session purpose (M17-12) is revalidated against the
	// registry before anything else: the cookie carries identity/purpose only.
	var (
		providerSess providerSession
		requestInfo  []pb.PowerboxDescriptor
	)
	if sess.Powerbox != nil {
		if sess.Powerbox.TabID != "" {
			sess.TabID = sess.Powerbox.TabID
		}
		ps, ok := s.lookupPowerboxProvider(sess, accountID)
		if !ok {
			return websession.WebSession{}, ErrNoAccess
		}
		providerSess = ps
		if ps.kind == "request" {
			requestInfo, err = s.matchedRequestDescriptors(sess.GrainID, ps.query)
			if err != nil {
				return websession.WebSession{}, err
			}
		}
	}

	// Resolve the account's permissions up front: they are part of the
	// cache key (so a changed grant produces a new session) and the
	// request must fail with 403 before we spin up a container. Do not
	// hold the state mutex across this database I/O.
	var (
		permissionsKey string
		resolvePerms   func(tx database.Tx, n int) ([]bool, error)
	)
	if opts.fixed {
		// A fixed set (an API token's) is the authority; it still sizes to
		// the app's current permission list below, like a live grant.
		permissionsKey = "apitoken:" + permissionsString(opts.permissions)
		fixed := opts.permissions
		resolvePerms = func(_ database.Tx, n int) ([]bool, error) {
			return sizePermissions(fixed, n), nil
		}
	} else if sess.ViewID != "" {
		// A saved-view session intersects the account's live grant with the
		// keyring view's stored permission set (an empty stored set means
		// "the live grant"). The cache key includes both, so it never
		// collides with a root session or survives a permission change.
		liveKey, err := s.grainPermissionsDigest(sess.GrainID, accountID)
		if err != nil {
			return websession.WebSession{}, err
		}
		storedKey := "live"
		if len(view.Permissions) > 0 {
			storedKey = permissionsString(view.Permissions)
		}
		permissionsKey = "view:" + sess.ViewID + ":" + storedKey + ":" + liveKey
		grainID := sess.GrainID
		viewPerms := append([]bool(nil), view.Permissions...)
		resolvePerms = func(tx database.Tx, n int) ([]bool, error) {
			perms, err := resolvePermissions(tx, accountID, grainID, n)
			if err != nil {
				return nil, err
			}
			if len(viewPerms) > 0 {
				stored := sizePermissions(viewPerms, n)
				for i := range perms {
					perms[i] = perms[i] && stored[i]
				}
			}
			return perms, nil
		}
	} else {
		permissionsKey, err = s.grainPermissionsDigest(sess.GrainID, accountID)
		if err != nil {
			return websession.WebSession{}, err
		}
		grainID := sess.GrainID
		resolvePerms = func(tx database.Tx, n int) ([]bool, error) {
			return resolvePermissions(tx, accountID, grainID, n)
		}
	}

	// The profile is also part of every new session's UserInfo. Read it
	// here, outside the keyed session thunk, so a changed name is visible
	// to the next session and not cached with the grain's container.
	profile, accountDisabled, err := s.accountProfile(accountID)
	if err != nil {
		return websession.WebSession{}, err
	}

	key := grainSessionKey{
		userSessionID: string(sess.SessionID),
		grainID:       sess.GrainID,
		viewID:        sess.ViewID,
		tabID:         sess.TabID,
		permissions:   permissionsKey,

		basePath:            wsp.BasePath,
		userAgent:           wsp.UserAgent,
		acceptableLanguages: strings.Join(wsp.AcceptableLanguages, ","),
		apiSession:          opts.apiSession,
		remoteAddress:       opts.remoteAddress.String(),
	}
	if sess.Powerbox != nil {
		key.powerboxKey = sess.Powerbox.Kind + ":" + sess.Powerbox.SessionID
	}
	webSessionThunk := mutex.With1(&s.state, func(state *serverState) *thunk.Thunk[orerr.OrErr[websession.WebSession]] {
		gs, ok := state.grainSessions[key]
		if ok {
			return gs.webSession
		}
		if overQuota {
			return thunk.Ready(orerr.New(websession.WebSession{}, ErrGrainOverQuota))
		}
		newContainer := state.newContainer
		if newContainer == nil {
			newContainer = state.containers.Get
		}
		c, err := newContainer(context.Background(), s.log, s.db, sess.GrainID)
		if err != nil {
			return thunk.Ready(orerr.New(websession.WebSession{}, err))
		}
		// Remember the container so restart/trash/purge can stop it even
		// when it came from an injected test factory instead of
		// ContainerSet.Start (which records it itself).
		if _, ok := state.containers.containersByGrainID[sess.GrainID]; !ok {
			state.containers.containersByGrainID[sess.GrainID] = c
		}
		// Waking a grain from standby: record it running so the next sweep
		// measures idleness from now (M17-10 R4). ContainerSet.Start does
		// the same for the real factory.
		s.markGrainRunning(sess.GrainID)
		webSessionThunk := thunk.Go(func() orerr.OrErr[websession.WebSession] {
			mainView := grain.MainView(c.Bootstrap.AddRef())
			defer mainView.Release()
			// TODO: we shouldn't need to do this for every session we get, only on
			// grain boot.
			viewInfoFut, rel := mainView.GetViewInfo(ctx, nil)
			defer rel()

			viewInfo, err := viewInfoFut.Struct()
			if err != nil {
				return orerr.New(websession.WebSession{}, err)
			}
			viewInfoPermissions, err := viewInfo.Permissions()
			if err != nil {
				return orerr.New(websession.WebSession{}, err)
			}
			tx, err := s.db.BeginWriteTx(ctx)
			if err != nil {
				return orerr.New(websession.WebSession{}, err)
			}
			defer tx.Rollback()

			// Size the permissions to the app's current list; the app may
			// have gained or lost permissions since the grant was stored.
			// Re-resolve against the database rather than trusting the
			// cached digest: the cookie supplies identity, the database
			// supplies authority. A token session uses its fixed set
			// instead (M6-03b).
			permissions, err := resolvePerms(tx, viewInfoPermissions.Len())
			if err != nil {
				return orerr.New(websession.WebSession{}, err)
			}

			if err = tx.SetGrainViewInfo(string(sess.GrainID), viewInfo); err != nil {
				return orerr.New(websession.WebSession{}, err)
			}
			if err = tx.Commit(); err != nil {
				return orerr.New(websession.WebSession{}, err)
			}

			// M17-18: a saved-view session starts from the saved UiView
			// capability instead of the grain root. Restoring it before
			// NewSession means the app sees the saved document. Powerbox
			// branches keep using mainView; ViewInfo caching stays on mainView.
			var restoredView grain.UiView
			if sess.ViewID != "" {
				fut, rel := mainView.Restore(ctx, func(p grain.MainView_restore_Params) error {
					return p.SetObjectId(view.ObjectID.ToPtr())
				})
				res, restoreErr := fut.Struct()
				if restoreErr != nil {
					rel()
					s.log.Warn("saved view could not be restored",
						"grain", sess.GrainID, "view", sess.ViewID, "error", restoreErr)
					return orerr.New(websession.WebSession{}, ErrNoAccess)
				}
				// Read and reference the capability before releasing the
				// call's results message; the pointer lives in that message.
				restoredCap := res.Cap().AddRef()
				rel()
				if !restoredCap.IsValid() {
					restoredCap.Release()
					return orerr.New(websession.WebSession{}, ErrNoAccess)
				}
				restoredView = grain.UiView(restoredCap)
				defer restoredView.Release()
			}

			// Token sessions cap tieToUser at the token's fixed set so a
			// restricted token cannot borrow the account's wider grant.
			var permissionCap []bool
			if opts.fixed {
				permissionCap = append([]bool(nil), permissions...)
			}

			// One source of truth: the session context reports exactly the
			// permissions this session was created with; tieToUser re-checks
			// the live grant against the account and grain below.
			//
			// It is served as hack-session.capnp's HackSessionContext, which
			// extends Grain.SessionContext with EmailSendPort (M4-07): an app
			// downcasts the context it was handed and calls send(). The
			// inherited SessionContext methods keep their interface id and
			// ordinals, so nothing else changes.
			baseCtx := sessionCtxImpl{
				perms:         permissions,
				permissionCap: permissionCap,
				accountID:     accountID,
				grainID:       sess.GrainID,
				sessionID:     session.IDKey(sess.SessionID),
				server:        s,
				opened:        &openedViews{},
				subs:          newSessionWatch(s, accountID, sess.GrainID, len(permissions)),
				caps:          newAttenuatedCapRegistry(),
				identity:      &identitySession{},
			}
			// M17-16: track this session context so revoking its grant,
			// session or grain makes the next app RPC fail promptly.
			sessionKeys := capKeys{
				grainID:   sess.GrainID,
				accountID: accountID,
				sessionID: session.IDKey(sess.SessionID),
			}
			baseCtx.lifecycle = s.trackCapability(sessionKeys, "session-context", baseCtx.teardown)
			var sessionCtx hacksession.HackSessionContext
			if sess.Powerbox != nil {
				sessionCtx = hacksession.HackSessionContext_ServerToClient(powerboxSessionCtxImpl{
					sessionCtxImpl:    baseCtx,
					sessionKind:       providerSess.kind,
					providerSessionID: providerSess.id,
					requestingGrain:   providerSess.requestingGrain,
					queryIndex:        providerSess.queryIndex,
					query:             providerSess.query,
				})
			} else {
				sessionCtx = hacksession.HackSessionContext_ServerToClient(baseCtx)
			}

			// fillUserInfo populates the common UserInfo fields every session
			// constructor takes.
			fillUserInfo := func(userInfo identity.UserInfo) error {
				// The id is a digest, not the account id: the bridge
				// requires 32 bytes. See identityIDForAccount.
				if err := userInfo.SetIdentityId(
					identityIDForAccount(accountID)); err != nil {
					return err
				}
				userPermissions, err := userInfo.NewPermissions(int32(len(permissions)))
				if err != nil {
					return err
				}
				for i, granted := range permissions {
					userPermissions.Set(i, granted)
				}
				if err := s.applyProfileToUserInfo(userInfo, accountID, profile); err != nil {
					return err
				}
				// M17-15: hand the acting user's Identity capability to the
				// app. A disabled account gets none (R4), and the capability
				// is revoked when the session ends (sessionCtxImpl.Shutdown).
				// M17-16: also register it so session revocation and account
				// disable/delete revoke it immediately.
				if !accountDisabled {
					baseCtx.identity.attachLifecycle(
						s.trackCapability(sessionKeys, "identity", baseCtx.identity.setRevoked),
					)
					if err := userInfo.SetIdentity(
						s.identityForProfile(accountID, profile, baseCtx.identity),
					); err != nil {
						return err
					}
				}
				return nil
			}
			var webSession websession.WebSession
			switch {
			case sess.Powerbox != nil && providerSess.kind == "request":
				newSessionFut, rel := mainView.NewRequestSession(
					ctx,
					func(p grain.UiView_newRequestSession_Params) error {
						userInfo, err := p.NewUserInfo()
						if err != nil {
							return err
						}
						if err := fillUserInfo(userInfo); err != nil {
							return err
						}
						p.SetSessionType(websession.WebSession_TypeID)
						if err := p.SetContext(grain.SessionContext(sessionCtx)); err != nil {
							return err
						}
						if err := p.SetTabId([]byte(sess.TabID)); err != nil {
							return err
						}
						params, err := websession.NewParams(p.Segment())
						if err != nil {
							return err
						}
						if err := wsp.Insert(params); err != nil {
							return err
						}
						if err := p.SetSessionParams(params.ToPtr()); err != nil {
							return err
						}
						lst, err := p.NewRequestInfo(int32(len(requestInfo)))
						if err != nil {
							return err
						}
						for i, desc := range requestInfo {
							if err := capnp.Struct(lst.At(i)).CopyFrom(capnp.Struct(desc)); err != nil {
								return err
							}
						}
						return nil
					})
				defer rel()
				newSessionRes, err := newSessionFut.Struct()
				if err != nil {
					return orerr.New(websession.WebSession{}, err)
				}
				webSession = websession.WebSession(newSessionRes.Session().AddRef())
			case sess.Powerbox != nil && providerSess.kind == "offer":
				offerCap, offerDesc, _, ok := s.powerbox.peekOfferForShell(
					providerSess.offerToken, accountID, session.IDKey(sess.SessionID),
				)
				if !ok {
					return orerr.New(websession.WebSession{}, ErrPowerboxTokenInvalid)
				}
				transferred := false
				newSessionFut, rel := mainView.NewOfferSession(
					ctx,
					func(p grain.UiView_newOfferSession_Params) error {
						userInfo, err := p.NewUserInfo()
						if err != nil {
							return err
						}
						if err := fillUserInfo(userInfo); err != nil {
							return err
						}
						p.SetSessionType(websession.WebSession_TypeID)
						if err := p.SetContext(grain.SessionContext(sessionCtx)); err != nil {
							return err
						}
						if err := p.SetTabId([]byte(sess.TabID)); err != nil {
							return err
						}
						params, err := websession.NewParams(p.Segment())
						if err != nil {
							return err
						}
						if err := wsp.Insert(params); err != nil {
							return err
						}
						if err := p.SetSessionParams(params.ToPtr()); err != nil {
							return err
						}
						if err := p.SetOffer(offerCap); err != nil {
							return err
						}
						transferred = true
						descCopy, err := p.NewDescriptor()
						if err != nil {
							return err
						}
						if err := capnp.Struct(descCopy).CopyFrom(capnp.Struct(offerDesc)); err != nil {
							return err
						}
						return nil
					})
				defer func() {
					rel()
					if !transferred {
						offerCap.Release()
					}
				}()
				newSessionRes, err := newSessionFut.Struct()
				if err != nil {
					return orerr.New(websession.WebSession{}, err)
				}
				webSession = websession.WebSession(newSessionRes.Session().AddRef())
			default:
				sessionView := grain.UiView(mainView)
				if sess.ViewID != "" {
					sessionView = restoredView
				}
				// Snapshot the session context so the ApiSession attempt and
				// its WebSession fallback each get their own reference: a
				// failed first attempt releases the context it was handed
				// (M17-19).
				ctxSnap := capnp.Client(sessionCtx).Snapshot()
				capnp.Client(sessionCtx).Release()
				defer ctxSnap.Release()
				newSession := func(
					sessionType uint64,
					setParams func(p grain.UiView_newSession_Params) error,
				) (websession.WebSession, error) {
					clientSnap := ctxSnap.AddRef()
					ctxClient := hacksession.HackSessionContext(clientSnap.Client())
					clientSnap.Release()
					handed := false
					defer func() {
						if !handed {
							capnp.Client(ctxClient).Release()
						}
					}()
					newSessionFut, rel := sessionView.NewSession(
						ctx,
						func(p grain.UiView_newSession_Params) error {
							userInfo, err := p.NewUserInfo()
							if err != nil {
								return err
							}
							if err := fillUserInfo(userInfo); err != nil {
								return err
							}
							p.SetSessionType(sessionType)
							if err := p.SetContext(grain.SessionContext(ctxClient)); err != nil {
								return err
							}
							handed = true
							if err := p.SetTabId([]byte(sess.TabID)); err != nil {
								return err
							}
							return setParams(p)
						})
					defer rel()
					newSessionRes, err := newSessionFut.Struct()
					if err != nil {
						return websession.WebSession{}, err
					}
					return websession.WebSession(newSessionRes.Session().AddRef()), nil
				}
				if opts.apiSession {
					// M17-19: API token sessions ask for the ApiSession
					// session type and pass ApiSession.Params. Like
					// Sandstorm's gateway, any refusal falls back to
					// WebSession with the fake https://sandbox base path
					// (a real sandstorm-http-bridge refuses ApiSession when
					// its config has no apiPath).
					ws, err := newSession(
						apisession.ApiSession_TypeID,
						func(p grain.UiView_newSession_Params) error {
							apiParams, err := apisession.NewApiSession_Params(p.Segment())
							if err != nil {
								return err
							}
							if opts.remoteAddress.IsValid() {
								addr, err := apiParams.NewRemoteAddress()
								if err != nil {
									return err
								}
								encodeIPAddress(addr, opts.remoteAddress)
							}
							return p.SetSessionParams(apiParams.ToPtr())
						})
					if err != nil {
						sandboxParams := webSessionParams{BasePath: "https://sandbox"}
						ws, err = newSession(
							websession.WebSession_TypeID,
							func(p grain.UiView_newSession_Params) error {
								params, perr := websession.NewParams(p.Segment())
								if perr != nil {
									return perr
								}
								if werr := sandboxParams.Insert(params); werr != nil {
									return werr
								}
								return p.SetSessionParams(params.ToPtr())
							})
					}
					if err != nil {
						return orerr.New(websession.WebSession{}, err)
					}
					webSession = ws
				} else {
					ws, err := newSession(
						websession.WebSession_TypeID,
						func(p grain.UiView_newSession_Params) error {
							params, perr := websession.NewParams(p.Segment())
							if perr != nil {
								return perr
							}
							if werr := wsp.Insert(params); werr != nil {
								return werr
							}
							return p.SetSessionParams(params.ToPtr())
						})
					if err != nil {
						return orerr.New(websession.WebSession{}, err)
					}
					webSession = ws
				}
			}
			_ = requestInfo
			return orerr.New(webSession, nil)
		})

		state.grainSessions[key] = grainSession{
			webSession: webSessionThunk,
		}
		return webSessionThunk
	})
	webSession, err := webSessionThunk.Force().Get()
	return webSession.AddRef(), err
}

// grainPermissionsDigest computes the part of the grain session cache key
// that depends on the account's grants, using a short read transaction.
func (s *server) grainPermissionsDigest(grainID types.GrainID, accountID types.AccountID) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	return permissionsDigest(tx, accountID, grainID)
}

// viewForWebSession resolves the caller's live keyring view for a saved-view
// grain session (M17-18). Unknown, foreign, dropped, trashed, root or
// other-grain views are ErrNoAccess, never a leak of which part failed.
func (s *server) viewForWebSession(
	accountID types.AccountID,
	grainID types.GrainID,
	viewID types.ViewID,
) (database.KeyringView, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return database.KeyringView{}, err
	}
	defer tx.Rollback()
	view, found, err := tx.AccountKeyring(accountID).View(viewID)
	if err != nil {
		return database.KeyringView{}, err
	}
	if !found || view.IsRoot || view.GrainID != grainID || !view.ObjectID.IsValid() {
		return database.KeyringView{}, ErrNoAccess
	}
	return view, nil
}

// accountProfile reads an account's stored profile and whether an admin
// disabled the account, in a short transaction. It is used on the web-session
// path, where reading the profile with the grain transaction would hold a lock
// across the container handshake. A disabled account gets no Identity
// capability in new sessions (M17-15 R4).
func (s *server) accountProfile(accountID types.AccountID) (identity.Profile, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return identity.Profile{}, false, err
	}
	defer tx.Rollback()
	profile, err := tx.AccountProfile(accountID)
	if errors.Is(err, database.ErrNoSuchAccount) {
		return identity.Profile{}, false, ErrNoAccess
	}
	if err != nil {
		return identity.Profile{}, false, err
	}
	disabled, err := tx.AccountDisabled(accountID)
	if err != nil {
		return identity.Profile{}, false, err
	}
	return profile, disabled, nil
}

// grainTrashed reports whether the grain is in the trash. A missing grain is
// reported as ErrNoAccess: the request named something the caller cannot use,
// and 403 is the right answer for a stale cookie.
func (s *server) grainTrashed(grainID types.GrainID) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	trashed, err := tx.GrainTrashed(grainID)
	if errors.Is(err, database.ErrNoSuchGrain) {
		return false, ErrNoAccess
	}
	if err != nil {
		return false, err
	}
	return trashed, nil
}

// dropGrainRuntime stops the grain's container and forgets its cached
// sessions, without touching the grain's row or its data. Trash uses it so a
// trashed grain stops running; M1-02b reuses it before deleting the directory.
//
// The grain's debug log ring is deliberately left in place: a restart or a
// backup uses this function, and after a restart the user wants to see the
// crash that preceded it. Paths that end the grain's life use dropGrainData
// instead.
//
// The container is killed after the state lock is released: an in-flight
// request that still holds a reference may fail with 410 or 500, which is
// accepted. The container is returned (and whether one was found), so a caller
// that removes the directory can Wait for it outside the lock.
func (s *server) dropGrainRuntime(grainID types.GrainID) (container.Container, bool) {
	var killed container.Container
	found := false
	// The email receive capability belongs to the container that is about to
	// die; a restarted container gets a fresh session (M17-05 R8).
	s.releaseInboundMailSession(grainID)
	s.state.With(func(st *serverState) {
		if c, ok := st.containers.containersByGrainID[grainID]; ok {
			killed = c
			found = true
			delete(st.containers.containersByGrainID, grainID)
		}
		// The MainView client belongs to the connection that is about to
		// die; a restarted container gets a fresh one from Start.
		st.containers.releaseView(grainID)
		for k := range st.grainSessions {
			if k.grainID == grainID {
				st.grainSessions[k].Release()
				delete(st.grainSessions, k)
			}
		}
	})
	if found {
		killed.Kill()
	}
	return killed, found
}

// dropGrainData is dropGrainRuntime plus the grain's debug log: the paths that
// trash a grain or delete it for good call this, so a grain the user can no
// longer see does not keep its app's output in memory. The ring is removed
// under the state lock; the container is killed outside it.
func (s *server) dropGrainData(grainID types.GrainID) (container.Container, bool) {
	killed, found := s.dropGrainRuntime(grainID)
	// Wait for the killed container before forgetting its resource history:
	// the exit path records a final sample through onCgroupExit before
	// closing the exited channel, and forgetting first would let that sample
	// resurrect an entry for a trashed or deleted grain. Wait is safe on a
	// found test double and on the zero value, and repeated Wait calls (the
	// purge path also waits) return immediately.
	if found {
		killed.Wait()
	}
	if s.resources != nil {
		s.resources.forget(grainID)
	}
	s.state.With(func(st *serverState) {
		st.containers.deleteRing(grainID)
	})
	if s.standby != nil {
		s.standby.forget(grainID)
	}
	return killed, found
}

// logRing returns the grain's debug log ring, creating an empty one if the
// grain has never run since the server started.
func (s *server) logRing(grainID types.GrainID) *logging.Ring {
	var ring *logging.Ring
	s.state.With(func(st *serverState) {
		ring = st.containers.Ring(grainID)
	})
	return ring
}

// tabIDFromQuery returns the tab id carried by the shell's iframe URL, or a
// fresh one when it is absent or malformed. Old bookmarks and share links
// carry no tab id, and must still work.
func tabIDFromQuery(tab string) string {
	if validTabID(tab) {
		return tab
	}
	return tokenutil.Gen128Base64()
}

// validTabID reports whether tab looks like a base64url-encoded random id of
// sane length. The shell sends 22 characters (128 bits).
func validTabID(tab string) bool {
	if len(tab) < 16 || len(tab) > 64 {
		return false
	}
	for i := 0; i < len(tab); i++ {
		if tab[i] == '\r' || tab[i] == '\n' {
			return false
		}
	}
	_, err := base64.RawURLEncoding.DecodeString(tab)
	return err == nil
}

// closeEventStreams ends every long-lived SSE stream (handleShellEvents) so a
// graceful HTTP shutdown does not wait out its whole deadline for them.
// Safe to call more than once and from any listener's shutdown hook.
func (s *server) closeEventStreams() {
	if s.eventStreamsClosed == nil {
		return
	}
	s.eventsCloseOnce.Do(func() { close(s.eventStreamsClosed) })
}

func (s *server) Release() {
	// Stop inbound SMTP first so in-flight deliveries finish while the
	// database is still open, and write the stop audit row.
	s.stopInboundSMTP()
	s.releaseAllInboundMailSessions()
	// Stop the purge first and wait for it: a purge in flight uses the
	// database, which is closed below.
	if s.purgeCancel != nil {
		s.purgeCancel()
		<-s.purgeDone
		s.purgeCancel = nil
	}
	// Stop the scheduler before the database closes; a tick in flight reads
	// jobs and may write their next run time.
	if s.scheduleCancel != nil {
		s.scheduleCancel()
		<-s.scheduleDone
		s.scheduleCancel = nil
	}
	// Stop the email notifier: a flush reads the database and may write
	// the last-sent map.
	if s.notifyCancel != nil {
		s.notifyCancel()
		<-s.notifyDone
		s.notifyCancel = nil
	}
	// Stop the demo reset loop before the database closes (M5-07).
	if s.demoCancel != nil {
		s.demoCancel()
		<-s.demoDone
		s.demoCancel = nil
	}
	// Stop the app-index refresh loop before the database closes (M6-01a):
	// its settings source queries the settings table.
	if s.marketCancel != nil {
		s.marketCancel()
		<-s.marketDone
		s.marketCancel = nil
	}
	// Stop the disk-quota size check before the database closes (M6-05b).
	if s.diskQuotaCancel != nil {
		s.diskQuotaCancel()
		<-s.diskQuotaDone
		s.diskQuotaCancel = nil
	}
	// Stop the grain-resource sampling loop (M9-03). It does not touch the
	// database, but it must not run while containers are released below.
	if s.grainResourcesCancel != nil {
		s.grainResourcesCancel()
		<-s.grainResourcesDone
		s.grainResourcesCancel = nil
	}
	// Stop the standby sweep (M17-10) before the database closes and before
	// the containers are released: shutdown cleans up normally instead of
	// suspending grains one by one (R5).
	if s.standbyCancel != nil {
		s.standbyCancel()
		<-s.standbyDone
		s.standbyCancel = nil
	}
	s.stayAwakes.close()
	s.powerbox.releaseAll()
	// M17-16: drop every capability handed to an app and release its inner
	// references before the database closes. Runs after the loops above are
	// stopped so a teardown cannot race a poller.
	s.revokeCapabilities(capFilter{})
	// Stop incoming transfer workers before the database closes: they update
	// transfer rows, restore grains and may use the temp directory.
	if s.transferStop != nil {
		s.transferStop()
	}
	s.transferWG.Wait()
	// Connections still open at shutdown get their audit row now, while the
	// database is open (M4-09b: a connection that never closes must not leak
	// its "open" state forever).
	if s.ipConns != nil {
		s.ipConns.closeAll()
	}
	if s.udpSockets != nil {
		s.udpSockets.closeAll()
	}
	_ = s.db.Close()
	s.state.With(func(state *serverState) {
		state.containers.Release()
		for _, sess := range state.grainSessions {
			sess.Release()
		}
	})
}
