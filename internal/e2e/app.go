package e2e

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// The e2e harness runs an in-process test double for the sandboxed app
// (M7-01a). It implements the same grain.MainView / WebSession boundary the
// real grain agent serves, and mimics sandstorm-http-bridge's X-Sandstorm-*
// headers from the UserInfo the server passes to newSession. The real
// sandbox, grain agent and bridge stay covered by the TEMPEST_PRIVILEGED_TESTS
// suite; what this double preserves is the platform side of the journey:
// real package install, real HTTP routing and sessions, real capnp shell API,
// real database and data directories.

var errFakeAppUnimplemented = errors.New("fake app: unimplemented")

type fakeAppMainView struct {
	h           *Harness
	grainID     types.GrainID
	instancePID int
}

func (a *fakeAppMainView) Restore(context.Context, grain.MainView_restore) error {
	return errFakeAppUnimplemented
}

func (a *fakeAppMainView) Drop(context.Context, grain.MainView_drop) error {
	return nil
}

func (a *fakeAppMainView) GetViewInfo(_ context.Context, p grain.UiView_getViewInfo) error {
	viewInfo, err := p.AllocResults()
	if err != nil {
		return err
	}
	perms, err := viewInfo.NewPermissions(1)
	if err != nil {
		return err
	}
	if err := perms.At(0).SetName("editor"); err != nil {
		return err
	}
	title, err := viewInfo.NewAppTitle()
	if err != nil {
		return err
	}
	return title.SetDefaultText("Example App")
}

func (a *fakeAppMainView) NewSession(_ context.Context, p grain.UiView_newSession) error {
	userInfo, err := p.Args().UserInfo()
	if err != nil {
		return err
	}
	tabID, err := p.Args().TabId()
	if err != nil {
		return err
	}
	headers, err := bridgeHeaders(userInfo, string(tabID))
	if err != nil {
		return err
	}
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	ws := &fakeWebSession{
		headers:     headers,
		sandboxDir:  filepath.Join(a.h.grainsDir, string(a.grainID), "sandbox"),
		h:           a.h,
		grainID:     a.grainID,
		instancePID: a.instancePID,
	}
	return results.SetSession(grain.UiSession(
		websession.WebSession_ServerToClient(ws),
	))
}

func (a *fakeAppMainView) NewRequestSession(context.Context, grain.UiView_newRequestSession) error {
	return errFakeAppUnimplemented
}

func (a *fakeAppMainView) NewOfferSession(context.Context, grain.UiView_newOfferSession) error {
	return errFakeAppUnimplemented
}

// bridgeHeaders reproduces the identity headers sandstorm-http-bridge derives
// from UserInfo (src/sandstorm/sandstorm-http-bridge.c++ makeHeaders and
// addCommonHeaders). The app's /whoami endpoint returns exactly these.
func bridgeHeaders(userInfo identity.UserInfo, tabID string) (map[string]string, error) {
	headers := map[string]string{
		"X-Sandstorm-Tab-Id":       tabID,
		"X-Sandstorm-Session-Type": "normal",
	}
	if dn, err := userInfo.DisplayName(); err == nil {
		if text, err := dn.DefaultText(); err == nil {
			headers["X-Sandstorm-Username"] = text
		}
	}
	if handle, err := userInfo.PreferredHandle(); err == nil && handle != "" {
		headers["X-Sandstorm-Preferred-Handle"] = handle
	}
	if picture, err := userInfo.PictureUrl(); err == nil && picture != "" {
		headers["X-Sandstorm-User-Picture"] = picture
	}
	switch userInfo.Pronouns() {
	case identity.Profile_Pronouns_male:
		headers["X-Sandstorm-User-Pronouns"] = "male"
	case identity.Profile_Pronouns_female:
		headers["X-Sandstorm-User-Pronouns"] = "female"
	case identity.Profile_Pronouns_robot:
		headers["X-Sandstorm-User-Pronouns"] = "robot"
	}
	if id, err := userInfo.IdentityId(); err == nil && len(id) > 0 {
		// textIdentityId in the bridge hex-encodes the first 16 bytes.
		if len(id) > 16 {
			id = id[:16]
		}
		headers["X-Sandstorm-User-Id"] = hex.EncodeToString(id)
	}
	perms, err := userInfo.Permissions()
	if err != nil {
		return nil, err
	}
	// test-app's manifest declares exactly one permission named "editor".
	var granted []string
	for i := 0; i < perms.Len(); i++ {
		if perms.At(i) && i == 0 {
			granted = append(granted, "editor")
		}
	}
	headers["X-Sandstorm-Permissions"] = strings.Join(granted, ",")
	return headers, nil
}

type fakeWebSession struct {
	headers     map[string]string
	sandboxDir  string
	h           *Harness
	grainID     types.GrainID
	instancePID int
}

func setResponseHeader(res websession.Response, key, value string) error {
	headers, err := res.NewAdditionalHeaders(1)
	if err != nil {
		return err
	}
	kv := headers.At(0)
	k, err := capnp.NewText(kv.Segment(), key)
	if err != nil {
		return err
	}
	if err := kv.SetKey(k.ToPtr()); err != nil {
		return err
	}
	v, err := capnp.NewText(kv.Segment(), value)
	if err != nil {
		return err
	}
	return kv.SetValue(v.ToPtr())
}

func writeFakeResponse(
	res websession.Response,
	status websession.SuccessCode,
	mimeType string,
	body []byte,
) {
	res.SetContent()
	content := res.Content()
	content.SetStatusCode(status)
	content.SetMimeType(mimeType)
	content.Body().SetBytes(body)
}

func fakeNotFound(res websession.Response, what string) {
	res.SetClientError()
	ce := res.ClientError()
	ce.SetStatusCode(websession.ClientErrorCode_notFound)
	_ = ce.SetDescriptionHtml(what)
}

// notePath returns the file backing the fake app's /note endpoint.
func (s *fakeWebSession) notePath() string {
	return filepath.Join(s.sandboxDir, "note")
}

func (s *fakeWebSession) Get(_ context.Context, p websession.WebSession_get) error {
	path, err := p.Args().Path()
	if err != nil {
		return err
	}
	path, _, _ = strings.Cut(path, "?")
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	switch path {
	case "":
		writeFakeResponse(res, websession.SuccessCode_ok, "text/plain", []byte("Test!"))
		return setResponseHeader(res, "X-Sandstorm-App-Custom-Header", "some value")
	case "whoami":
		body, err := json.Marshal(s.headers)
		if err != nil {
			return err
		}
		writeFakeResponse(res, websession.SuccessCode_ok, "application/json", body)
		return nil
	case "note":
		data, err := os.ReadFile(s.notePath())
		if os.IsNotExist(err) {
			fakeNotFound(res, "no note yet")
			return nil
		}
		if err != nil {
			return err
		}
		writeFakeResponse(res, websession.SuccessCode_ok, "text/plain", data)
		return nil
	case "pid":
		// The container instance's synthetic pid (M7-01b). It changes
		// whenever the server starts a fresh container for this grain.
		writeFakeResponse(res, websession.SuccessCode_ok, "text/plain",
			[]byte(strconv.Itoa(s.instancePID)))
		return nil
	case "version":
		version, err := s.h.grainAppVersion(s.grainID)
		if err != nil {
			return err
		}
		writeFakeResponse(res, websession.SuccessCode_ok, "text/plain",
			[]byte(strconv.FormatUint(uint64(version), 10)))
		return nil
	default:
		fakeNotFound(res, "no such path: /"+path)
		return nil
	}
}

func (s *fakeWebSession) writeNote(path string, content websession.RequestContent) error {
	path, _, _ = strings.Cut(path, "?")
	if path != "note" {
		return fmt.Errorf("%w: PUT /%s", errFakeAppUnimplemented, path)
	}
	data, err := content.Content()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.sandboxDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.notePath(), append([]byte(nil), data...), 0o600)
}

func (s *fakeWebSession) Put(_ context.Context, p websession.WebSession_put) error {
	path, err := p.Args().Path()
	if err != nil {
		return err
	}
	content, err := p.Args().Content()
	if err != nil {
		return err
	}
	if err := s.writeNote(path, content); err != nil {
		return err
	}
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	writeFakeResponse(res, websession.SuccessCode_ok, "text/plain", []byte("ok"))
	return nil
}

func (s *fakeWebSession) Post(ctx context.Context, p websession.WebSession_post) error {
	path, err := p.Args().Path()
	if err != nil {
		return err
	}
	content, err := p.Args().Content()
	if err != nil {
		return err
	}
	if err := s.writeNote(path, content); err != nil {
		return err
	}
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	writeFakeResponse(res, websession.SuccessCode_ok, "text/plain", []byte("ok"))
	return nil
}

func (fakeWebSession) Delete(context.Context, websession.WebSession_delete) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Patch(context.Context, websession.WebSession_patch) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) PostStreaming(context.Context, websession.WebSession_postStreaming) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) PutStreaming(context.Context, websession.WebSession_putStreaming) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) OpenWebSocket(context.Context, websession.WebSession_openWebSocket) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Propfind(context.Context, websession.WebSession_propfind) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Proppatch(context.Context, websession.WebSession_proppatch) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Mkcol(context.Context, websession.WebSession_mkcol) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Copy(context.Context, websession.WebSession_copy) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Move(context.Context, websession.WebSession_move) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Lock(context.Context, websession.WebSession_lock) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Unlock(context.Context, websession.WebSession_unlock) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Acl(context.Context, websession.WebSession_acl) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Report(context.Context, websession.WebSession_report) error {
	return errFakeAppUnimplemented
}
func (fakeWebSession) Options(context.Context, websession.WebSession_options) error {
	return errFakeAppUnimplemented
}

var _ grain.MainView_Server = (*fakeAppMainView)(nil)
var _ websession.WebSession_Server = (*fakeWebSession)(nil)

// grainAppVersion reads the appVersion of the package the grain currently
// runs, straight from the database the server wrote, so the update journey
// observes the switch without trusting the double.
func (h *Harness) grainAppVersion(grainID types.GrainID) (uint32, error) {
	tx, err := h.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	pkgID, err := tx.GrainPackageID(grainID)
	if err != nil {
		return 0, err
	}
	pkg, _, err := tx.PackageByID(types.ID[database.Package](pkgID))
	if err != nil {
		return 0, err
	}
	return pkg.AppVersion, nil
}
