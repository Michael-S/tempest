package servermain

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// testImage is a deterministic non-uniform image, so a resize has something
// to resample (a solid colour would hide a broken scaler).
func testImage(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 8), G: uint8(y * 8), B: 120, A: 255})
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// grainSessionForTest is a GrainSession for the grain123/alice fixture used
// by getWebSession tests.
func grainSessionForTest(accountID types.AccountID) session.GrainSession {
	return session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid-" + string(accountID)),
		AccountID: string(accountID),
	}
}

// uploadAvatar posts data as the `image` multipart field.
func uploadAvatar(t *testing.T, srv *server, cookie *http.Cookie, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("image", "avatar.png")
	require.NoError(t, err)
	_, err = part.Write(data)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	req := httptest.NewRequest("POST", "http://example.com/account/avatar", &body)
	req.Host = "example.com"
	req.Header.Set("Content-Type", w.FormDataContentType())
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return serveHTTP(t, srv, req)
}

// TestAvatarUploadAndServe: one upload produces both stored sizes, and the
// public route serves them with the headers R3 requires. The uploaded image is
// not square, so the crop is exercised too.
func TestAvatarUploadAndServe(t *testing.T) {
	oldAvatars := avatarsDir
	avatarsDir = t.TempDir()
	t.Cleanup(func() { avatarsDir = oldAvatars })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice",
		identity.Profile_Pronouns_neutral)

	// Nothing uploaded yet.
	assert.Equal(t, http.StatusNotFound,
		withCookie(t, srv, "GET", "/avatar/id_alice/64", nil).Code)

	rec := uploadAvatar(t, srv, cookie, encodePNG(t, testImage(32, 20)))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	for _, tc := range []struct {
		size   string
		pixels int
	}{
		{"64", 64},
		{"256", 256},
	} {
		get := withCookie(t, srv, "GET", "/avatar/id_alice/"+tc.size, nil)
		require.Equal(t, http.StatusOK, get.Code, "size %s: %s", tc.size, get.Body.String())
		assert.Equal(t, "image/png", get.Result().Header.Get("Content-Type"))
		assert.Equal(t, "public, max-age=3600", get.Result().Header.Get("Cache-Control"))
		assert.Equal(t, "nosniff", get.Result().Header.Get("X-Content-Type-Options"))

		img, format, err := image.Decode(bytes.NewReader(get.Body.Bytes()))
		require.NoError(t, err)
		assert.Equal(t, "png", format)
		assert.Equal(t, tc.pixels, img.Bounds().Dx())
		assert.Equal(t, tc.pixels, img.Bounds().Dy())
	}

	// The profile now advertises the avatar.
	get := withCookie(t, srv, "GET", "/account/profile", cookie)
	require.Equal(t, http.StatusOK, get.Code)
	assert.Equal(t, "http://example.com/avatar/id_alice/64",
		decodeProfile(t, get.Body.Bytes()).AvatarURL)
}

// TestAvatarRejectsOversizeAndWrongType covers the upload validation: the
// 1 MiB cap, and formats other than PNG/JPEG/WebP (SVG in particular).
func TestAvatarRejectsOversizeAndWrongType(t *testing.T) {
	oldAvatars := avatarsDir
	avatarsDir = t.TempDir()
	t.Cleanup(func() { avatarsDir = oldAvatars })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice",
		identity.Profile_Pronouns_neutral)

	t.Run("oversize", func(t *testing.T) {
		rec := uploadAvatar(t, srv, cookie, bytes.Repeat([]byte("x"), avatarMaxBytes+1))
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
	})
	t.Run("gif", func(t *testing.T) {
		gif := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
		rec := uploadAvatar(t, srv, cookie, gif)
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "PNG, JPEG or WebP")
	})
	t.Run("svg", func(t *testing.T) {
		svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
		rec := uploadAvatar(t, srv, cookie, svg)
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})
	t.Run("truncated png", func(t *testing.T) {
		full := encodePNG(t, testImage(16, 16))
		rec := uploadAvatar(t, srv, cookie, full[:len(full)/2])
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})
	t.Run("no session", func(t *testing.T) {
		rec := uploadAvatar(t, srv, nil, encodePNG(t, testImage(4, 4)))
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	})
}

// TestAvatarPathTraversal: the account id is one path component and the size
// is an allowlist, so neither can reach outside avatarsDir.
func TestAvatarPathTraversal(t *testing.T) {
	oldAvatars := avatarsDir
	avatarsDir = t.TempDir()
	t.Cleanup(func() { avatarsDir = oldAvatars })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	for _, path := range []string{
		"/avatar/../../etc/passwd/64",
		"/avatar/..%2F..%2Fetc%2Fpasswd/64",
		"/avatar/id_alice/128",
		"/avatar/" + strings.Repeat("a", 65) + "/64",
		"/avatar/id_alice/64/../../etc/passwd",
	} {
		// Path cleaning in the router may answer with a redirect before
		// the handler runs; either way the request must not read a file.
		code := withCookie(t, srv, "GET", path, nil).Code
		assert.Contains(t, []int{http.StatusNotFound, http.StatusMovedPermanently},
			code, "path %q", path)
	}
}
