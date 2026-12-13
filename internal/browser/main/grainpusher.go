package browsermain

import (
	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/powerbox"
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
		modelViewInfo, err := viewInfoToModel(viewInfo)
		throw(err)

		return Grain{
			Title:            title,
			SessionToken:     sessionToken,
			Subdomain:        subdomain,
			Controller:       view.Controller().AddRef(),
			ViewInfo:         modelViewInfo,
			ViewInfoKnown:    view.ViewInfoKnown(),
			AppVersion:       view.AppVersion(),
			UpdateAvailable:  view.UpdateAvailable(),
			UpdateAppVersion: view.UpdateAppVersion(),
			UpdateUpgradable: view.UpdateUpgradable(),
		}
	})
}

// viewInfoToModel copies a capnp ViewInfo into plain Go values. The capnp
// struct points into the message that delivered the UiView, which the keyring
// sync releases as soon as the pusher returns; the share dialog renders the
// copy long after that.
func viewInfoToModel(viewInfo grain.UiView_ViewInfo) (GrainViewInfo, error) {
	return exn.Try(func(throw exn.Thrower) GrainViewInfo {
		ret := GrainViewInfo{}

		perms, err := viewInfo.Permissions()
		throw(err)
		ret.Permissions = make([]GrainPermission, perms.Len())
		for i := 0; i < perms.Len(); i++ {
			def := perms.At(i)
			perm := GrainPermission{Obsolete: def.Obsolete()}
			perm.Name, err = def.Name()
			throw(err)
			perm.Title, err = localizedText(def.Title())
			throw(err)
			perm.Description, err = localizedText(def.Description())
			throw(err)
			ret.Permissions[i] = perm
		}

		roles, err := viewInfo.Roles()
		throw(err)
		ret.Roles = make([]GrainRole, roles.Len())
		for i := 0; i < roles.Len(); i++ {
			def := roles.At(i)
			role := GrainRole{
				Obsolete: def.Obsolete(),
				Default:  def.Default(),
			}
			role.Title, err = localizedText(def.Title())
			throw(err)
			role.VerbPhrase, err = localizedText(def.VerbPhrase())
			throw(err)
			role.Description, err = localizedText(def.Description())
			throw(err)
			permList, err := def.Permissions()
			throw(err)
			role.Permissions = make([]bool, permList.Len())
			for j := range role.Permissions {
				role.Permissions[j] = permList.At(j)
			}
			ret.Roles[i] = role
		}

		matchRequests, err := viewInfo.MatchRequests()
		throw(err)
		ret.MatchRequests = make([][]byte, 0, matchRequests.Len())
		for i := 0; i < matchRequests.Len(); i++ {
			data, err := powerbox.EncodeDescriptor(matchRequests.At(i))
			throw(err)
			if data != nil {
				ret.MatchRequests = append(ret.MatchRequests, data)
			}
		}

		return ret
	})
}

// localizedText unwraps a generated accessor that returns (LocalizedText,
// error) and resolves it to the app's default text.
func localizedText(text utilcp.LocalizedText, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return defaultText(text)
}

// defaultText returns the app-provided default text of a localized string.
// A null LocalizedText is an empty string, not an error.
func defaultText(text utilcp.LocalizedText) (string, error) {
	if !capnp.Struct(text).IsValid() {
		return "", nil
	}
	return text.DefaultText()
}
