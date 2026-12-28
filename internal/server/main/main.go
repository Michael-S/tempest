package servermain

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/util"
)

func Main() {
	initStorage()
	// The server's own log output also goes into a bounded in-memory ring
	// (M17-24), so the admin system-log download has a fallback when journald
	// is not available.
	systemLogRing := logging.NewRing(maxSystemLogLines)
	lg := logging.NewLoggerTo(io.MultiWriter(os.Stdout, systemLogRing.WriterFor("stdout")))
	// Under the systemd unit Delegate=yes/DelegateSubgroup=supervisor makes
	// the unit cgroup writable by the service user; pick it up and enable the
	// controllers the sandbox launcher needs for per-grain cgroups. Outside
	// that unit (sysvinit, tests, an old unit) grains fall back to the legacy
	// path or run without limits with a launcher warning.
	if err := cgroup.InitDelegated(); err != nil {
		lg.Warn("cgroup v2 systemd delegation not available; grains may run without resource limits",
			"error", err)
	} else {
		lg.Info("using delegated cgroup v2 base", "base", cgroup.BasePath)
	}
	db := util.Must(database.Open())
	// Layered settings must be built after the database schema exists: env
	// still wins, but a value an admin stored now applies at startup too, so
	// restart-required settings take effect on the next start.
	settingsSource := settings.NewLayered(db)
	cfg := ConfigFromSettings(lg, settingsSource)
	// TLS (M5-06): an explicit certificate pair wins; otherwise a stored
	// certificate or ACME configuration drives GetCertificate on the HTTPS
	// listeners. With none of those, HTTPS stays off.
	certMgr, tlsConf, acmeEnabled, err := configureTLS(lg, settingsSource, cfg.HTTP)
	util.Chkfatal(err)
	cfg.HTTP.TLS = tlsConf != nil
	cfg.SystemLogRing = systemLogRing
	// Opt-in HTTP/3 (M15-01): warn once and skip UDP listeners when there is
	// no HTTPS listener for them to share a TLS configuration with.
	warnHTTP3WithoutTLS(lg, cfg.HTTP)
	if err := backfillPackageMetadata(db, lg); err != nil {
		// One broken package directory must not keep the server from
		// serving: the backfill already warns per-package, so this is a
		// database-level failure worth reporting but not worth exiting.
		lg.Error("backfilling package metadata", "error", err)
	}
	// Organization membership is derived from verified email domains; this
	// pass covers accounts that existed before an organization was defined
	// (M3-08 R2). It is idempotent and a failure is retried next start.
	if n, err := backfillOrgMembership(db); err != nil {
		lg.Error("backfilling organization membership", "error", err)
	} else if n > 0 {
		lg.Info("organization membership backfilled", "added", n)
	}
	sessionStore := session.NewStore(util.Must(session.GetKeys()))
	srv := newServer(cfg, lg, db, sessionStore)
	defer srv.Release()

	// The CLI's control socket (M5-04): `tempest backup` asks the server to
	// stop a grain before copying its data. A failure here does not stop the
	// server from serving; it only means a backup taken while the service
	// runs falls back to copying live data with a warning.
	if ctl, err := startControlSocket(config.ControlSocket, srv, lg); err != nil {
		lg.Error("local control socket unavailable; tempest backup cannot quiesce grains",
			"path", config.ControlSocket,
			"error", err,
		)
	} else {
		defer func() { _ = ctl.Close() }()
	}

	// Login providers whose client settings are present install their
	// /login/{type} routes here; a missing pair logs one warning and
	// disables that provider.
	srv.loadLoginProviders(lg)

	// Demo mode (M5-07): start the periodic reset job only when explicitly
	// enabled. startDemoReset logs a warning so a demo instance is loud.
	srv.startDemoReset()
	// Inbound SMTP (M17-05) starts only when INBOUND_MAIL_DOMAIN is configured
	// and inbound mail is enabled; a bind failure is logged without taking
	// the HTTP server down (M17-06 shows the status to admins).
	if err := srv.startInboundSMTP(); err != nil {
		lg.Error("inbound SMTP listener unavailable", "error", err)
	}
	if srv.offlineModeEnabled() {
		lg.Info("OFFLINE_MODE enabled: server-initiated network fetches are disabled")
	}

	if cfg.HTTP.KeyFile != "" {
		fi, err := os.Lstat(cfg.HTTP.KeyFile)
		util.Chkfatal(err)
		mode := fi.Mode()
		if mode&0077 != 0 {
			logging.Panic(lg,
				"https key file has incorrect permissions; must have no access by group or other",
				"permissions", fmt.Sprintf("%o", mode&0777),
			)
		}
	}

	handler := srv.Handler()
	specs, err := srv.listeners()
	util.Chkfatal(err)

	// Cancelling ctx unbinds every listener; awaitShutdown cancels it after the
	// drain.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The first Ensure runs in this goroutine, so startup serves any stored
	// certificate (or plain HTTP) while ACME issuance proceeds (M5-06 R2,
	// Pitfalls).
	if certMgr != nil && acmeEnabled {
		go certMgr.Run(ctx)
	}
	hijacked := &hijackTracker{}
	servers := make([]drainServer, 0, len(specs))
	for _, spec := range specs {
		if spec.UDP {
			conn, err := bindUDPListener(ctx, spec)
			util.Chkfatal(err)
			h3Srv := newHTTP3Server(handler, http3TLSConfig(tlsConf), conn, srv.closeEventStreams)
			servers = append(servers, h3Srv)
			lg.Info("Listening",
				"root-domain", cfg.HTTP.RootDomain,
				"addr", conn.LocalAddr().String(),
				"network", spec.Network,
				"tls", spec.TLS,
			)
			go func() {
				if err := serveHTTP3(ctx, lg, h3Srv); err != nil {
					// A listener that dies for a reason other than shutdown
					// is fatal, matching the TCP listeners.
					logging.Panic(lg, "HTTP/3 listener failed",
						"addr", conn.LocalAddr().String(),
						"error", err,
					)
				}
			}()
			continue
		}
		l, err := bindListener(ctx, spec)
		util.Chkfatal(err)
		httpSrv := newHTTPServer(handler, srv.closeEventStreams)
		httpSrv.ConnState = hijacked.connState
		servers = append(servers, httpSrv)
		lg.Info("Listening",
			"root-domain", cfg.HTTP.RootDomain,
			"addr", l.Addr().String(),
			"network", spec.Network,
			"tls", spec.TLS,
		)
		go func() {
			tlsForListener := tlsConf
			if !spec.TLS {
				tlsForListener = nil
			}
			if err := serve(ctx, lg, httpSrv, l, tlsForListener); err != nil {
				// A listener that dies for a reason other than shutdown is
				// fatal: the process must not keep serving a subset of its
				// addresses.
				logging.Panic(lg, "HTTP listener failed",
					"addr", l.Addr().String(),
					"error", err,
				)
			}
		}()
	}

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	util.Chkfatal(awaitShutdown(lg, sigs, servers, hijacked))
	signal.Stop(sigs)
}
