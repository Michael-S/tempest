package browsermain

import (
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/exn"
)

var _ pusherHooks[types.GrainID, external.UiView] = grainPusher{}

type grainPusher struct {
}

func (gp grainPusher) Upsert(id types.GrainID, view external.UiView) (Msg, error) {
	return exn.Try(func(throw exn.Thrower) Msg {
		grain, err := uiViewToGrain(view)
		throw(err)

		return UpsertGrain{
			ID:    id,
			Grain: grain,
		}
	})
}

func (gp grainPusher) Remove(id types.GrainID) Msg {
	return RemoveGrain{ID: id}
}

func (gp grainPusher) Clear() Msg {
	return ClearGrains{}
}

// trashedGrainPusher is grainPusher for the trash keyring: its messages
// address the TrashedGrains map instead of Grains.
type trashedGrainPusher struct{}

var _ pusherHooks[types.GrainID, external.UiView] = trashedGrainPusher{}

func (trashedGrainPusher) Upsert(id types.GrainID, view external.UiView) (Msg, error) {
	return exn.Try(func(throw exn.Thrower) Msg {
		grain, err := uiViewToGrain(view)
		throw(err)
		return UpsertTrashedGrain{
			ID:    id,
			Grain: grain,
		}
	})
}

func (trashedGrainPusher) Remove(id types.GrainID) Msg {
	return RemoveTrashedGrain{ID: id}
}

func (trashedGrainPusher) Clear() Msg {
	return ClearTrashedGrains{}
}

func uiViewToGrain(view external.UiView) (Grain, error) {
	return exn.Try(func(throw exn.Thrower) Grain {
		title, err := view.Title()
		throw(err)
		sessionToken, err := view.SessionToken()
		throw(err)
		subdomain, err := view.Subdomain()
		throw(err)
		viewInfo, err := view.ViewInfo()
		throw(err)
		permissionDefs, err := viewInfo.Permissions()
		throw(err)

		return Grain{
			Title:            title,
			SessionToken:     sessionToken,
			Subdomain:        subdomain,
			Controller:       view.Controller().AddRef(),
			PermissionCount:  int(permissionDefs.Len()),
			AppVersion:       view.AppVersion(),
			UpdateAvailable:  view.UpdateAvailable(),
			UpdateAppVersion: view.UpdateAppVersion(),
			UpdateUpgradable: view.UpdateUpgradable(),
		}
	})
}
