package websession

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	utilcp "zenhack.net/go/tempest/capnp/util"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/pkg/exp/util/handle"
	"zenhack.net/go/util"
)

func TestGetBody(t *testing.T) {
	t.Parallel()

	expected := "Expected Body"

	cases := []testWebSessionImpl{
		{
			expectedBody:   expected,
			stream:         false,
			callExpectSize: false,
		},
		{
			expectedBody:   expected,
			stream:         true,
			callExpectSize: true,
		},
		{
			expectedBody:   expected,
			stream:         true,
			callExpectSize: false,
		},
	}

	for _, c := range cases {
		t.Run(fmt.Sprintf("TestGetBody stream=%v callExpectSize=%v", c.stream, c.callExpectSize),
			func(t *testing.T) {
				t.Parallel()

				rec := doRequest(c, httptest.NewRequest("GET", "/expected-body", nil))

				assert.Equal(t, http.StatusOK, rec.Code)
				assert.Equal(t, expected, rec.Body.String())
				// Non-streamed responses always get a Content-Length;
				// streamed responses only get one if the app supplied it.
				if !c.stream || c.callExpectSize {
					assert.Equal(t,
						strconv.Itoa(len(expected)),
						rec.Result().Header.Get("Content-Length"),
					)
				} else {
					assert.Equal(t, "", rec.Result().Header.Get("Content-Length"))
				}
			})
	}

}

func TestGetPath(t *testing.T) {
	t.Parallel()
	expected := "path-body/example"

	rec := doRequest(
		testWebSessionImpl{},
		httptest.NewRequest("GET", "/"+expected, nil),
	)
	assert.Equal(t, expected, rec.Body.String())
}

// TestClientCannotSpoofIdentityHeaders is the regression test for M4-01 R6.
// sandstorm-http-bridge derives X-Sandstorm-User-Id, -Username, -Permissions
// and friends from UserInfo, so a browser must never be able to inject them
// through WebSession.Context.additionalHeaders. Only x-sandstorm-app-* is
// whitelisted (web-session.capnp Context.headerWhitelist); identity headers
// are not. The control header proves the filter is not simply dropping
// everything.
func TestClientCannotSpoofIdentityHeaders(t *testing.T) {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	wsCtx, err := websession.NewRootContext(seg)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("GET", "/", nil)
	for _, name := range []string{
		"X-Sandstorm-User-Id",
		"X-Sandstorm-Username",
		"X-Sandstorm-Permissions",
		"X-Sandstorm-Tab-Id",
		"X-Sandstorm-User-Picture",
		"X-Sandstorm-User-Pronouns",
		"X-Sandstorm-Session-Id",
	} {
		req.Header.Set(name, "attacker")
	}
	req.Header.Set("X-Sandstorm-App-Custom", "kept")

	if err := placeContext(wsCtx, req, utilcp.ByteStream{}); err != nil {
		t.Fatal(err)
	}

	headers, err := wsCtx.AdditionalHeaders()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string, headers.Len())
	for i := 0; i < headers.Len(); i++ {
		h := headers.At(i)
		name, err := h.Key()
		if err != nil {
			t.Fatal(err)
		}
		v, err := h.Value()
		if err != nil {
			t.Fatal(err)
		}
		got[name.Text()] = v.Text()
	}

	for name := range got {
		if strings.HasPrefix(name, "X-Sandstorm-") &&
			!strings.HasPrefix(name, "X-Sandstorm-App-") {
			t.Errorf("identity header %q reached the app: %v", name, got)
		}
	}
	if got["X-Sandstorm-App-Custom"] != "kept" {
		t.Errorf("the app-header escape hatch was dropped: %v", got)
	}
}

func doRequest(t testWebSessionImpl, req *http.Request) *httptest.ResponseRecorder {
	return doRequestWithServer(t, req)
}

func doRequestWithServer(t websession.WebSession_Server, req *http.Request) *httptest.ResponseRecorder {
	client := websession.WebSession_ServerToClient(t)
	defer client.Release()
	h := Handler{Session: client}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type testWebSessionImpl struct {
	expectedBody string

	stream         bool
	callExpectSize bool
}

func (t testWebSessionImpl) Get(ctx context.Context, p websession.WebSession_get) error {
	args := p.Args()
	path, err := args.Path()
	util.Chkfatal(err)
	wsCtx, err := args.Context()
	util.Chkfatal(err)
	response, err := p.AllocResults()
	util.Chkfatal(err)

	var actualBody string
	switch {
	case path == "expected-body":
		actualBody = t.expectedBody
	case strings.HasPrefix(path, "path-body/"):
		actualBody = path
	default:
		panic("Unexpected path: " + path)
	}

	response.SetContent()
	content := response.Content()
	content.SetStatusCode(websession.SuccessCode_ok)
	_ = content.SetMimeType("text/plain")

	body := content.Body()
	if t.stream {
		ctx, hndl := handle.WithCancel(context.Background())
		_ = body.SetStream(hndl)
		responseStream := wsCtx.ResponseStream().AddRef()
		go func() {
			if t.callExpectSize {
				_, rel := responseStream.ExpectSize(ctx, func(p utilcp.ByteStream_expectSize_Params) error {
					p.SetSize(uint64(len(actualBody)))
					return nil
				})
				defer rel()
			}
			// error doesn't matter, since if it's there it will interrupt the call to
			// Done() as well.
			_ = responseStream.Write(ctx, func(p utilcp.ByteStream_write_Params) error {
				return p.SetData([]byte(actualBody))
			})
			_, rel := responseStream.Done(ctx, nil)
			defer rel()
		}()
	} else {
		_ = body.SetBytes([]byte(actualBody))
	}
	return nil
}

// TODO: implement these
func (testWebSessionImpl) Post(context.Context, websession.WebSession_post) error {
	return errUnimplemented
}
func (testWebSessionImpl) Delete(context.Context, websession.WebSession_delete) error {
	return errUnimplemented
}
func (testWebSessionImpl) Put(context.Context, websession.WebSession_put) error {
	return errUnimplemented
}
func (testWebSessionImpl) Patch(context.Context, websession.WebSession_patch) error {
	return errUnimplemented
}
func (testWebSessionImpl) PostStreaming(context.Context, websession.WebSession_postStreaming) error {
	return errUnimplemented
}
func (testWebSessionImpl) PutStreaming(context.Context, websession.WebSession_putStreaming) error {
	return errUnimplemented
}
func (testWebSessionImpl) OpenWebSocket(context.Context, websession.WebSession_openWebSocket) error {
	return errUnimplemented
}
func (testWebSessionImpl) Propfind(context.Context, websession.WebSession_propfind) error {
	return errUnimplemented
}
func (testWebSessionImpl) Proppatch(context.Context, websession.WebSession_proppatch) error {
	return errUnimplemented
}
func (testWebSessionImpl) Mkcol(context.Context, websession.WebSession_mkcol) error {
	return errUnimplemented
}
func (testWebSessionImpl) Copy(context.Context, websession.WebSession_copy) error {
	return errUnimplemented
}
func (testWebSessionImpl) Move(context.Context, websession.WebSession_move) error {
	return errUnimplemented
}
func (testWebSessionImpl) Lock(context.Context, websession.WebSession_lock) error {
	return errUnimplemented
}
func (testWebSessionImpl) Unlock(context.Context, websession.WebSession_unlock) error {
	return errUnimplemented
}
func (testWebSessionImpl) Acl(context.Context, websession.WebSession_acl) error {
	return errUnimplemented
}
func (testWebSessionImpl) Report(context.Context, websession.WebSession_report) error {
	return errUnimplemented
}
func (testWebSessionImpl) Options(context.Context, websession.WebSession_options) error {
	return errUnimplemented
}

var errUnimplemented = errors.New("Unimplemented")

// fakeDAVSession records the arguments of the WebDAV methods M4-08 routes and
// answers with a canned Response. Everything else stays unimplemented.
type fakeDAVSession struct {
	testWebSessionImpl

	lockXML     string
	lockShallow bool
	unlockToken string
	aclXML      string

	// options is what the app declares it supports.
	options davOptions

	// lockTokenHeader, when non-empty, is returned as a Lock-Token response
	// header on LOCK, the way a real WebDAV server hands a token to the client.
	lockTokenHeader string
}

type davOptions struct {
	class1, class2, class3 bool
	extensions             []string
}

func (f *fakeDAVSession) Lock(ctx context.Context, p websession.WebSession_lock) error {
	args := p.Args()
	xml, err := args.XmlContent()
	util.Chkfatal(err)
	f.lockXML = xml
	f.lockShallow = args.Shallow()
	return f.replyEmptyContent(p.AllocResults)
}

func (f *fakeDAVSession) Unlock(ctx context.Context, p websession.WebSession_unlock) error {
	args := p.Args()
	token, err := args.LockToken()
	util.Chkfatal(err)
	f.unlockToken = token
	return f.replyEmptyContent(p.AllocResults)
}

func (f *fakeDAVSession) Acl(ctx context.Context, p websession.WebSession_acl) error {
	args := p.Args()
	xml, err := args.XmlContent()
	util.Chkfatal(err)
	f.aclXML = xml
	return f.replyEmptyContent(p.AllocResults)
}

func (f *fakeDAVSession) Options(ctx context.Context, p websession.WebSession_options) error {
	res, err := p.AllocResults()
	util.Chkfatal(err)
	res.SetDavClass1(f.options.class1)
	res.SetDavClass2(f.options.class2)
	res.SetDavClass3(f.options.class3)
	exts, err := res.NewDavExtensions(int32(len(f.options.extensions)))
	util.Chkfatal(err)
	for i, e := range f.options.extensions {
		_ = exts.Set(i, e)
	}
	return nil
}

// replyEmptyContent answers with 200 and an empty body, plus the Lock-Token
// header when the test asked for one.
func (f *fakeDAVSession) replyEmptyContent(
	alloc func() (websession.Response, error),
) error {
	res, err := alloc()
	util.Chkfatal(err)
	res.SetContent()
	content := res.Content()
	content.SetStatusCode(websession.SuccessCode_ok)
	_ = content.Body().SetBytes([]byte{})
	if f.lockTokenHeader != "" {
		headers, err := res.NewAdditionalHeaders(1)
		util.Chkfatal(err)
		h := headers.At(0)
		key, err := capnp.NewText(h.Segment(), "Lock-Token")
		util.Chkfatal(err)
		_ = h.SetKey(key.ToPtr())
		val, err := capnp.NewText(h.Segment(), f.lockTokenHeader)
		util.Chkfatal(err)
		_ = h.SetValue(val.ToPtr())
	}
	return nil
}

// TestLockForwardsBodyAndDepth is M4-08 R1: the XML lockinfo body, and Depth
// mapped onto `shallow` ("infinity" is not shallow).
func TestLockForwardsBodyAndDepth(t *testing.T) {
	t.Parallel()

	cases := []struct {
		depth       string
		wantShallow bool
	}{
		{"infinity", false},
		{"0", true},
		{"", false},
	}
	for _, c := range cases {
		t.Run("depth="+c.depth, func(t *testing.T) {
			body := `<D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope></D:lockinfo>`
			req := httptest.NewRequest("LOCK", "/dir/file.txt", strings.NewReader(body))
			req.Header.Set("Content-Length", strconv.Itoa(len(body)))
			if c.depth != "" {
				req.Header.Set("Depth", c.depth)
			}
			srv := &fakeDAVSession{}
			rec := doRequestWithServer(srv, req)

			assert.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, body, srv.lockXML)
			assert.Equal(t, c.wantShallow, srv.lockShallow)
		})
	}
}

// TestLockTokenHeaderForwarded is M4-08 R1's second half: the token the app
// returns in `additionalHeaders` must survive Response_headerWhitelist, or the
// client can never UNLOCK.
func TestLockTokenHeaderForwarded(t *testing.T) {
	t.Parallel()

	token := "<opaquelocktoken:3f8a1c9e-0000-4000-8000-000000000001>"
	srv := &fakeDAVSession{lockTokenHeader: token}
	req := httptest.NewRequest("LOCK", "/dir/file.txt", strings.NewReader(""))
	req.Header.Set("Content-Length", "0")
	rec := doRequestWithServer(srv, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, token, rec.Result().Header.Get("Lock-Token"))
}

// TestUnlockForwardsLockToken is M4-08 R2: the Lock-Token header reaches
// Session.unlock(). The header value is forwarded verbatim, angle brackets
// included, which is what the reference bridge does and what a WebDAV server's
// own socket would receive.
func TestUnlockForwardsLockToken(t *testing.T) {
	t.Parallel()

	token := "<opaquelocktoken:3f8a1c9e-0000-4000-8000-000000000001>"
	srv := &fakeDAVSession{}
	req := httptest.NewRequest("UNLOCK", "/dir/file.txt", nil)
	req.Header.Set("Lock-Token", token)
	rec := doRequestWithServer(srv, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, token, srv.unlockToken)
}

// TestAclPassThrough is M4-08 R3: the ACL body is forwarded and the app's
// response is returned without interpretation.
func TestAclPassThrough(t *testing.T) {
	t.Parallel()

	body := `<D:acl xmlns:D="DAV:"></D:acl>`
	srv := &fakeDAVSession{}
	req := httptest.NewRequest("ACL", "/dir/file.txt", strings.NewReader(body))
	req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	rec := doRequestWithServer(srv, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, body, srv.aclXML)
}

// TestOptionsAdvertisesDavClasses is M4-08 R4: the DAV header is built from
// what the app declares, and Allow names the methods this handler implements.
func TestOptionsAdvertisesDavClasses(t *testing.T) {
	t.Parallel()

	srv := &fakeDAVSession{options: davOptions{
		class1:     true,
		class2:     true,
		extensions: []string{"extended-mkcol"},
	}}
	rec := doRequestWithServer(srv, httptest.NewRequest("OPTIONS", "/dir/", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	hdr := rec.Result().Header
	assert.Equal(t, "1, 2, extended-mkcol", hdr.Get("DAV"))
	assert.Equal(t, "DAV", hdr.Get("Access-Control-Expose-Headers"))
	assert.Equal(t, "DAV", hdr.Get("MS-Author-Via"))
	for _, method := range []string{"MKCOL", "COPY", "MOVE", "LOCK", "UNLOCK", "ACL", "PROPFIND"} {
		assert.Contains(t, hdr.Get("Allow"), method)
	}
	assert.Contains(t, hdr.Get("Allow"), "OPTIONS")
}

// TestOptionsNoExtensions is M4-08 R4: an app that declares nothing gets no
// invented capabilities -- but still an Allow list.
func TestOptionsNoExtensions(t *testing.T) {
	t.Parallel()

	srv := &fakeDAVSession{options: davOptions{class1: true}}
	rec := doRequestWithServer(srv, httptest.NewRequest("OPTIONS", "/", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "1", rec.Result().Header.Get("DAV"))
	assert.Contains(t, rec.Result().Header.Get("Allow"), "PROPFIND")
}

// TestOptionsUnimplemented: an app that signals options() as unimplemented must
// still get a usable 200, so clients can discover the methods the platform
// routes (the reference bridge does the same).
func TestOptionsUnimplemented(t *testing.T) {
	t.Parallel()

	rec := doRequestWithServer(&noOptionsSession{}, httptest.NewRequest("OPTIONS", "/", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "", rec.Result().Header.Get("DAV"))
	assert.Contains(t, rec.Result().Header.Get("Allow"), "LOCK")
}

// noOptionsSession answers options() with the capnp "unimplemented" exception,
// the signal a WebSession without OPTIONS support sends.
type noOptionsSession struct {
	testWebSessionImpl
}

func (noOptionsSession) Options(context.Context, websession.WebSession_options) error {
	return capnp.Unimplemented("options not implemented by this app")
}

// TestBadDepthRejected is M4-08 R7: only 0, 1 and infinity are valid.
func TestBadDepthRejected(t *testing.T) {
	t.Parallel()

	srv := &fakeDAVSession{}
	req := httptest.NewRequest("LOCK", "/dir/file.txt", nil)
	req.Header.Set("Depth", "2")
	rec := doRequestWithServer(srv, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "", srv.lockXML)
}

// TestOversizeLockBodyRejected is M4-08 R6: a body over the non-streaming limit
// is refused with 413, not read into memory.
func TestOversizeLockBodyRejected(t *testing.T) {
	t.Parallel()

	srv := &fakeDAVSession{}
	req := httptest.NewRequest("LOCK", "/dir/file.txt", strings.NewReader("x"))
	req.Header.Set("Content-Length", strconv.Itoa(maxNonStreamingBodySize+1))
	rec := doRequestWithServer(srv, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Equal(t, "", srv.lockXML)
}

// TestReadNonStreamingBodyWithoutContentLengthCaps covers the M6-06 triage:
// a body with no Content-Length over the cap is rejected, not
// silently truncated, and one exactly at the cap is accepted.
func TestReadNonStreamingBodyWithoutContentLengthCaps(t *testing.T) {
	t.Parallel()

	atCap := httptest.NewRequest("POST", "/", bytes.NewReader(make([]byte, maxNonStreamingBodySize)))
	atCap.Header.Del("Content-Length")
	body, err := readNonStreamingBody(httptest.NewRecorder(), atCap)
	assert.Nil(t, err)
	assert.Len(t, body, maxNonStreamingBodySize)

	over := httptest.NewRequest("POST", "/", bytes.NewReader(make([]byte, maxNonStreamingBodySize+1)))
	over.Header.Del("Content-Length")
	_, err = readNonStreamingBody(httptest.NewRecorder(), over)
	assert.NotNil(t, err)
	if err != nil {
		assert.True(t, errors.Is(err, errBodyTooLarge),
			"error should wrap errBodyTooLarge so callers answer 413; got %v", err)
	}
}

// TestETagValueValidation covers the M6-06 triage: an ETag value with
// a quote or control character would produce an invalid header and is
// refused; normal opaque-tag characters (including a complete weak tag)
// still round-trip.
func TestETagValueValidation(t *testing.T) {
	t.Parallel()

	newETag := func(value string, weak bool) websession.ETag {
		_, seg := capnp.NewSingleSegmentMessage(nil)
		etag, err := websession.NewRootETag(seg)
		if err != nil {
			t.Fatal(err)
		}
		if err := etag.SetValue(value); err != nil {
			t.Fatal(err)
		}
		etag.SetWeak(weak)
		return etag
	}

	for _, bad := range []string{"a\"b", "line\nbreak", "cr\r", "nul\x00", "space in tag", "del\x7f"} {
		if _, err := eTagStr(newETag(bad, false)); err == nil {
			t.Errorf("eTagStr(%q) succeeded, want an error", bad)
		}
	}
	got, err := eTagStr(newETag("abc-123.45_6~7\x80", false))
	assert.Nil(t, err)
	assert.Equal(t, "\"abc-123.45_6~7\x80\"", got)
	got, err = eTagStr(newETag("weak-tag", true))
	assert.Nil(t, err)
	assert.Equal(t, "W/\"weak-tag\"", got)
}
