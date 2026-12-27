package servermain

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// PowerboxApi provider-side ApiSession (M17-12).
//
// A manifest PowerboxApi exports an HTTP API from a grain to other apps. In
// this step the dispatch is provider-side only: the server wraps the provider
// grain's WebSession in an in-process ApiSession capability and registers it as
// a request token for the requesting grain. Every forwarded call recomputes
// the user's live permissions, intersects them with the manifest
// PowerboxApi.permissions (sized to the app's current permission list) and
// refuses the call while releasing the capability if the intersection loses a
// permission. The consumer-side HTTP exposure (routing an app's outbound HTTP
// requests to an ApiSession) is M17-19's.

type apiSessionImpl struct {
	server    *server
	ws        websession.WebSession
	accountID types.AccountID
	grainID   types.GrainID

	apiName        string
	manifestPerms  []bool
	permissionName []string

	revoked  atomic.Bool
	mu       sync.Mutex
	released bool

	// savedNonce is the stable platform object id nonce for this capability
	// once an app saves it with SandstormApi.save (M17-19), guarded by mu.
	savedNonce string
}

// platformNonce returns the stable id used when an app saves this capability
// through SandstormApi.save (M17-19). Repeated saves reuse it so the
// sturdyRefs row dedupes like an app object.
func (a *apiSessionImpl) platformNonce() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.savedNonce == "" {
		a.savedNonce = tokenutil.Gen128Base64()
	}
	return a.savedNonce
}

// revoke releases the underlying WebSession exactly once and marks the wrapper
// unusable: every later call is refused with PermissionDenied.
func (a *apiSessionImpl) revoke() {
	a.revoked.Store(true)
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.released {
		a.released = true
		if a.ws.IsValid() {
			a.ws.Release()
		}
	}
}

// headers recomputes the permissions for one forwarded call and returns the
// X-Sandstorm-Api / X-Sandstorm-Permissions headers to inject.
func (a *apiSessionImpl) headers(ctx context.Context) ([][2]string, error) {
	if a.revoked.Load() {
		return nil, exc.New(exc.Failed, "ApiSession", "this permission has been revoked")
	}
	if a.server == nil {
		return nil, exc.New(exc.Failed, "ApiSession", "no server to check permissions against")
	}
	tx, err := a.server.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	n := len(a.permissionName)
	if len(a.manifestPerms) > n {
		n = len(a.manifestPerms)
	}
	live, permErr := resolvePermissions(tx, a.accountID, a.grainID, n)
	tx.Rollback()
	if errors.Is(permErr, ErrNoAccess) {
		a.revoke()
		return nil, exc.New(exc.Failed, "ApiSession", "you no longer have access to this grain")
	}
	if permErr != nil {
		return nil, permErr
	}

	granted := make([]bool, n)
	names := make([]string, 0, len(a.permissionName))
	for i := 0; i < n; i++ {
		isLive := i < len(live) && live[i]
		if len(a.manifestPerms) > 0 {
			wanted := i < len(a.manifestPerms) && a.manifestPerms[i]
			if wanted && !isLive {
				a.revoke()
				return nil, exc.New(exc.Failed, "ApiSession",
					"you no longer hold a permission this API requires")
			}
			granted[i] = wanted && isLive
		} else {
			granted[i] = isLive
		}
		if granted[i] && i < len(a.permissionName) && a.permissionName[i] != "" {
			names = append(names, a.permissionName[i])
		}
	}
	return [][2]string{
		{"X-Sandstorm-Api", a.apiName},
		{"X-Sandstorm-Permissions", strings.Join(names, ",")},
	}, nil
}

// injectHeaders appends the given headers to a copied WebSession.Context's
// additionalHeaders list.
func injectHeaders(c websession.Context, headers [][2]string) error {
	if len(headers) == 0 {
		return nil
	}
	old, err := c.AdditionalHeaders()
	if err != nil {
		return err
	}
	n := 0
	if old.IsValid() {
		n = old.Len()
	}
	newList, err := c.NewAdditionalHeaders(int32(n + len(headers)))
	if err != nil {
		return err
	}
	for i := 0; i < n; i++ {
		if err := capnp.Struct(newList.At(i)).CopyFrom(capnp.Struct(old.At(i))); err != nil {
			return err
		}
	}
	seg := c.Segment()
	for i, h := range headers {
		key, err := capnp.NewText(seg, h[0])
		if err != nil {
			return err
		}
		value, err := capnp.NewText(seg, h[1])
		if err != nil {
			return err
		}
		kv := newList.At(n + i)
		if err := kv.SetKey(key.ToPtr()); err != nil {
			return err
		}
		if err := kv.SetValue(value.ToPtr()); err != nil {
			return err
		}
	}
	return nil
}

func copyAndInject(
	dst, src capnp.Struct,
	ctxOf func() (websession.Context, error),
	headers [][2]string,
) error {
	if err := dst.CopyFrom(src); err != nil {
		return err
	}
	c, err := ctxOf()
	if err != nil {
		return err
	}
	return injectHeaders(c, headers)
}

func copyResult(out, res capnp.Struct) error {
	return out.CopyFrom(res)
}

var _ websession.WebSession_Server = (*apiSessionImpl)(nil)

func (a *apiSessionImpl) Get(ctx context.Context, p websession.WebSession_get) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Get(ctx, func(q websession.WebSession_get_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Post(ctx context.Context, p websession.WebSession_post) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Post(ctx, func(q websession.WebSession_post_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) OpenWebSocket(ctx context.Context, p websession.WebSession_openWebSocket) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.OpenWebSocket(ctx, func(q websession.WebSession_openWebSocket_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Put(ctx context.Context, p websession.WebSession_put) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Put(ctx, func(q websession.WebSession_put_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Delete(ctx context.Context, p websession.WebSession_delete) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Delete(ctx, func(q websession.WebSession_delete_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) PostStreaming(ctx context.Context, p websession.WebSession_postStreaming) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.PostStreaming(ctx, func(q websession.WebSession_postStreaming_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) PutStreaming(ctx context.Context, p websession.WebSession_putStreaming) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.PutStreaming(ctx, func(q websession.WebSession_putStreaming_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Propfind(ctx context.Context, p websession.WebSession_propfind) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Propfind(ctx, func(q websession.WebSession_propfind_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Proppatch(ctx context.Context, p websession.WebSession_proppatch) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Proppatch(ctx, func(q websession.WebSession_proppatch_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Mkcol(ctx context.Context, p websession.WebSession_mkcol) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Mkcol(ctx, func(q websession.WebSession_mkcol_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Copy(ctx context.Context, p websession.WebSession_copy) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Copy(ctx, func(q websession.WebSession_copy_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Move(ctx context.Context, p websession.WebSession_move) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Move(ctx, func(q websession.WebSession_move_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Lock(ctx context.Context, p websession.WebSession_lock) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Lock(ctx, func(q websession.WebSession_lock_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Unlock(ctx context.Context, p websession.WebSession_unlock) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Unlock(ctx, func(q websession.WebSession_unlock_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Acl(ctx context.Context, p websession.WebSession_acl) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Acl(ctx, func(q websession.WebSession_acl_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Report(ctx context.Context, p websession.WebSession_report) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Report(ctx, func(q websession.WebSession_report_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Options(ctx context.Context, p websession.WebSession_options) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Options(ctx, func(q websession.WebSession_options_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

func (a *apiSessionImpl) Patch(ctx context.Context, p websession.WebSession_patch) error {
	hs, err := a.headers(ctx)
	if err != nil {
		return err
	}
	fut, rel := a.ws.Patch(ctx, func(q websession.WebSession_patch_Params) error {
		return copyAndInject(capnp.Struct(q), capnp.Struct(p.Args()),
			func() (websession.Context, error) { return q.Context() }, hs)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return copyResult(capnp.Struct(out), capnp.Struct(res))
}

// Shutdown releases the wrapped WebSession when the capability's last
// reference drops. It is part of the capnp server lifecycle, not the app's
// SessionContext.
func (a *apiSessionImpl) Shutdown() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.released {
		a.released = true
		if a.ws.IsValid() {
			a.ws.Release()
		}
	}
}
