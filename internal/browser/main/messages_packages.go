package browsermain

// This file contains message types and Update handlers for messages_packages.go.
// A Msg type and its Update method live together in one domain file; message.go keeps the core wiring.

import (
	"context"
	"errors"
	"syscall/js"

	"zenhack.net/go/jsapi/streams"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/pkg/exp/util/bytestream"
)

type UpsertPackage struct {
	ID  types.ID[external.Package]
	Pkg external.Package
}

type RemovePackage struct {
	ID types.ID[external.Package]
}

type ClearPackages struct{}

// ReloadPackages asks the server for the package list again, e.g. after a
// Market install, so the Apps page and app cards see the new package.
type ReloadPackages struct{}

// EditAppAction selects the manifest action used by the app's create button.
// Key is an appinfo.App.Key (an appId, or a package id for a legacy app).
type EditAppAction struct {
	Key   string
	Index int
}

// UninstallPackage asks the server to remove an installed app. The server
// refuses while any grain still uses it (and for a global package unless the
// caller is an admin); PackageUninstallFailed carries that reason back so the
// app list can show it inline.
type UninstallPackage struct {
	ID types.ID[external.Package]
}

// PackageUninstalled records a successful uninstall: the package is dropped
// from the app list and its controller reference released.
type PackageUninstalled struct {
	ID types.ID[external.Package]
}

// PackageUninstallFailed records a refused uninstall. Reason is user-facing
// text (the grain count, a permission explanation), not an RPC failure.
type PackageUninstallFailed struct {
	ID     types.ID[external.Package]
	Reason string
}

// The user has selected an spk file to upload & install
type NewAppPkgFile struct {
	Name   string
	Size   int
	Reader streams.ReadableStreamDefaultReader
}

// The admin-only "Install for everyone" checkbox changed. The file input
// starts the install on selection, so the flag must be set before choosing
// the file.
type EditInstallGlobal struct {
	Global bool
}

func (msg UpsertPackage) Update(m *Model) Cmd {
	m.Packages[msg.ID].Controller().Release()
	m.Packages[msg.ID] = msg.Pkg
	refreshApps(m)
	return nil
}

func (msg RemovePackage) Update(m *Model) Cmd {
	// TODO(perf): release the whole message?
	m.Packages[msg.ID].Controller().Release()
	delete(m.Packages, msg.ID)
	delete(m.PackageErrors, msg.ID)
	refreshApps(m)
	return nil
}

func (ClearPackages) Update(m *Model) Cmd {
	m.Packages = make(map[types.ID[external.Package]]external.Package)
	// A full list refresh means the refusal texts no longer describe the
	// list the user is looking at.
	m.PackageErrors = make(map[types.ID[external.Package]]string)
	refreshApps(m)
	return nil
}

// EditAppAction only changes local UI state; no RPC is involved.
func (msg EditAppAction) Update(m *Model) Cmd {
	m.AppAction[msg.Key] = msg.Index
	return nil
}

func (msg UninstallPackage) Update(m *Model) Cmd {
	l10n := m.L10N
	res, ok := m.LoginSessions.Get()
	if !ok {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.no_login_uninstall"))})
		}
	}
	login, err := res.Get()
	if err != nil {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: err})
		}
	}
	if !login.HasUser() {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.visitor_role"))})
		}
	}
	user := login.User.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.UninstallPackage(ctx,
			func(p external.UserSession_uninstallPackage_Params) error {
				return p.SetId(string(id))
			})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		if !res.Ok() {
			reason, err := res.Reason()
			if err != nil {
				reason = err.Error()
			}
			sendMsg(PackageUninstallFailed{ID: id, Reason: reason})
			return
		}
		sendMsg(PackageUninstalled{ID: id})
	}
}

// PackageUninstalled drops the app from the list and clears any refusal text
// left over from an earlier attempt. Releasing the controller only drops this
// client's reference; the server has already deleted the package.
func (msg PackageUninstalled) Update(m *Model) Cmd {
	if pkg, ok := m.Packages[msg.ID]; ok {
		pkg.Controller().Release()
		delete(m.Packages, msg.ID)
	}
	delete(m.PackageErrors, msg.ID)
	refreshApps(m)
	return nil
}

func (msg PackageUninstallFailed) Update(m *Model) Cmd {
	if m.PackageErrors == nil {
		m.PackageErrors = make(map[types.ID[external.Package]]string)
	}
	m.PackageErrors[msg.ID] = msg.Reason
	return nil
}

// ReloadPackages re-runs the package listing for the current login session.
func (msg ReloadPackages) Update(m *Model) Cmd {
	return listPackagesCommand(m)
}

// listPackagesCommand returns a command that starts a ListPackages push for
// the current login session, or nil when there is no user session to ask.
func listPackagesCommand(m *Model) Cmd {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	login, err := res.Get()
	if err != nil || !login.HasUser() {
		return nil
	}
	user := login.User.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		pusher := collection.Pusher_ServerToClient(pusher[types.ID[external.Package], external.Package]{
			sendMsg: sendMsg,
			hooks:   pkgPusher{},
		})
		ret, rel := user.ListPackages(context.Background(), func(p external.UserSession_listPackages_Params) error {
			p.SetInto(pusher)
			return nil
		})
		defer rel()
		_, err := ret.Struct()
		if err != nil {
			println("listPackages(): " + err.Error())
		}
	}
}

func (msg EditInstallGlobal) Update(m *Model) Cmd {
	m.InstallGlobal = msg.Global
	return nil
}

func (msg NewAppPkgFile) Update(m *Model) Cmd {
	l10n := m.L10N
	res, ok := m.LoginSessions.Get()
	if !ok {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.no_login_install"))})
		}
	}
	login, err := res.Get()
	if err != nil {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: err})
		}
	}
	if !login.HasUser() {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.visitor_role"))})
		}
	}
	userSess := login.User.AddRef()
	global := m.InstallGlobal && m.IsAdmin()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer userSess.Release()
		c := js.Global().Get("console")
		c.Call("log", msg.Name, msg.Size, msg.Reader.Value)
		ipFut, rel := userSess.InstallPackage(ctx,
			func(p external.UserSession_installPackage_Params) error {
				p.SetGlobal(global)
				return nil
			})
		defer rel()

		// FIXME(M6-06 accepted risk, doc/hardening.md): See issue #11; probably a capnp bug but
		// blocking here gets rid of a spurrious unimplemented
		// exception.
		ipRes, err := ipFut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}

		stream := ipRes.Stream()
		pkgFut, rel := stream.GetPackage(ctx, nil)
		defer rel()
		wc := bytestream.ToWriteCloser(ctx, util.ByteStream(stream))
		_, err = msg.Reader.WriteTo(wc)
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		err = wc.Close()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		pkgRes, err := pkgFut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		pkgId, err := pkgRes.Id()
		if err != nil {
			sendMsg(NewError{Err: err})
		}
		pkg, err := pkgRes.Package()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		pkg, err = cloneStruct(pkg)
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(UpsertPackage{
			ID:  types.ID[external.Package](pkgId),
			Pkg: pkg,
		})

	}
}
