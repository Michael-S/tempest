package servermain

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/util"
)

func Main() {
	initStorage()
	lg := logging.NewLogger()
	db := util.Must(database.Open())
	// Layered settings must be built after the database schema exists: env
	// still wins, but a value an admin stored now applies at startup too, so
	// restart-required settings take effect on the next start.
	settingsSource := settings.NewLayered(db)
	cfg := ConfigFromSettings(lg, settingsSource)
	httpAddr := listenAddress(cfg.HTTP.BindAddress, cfg.HTTP.Port)
	httpsAddr := listenAddress(cfg.HTTP.BindAddress, cfg.HTTP.TLSPort)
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

	// Login providers whose client settings are present install their
	// /login/{type} routes here; a missing pair logs one warning and
	// disables that provider. No route code is added by M3-05: the framework
	// installs one pair per registered provider.
	srv.authRegistry.Load(srv.settings, lg, auth.GoogleFactory(), auth.GitHubFactory())

	if cfg.HTTP.KeyFile != "" {
		fi, err := os.Lstat(cfg.HTTP.KeyFile)
		util.Chkfatal(err)
		mode := fi.Mode()
		if mode&0077 != 0 {
			logging.Panic(lg,
				"https key file has incorrect permisisons; must have no access by group or other",
				"permissions", fmt.Sprintf("%o", mode&0777),
			)
		}
	}

	http.Handle("/", srv.Handler())
	lg.Info("Listening",
		"root-domain", cfg.HTTP.RootDomain,
		"http-addr", httpAddr,
		"https-addr", httpsAddr,
	)
	httpSrv := &http.Server{Addr: httpAddr}
	go monitorSignals(httpSrv)

	// We can't just use util.Chkfatal for the below, becasue
	// they *always* return an error -- we have to check which
	// error:
	checkServerError := func(err error) {
		if err != http.ErrServerClosed {
			panic(err)
		}
	}

	if cfg.HTTP.CertFile != "" && cfg.HTTP.KeyFile != "" {
		l, err := net.Listen("tcp", httpsAddr)
		util.Chkfatal(err)
		go func() {
			checkServerError(httpSrv.ServeTLS(
				l,
				cfg.HTTP.CertFile,
				cfg.HTTP.KeyFile,
			))
		}()
	}
	checkServerError(httpSrv.ListenAndServe())
}

func monitorSignals(srv *http.Server) {
	defer srv.Close()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs,
		// Signals that would normally kill us. Instead, stop the server
		// and let main() do shutdown.
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGHUP,
	)
	defer signal.Stop(sigs)
	<-sigs
}
