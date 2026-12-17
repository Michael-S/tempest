package servermain

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg" // registers the JPEG decoder for image.Decode
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/gorilla/mux"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder for image.Decode

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
)

const (
	avatarSize64  = "64"
	avatarSize256 = "256"

	// avatarMaxBytes bounds the uploaded original. The client is expected to
	// crop and downscale before uploading; this is a refusal to do unbounded
	// work, not the expected size.
	avatarMaxBytes = 1 << 20

	// avatarMaxPixels rejects decompression bombs: a 1 MiB PNG can decode to
	// far more memory than the server should spend on an avatar.
	avatarMaxPixels = 20_000_000
)

// avatarsDir is a variable so tests can point it at a temp directory.
var avatarsDir = config.AvatarsDir

// avatarSizes are the sizes the server stores and serves, in pixels.
var avatarSizes = []int{64, 256}

// validAvatarAccountID reports whether id is safe to use as one path
// component. Account ids are base64url-ish, but this is the check that keeps
// a crafted /avatar/../../etc/passwd from becoming a filesystem lookup.
func validAvatarAccountID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// avatarPathAt returns the stored file for one size under root, or "" if
// accountID is not a safe path component.
func avatarPathAt(root string, accountID types.AccountID, size string) string {
	id := string(accountID)
	if !validAvatarAccountID(id) {
		return ""
	}
	return filepath.Join(root, id, size+".png")
}

func (s *server) avatarPath(accountID types.AccountID, size string) string {
	return avatarPathAt(s.avatarsDir(), accountID, size)
}

// avatarExists reports whether accountID has a 64px avatar. That file is
// written together with the 256px one, so its presence is the "has an
// avatar" test for both the public route and Profile.picture.
func (s *server) avatarExists(accountID types.AccountID) bool {
	path := s.avatarPath(accountID, avatarSize64)
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// avatarURL is the public URL of one stored avatar. It goes through BaseURL so
// the scheme matches what browsers actually use (and what StaticAsset
// advertises).
func (s *server) avatarURL(accountID types.AccountID, size string) string {
	return s.cfg.HTTP.BaseURL() + "/avatar/" + string(accountID) + "/" + size
}

// handleAvatarUpload implements POST /account/avatar. The body is multipart
// with one `image` field. The image is center-cropped to a square and
// downscaled to both stored sizes, then re-encoded as PNG: a JPEG or WebP
// upload never lands on disk in its original form, so the served type is
// always image/png.
func (s *server) handleAvatarUpload(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}

	// Multipart adds boundaries and headers around the file; do not count
	// them against the 1 MiB image limit, but do cap them.
	req.Body = http.MaxBytesReader(w, req.Body, avatarMaxBytes+(256<<10))
	if err := req.ParseMultipartForm(avatarMaxBytes); err != nil { //nolint:gosec // body is bounded by MaxBytesReader above
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.writeJSONError(w, http.StatusRequestEntityTooLarge,
				"image is too large (max 1 MiB)")
			return
		}
		s.writeJSONError(w, http.StatusBadRequest, "could not read the image upload")
		return
	}
	file, _, err := req.FormFile("image")
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "an image file is required")
		return
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, avatarMaxBytes+1))
	if err != nil {
		s.log.Error("avatar upload: reading body", "error", err)
		s.writeJSONError(w, http.StatusBadRequest, "could not read the image upload")
		return
	}
	if len(data) > avatarMaxBytes {
		s.writeJSONError(w, http.StatusRequestEntityTooLarge,
			"image is too large (max 1 MiB)")
		return
	}

	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest,
			"unsupported image type; use PNG, JPEG or WebP")
		return
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > avatarMaxPixels {
		s.writeJSONError(w, http.StatusBadRequest, "image dimensions are out of range")
		return
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		// The config decoded but the pixels did not: a truncated or
		// malformed file.
		s.writeJSONError(w, http.StatusBadRequest,
			"could not decode the image; use PNG, JPEG or WebP")
		return
	}
	// Only formats the webp/png/jpeg decoders registered above reach here;
	// SVG and GIF are rejected by DecodeConfig, which is what stops SVG
	// (an XSS vector when served same-origin) from being stored.

	for _, size := range avatarSizes {
		if err := s.writeAvatar(accountID, strconv.Itoa(size), resizeSquare(img, size)); err != nil {
			s.log.Error("avatar upload: writing", "error", err, "size", size)
			s.writeJSONError(w, http.StatusInternalServerError,
				"could not save the image")
			return
		}
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		"avatarUrl": s.avatarURL(accountID, avatarSize64),
		"sizes":     avatarSizes,
	})
}

// handleAvatarGet implements GET /avatar/{accountId}/{size}. It is public:
// apps embed the URL, so it cannot require a session. It never creates an
// account (AccountExists, not CredentialAccount) and only serves stored files.
func (s *server) handleAvatarGet(w http.ResponseWriter, req *http.Request) {
	vars := mux.Vars(req)
	accountID := types.AccountID(vars["accountId"])
	size := vars["size"]
	if size != avatarSize64 && size != avatarSize256 || !validAvatarAccountID(string(accountID)) {
		http.NotFound(w, req)
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("avatar: beginning transaction", "error", err)
		http.Error(w, "could not serve the avatar", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	exists, err := tx.AccountExists(accountID)
	if err != nil {
		s.log.Error("avatar: checking account", "error", err)
		http.Error(w, "could not serve the avatar", http.StatusInternalServerError)
		return
	}
	if !exists {
		http.NotFound(w, req)
		return
	}

	data, err := os.ReadFile(s.avatarPath(accountID, size))
	if err != nil {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(data); err != nil {
		s.log.Debug("writing response body", "error", err)
	}
}

// resizeSquare center-crops img to a square and scales it to size x size.
// The crop is what makes an avatar independent of the upload's aspect ratio;
// the client is supposed to do the same crop, and doing it again is cheap.
func resizeSquare(img image.Image, size int) *image.RGBA {
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	side := w
	if h < side {
		side = h
	}
	crop := image.Rect(
		bounds.Min.X+(w-side)/2,
		bounds.Min.Y+(h-side)/2,
		bounds.Min.X+(w-side)/2+side,
		bounds.Min.Y+(h-side)/2+side,
	)
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, crop, draw.Over, nil)
	return dst
}

// writeAvatar encodes img as PNG and writes it atomically to the
// package-default avatars directory; tests use it after redirecting avatarsDir.
func writeAvatar(accountID types.AccountID, size string, img image.Image) error {
	return writeAvatarAt(avatarsDir, accountID, size, img)
}

func (s *server) writeAvatar(accountID types.AccountID, size string, img image.Image) error {
	return writeAvatarAt(s.avatarsDir(), accountID, size, img)
}

func writeAvatarAt(root string, accountID types.AccountID, size string, img image.Image) error {
	path := avatarPathAt(root, accountID, size)
	if path == "" {
		return fmt.Errorf("invalid account id %q", accountID)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".avatar-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
