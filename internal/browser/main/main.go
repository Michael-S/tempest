package browsermain

import (
	"context"
	"syscall/js"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	"capnproto.org/go/capnp/v3/rpc/transport"
	"zenhack.net/go/tea"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/util/orerr"
	wscapnpjs "zenhack.net/go/websocket-capnp/js"
)

func getCapnpApi(ctx context.Context) (*rpc.Conn, external.ExternalApi) {
	// Derive the websocket url from window.location:
	location := js.Global().Get("window").Get("location")
	url := "ws"
	if location.Get("protocol").String() == "https:" {
		url += "s"
	}
	url += "://" + location.Get("host").String() + "/_capnp-api"

	codec := wscapnpjs.New(url, []string{"capnp-rpc"})
	trans := transport.New(codec)
	conn := rpc.NewConn(trans, nil)
	bs := external.ExternalApi(conn.Bootstrap(ctx))
	return conn, bs
}

// navigateMessage returns a Navigate that communicates a navigation event to the current
// value of window.location.
func navigateMessage() Navigate {
	loc := js.Global().Get("location")
	return Navigate{
		Path:     loc.Get("pathname").String(),
		Fragment: loc.Get("hash").String(),
	}
}

func Main() {
	ctx := context.Background()

	body := vdom.DomNode{
		Value: js.Global().
			Get("document").
			Call("getElementsByTagName", "body").
			Index(0),
	}
	apiPromise, apiResolver := capnp.NewLocalPromise[external.ExternalApi]()
	model := initModel(apiPromise)
	cmd := navigateMessage().Update(&model)
	app := tea.NewApp(model)
	if cmd != nil {
		go cmd(ctx, app.SendMessage)
	}
	js.Global().Call("addEventListener", "hashchange",
		js.FuncOf(func(this js.Value, args []js.Value) any {
			app.SendMessage(navigateMessage())
			return nil
		}))
	// Powerbox requests (M4-04c): app iframes report a request with
	// postMessage, because the shell and the app are different origins. The
	// event is forwarded raw; the model validates event.origin against the
	// grain iframes it knows (powerbox.PowerboxMessageEvent).
	js.Global().Call("addEventListener", "message", powerboxMessageListener(app.SendMessage))
	// Open grain tabs are persisted in localStorage (M8-03): saved whenever
	// the set/focus/path changes, and flushed once more on pagehide.
	installTabStatePersistence()
	go app.Run(ctx, body)

	// Install the Escape/Tab keyboard handlers for the shell's modals
	// (M7-03b R1/R2).
	installA11yKeyHandler(app.SendMessage)

	conn, api := getCapnpApi(ctx)
	defer api.Release()
	defer func() { _ = conn.Close() }()
	apiResolver.Fulfill(api.AddRef())

	// Powerbox offers (M4-04b): subscribe first, then fetch what was registered
	// while no shell was listening. The sink must outlive this function --
	// the server pushes to it for the life of the connection -- so it is not
	// released here.
	sink := external.ServerEvents_ServerToClient(eventSink{send: app.SendMessage})
	if err := subscribeEvents(ctx, api, sink); err != nil {
		app.SendMessage(NewError{Err: err})
	}
	loadPendingOffers(ctx, api, app.SendMessage)

	sessionsFut, rel := api.GetSessions(ctx, nil)
	defer rel()
	viewsFut, rel := sessionsFut.Visitor().Views(ctx, nil)
	defer rel()

	// FIXME(M6-06 accepted risk, doc/hardening.md): we're blocking on viewsFut for now due to what
	// seems like a go-capnp bug. Figure out what's going on
	// there and then drop this for improved latency.
	viewsRes, err := viewsFut.Struct()
	if err != nil {
		app.SendMessage(NewError{Err: err})
	} else {
		// Retain the keyring so mutating actions (e.g. rename) can
		// resync the grain list. The app processes messages in order,
		// so ResyncGrains observes the capability SetViews stored.
		app.SendMessage(SetViews{Views: viewsRes.Views().AddRef()})
	}

	// The trash list is a separate keyring so that trashing or restoring a
	// grain refreshes both lists from the server. Both Set messages must be
	// processed before ResyncGrains reads the two capabilities.
	trashedFut, trashedRel := sessionsFut.Visitor().TrashedViews(ctx, nil)
	defer trashedRel()
	trashedRes, err := trashedFut.Struct()
	if err != nil {
		app.SendMessage(NewError{Err: err})
	} else {
		app.SendMessage(SetTrashedViews{Views: trashedRes.Views().AddRef()})
	}
	app.SendMessage(ResyncGrains{})

	res, err := sessionsFut.Struct()
	if err != nil {
		app.SendMessage(LoginSessionResult{Result: orerr.New(Sessions{}, err)})
	} else {
		sessions := Sessions{}
		if capnp.Client(res.Visitor()).IsValid() {
			sessions.Visitor = res.Visitor().AddRef()
		}
		// A visitor has no user session at all; do not AddRef a null client.
		if capnp.Client(res.User()).IsValid() {
			sessions.User = res.User().AddRef()
		}
		// Only an admin is handed an AdminSession; do not AddRef a null
		// client.
		if capnp.Client(res.Admin()).IsValid() {
			sessions.Admin = res.Admin().AddRef()
		}
		sessions.IsAdmin = res.IsAdmin()
		sessions.IsAnonymous = res.IsAnonymous()
		if v, err := res.DemoBannerText(); err == nil {
			sessions.DemoBannerText = v
		}
		if v, err := res.DemoResetInterval(); err == nil {
			sessions.DemoResetInterval = v
		}
		sessions.Offline = res.OfflineMode()
		if v, err := res.Locale(); err == nil {
			sessions.Locale = v
		}
		app.SendMessage(LoginSessionResult{
			Result: orerr.New(sessions, nil),
		})
	}
	<-ctx.Done()
}
