package servermain

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/grain"
)

// grainBackupFormat identifies the layout of a grain backup zip.
//
// Tempest's legacy format (M1-03a) stores the sandbox under var/ and a
// canonical, unframed capnp GrainInfo at metadata. Sandstorm's format stores
// the sandbox under data/ and the metadata as a standard stream-framed capnp
// message (capnp::writeMessage in Sandstorm's backend).
type grainBackupFormat string

const (
	grainBackupFormatTempest   grainBackupFormat = "tempest"
	grainBackupFormatSandstorm grainBackupFormat = "sandstorm"
)

// dataPrefix is the archive root under which the sandbox contents live.
func (f grainBackupFormat) dataPrefix() string {
	if f == grainBackupFormatSandstorm {
		return "data/"
	}
	return "var/"
}

// parseGrainBackupFormat validates the explicit format selector accepted by
// the download endpoint. An empty value keeps the legacy Tempest format.
func parseGrainBackupFormat(raw string) (grainBackupFormat, error) {
	switch raw {
	case "", string(grainBackupFormatTempest):
		return grainBackupFormatTempest, nil
	case string(grainBackupFormatSandstorm):
		return grainBackupFormatSandstorm, nil
	default:
		return "", fmt.Errorf("unknown backup format %q (want tempest or sandstorm)", raw)
	}
}

// grainBackupFormatFromRequest reads the format selector from the query
// string, falling back to a form field (the shell's hidden download form).
func grainBackupFormatFromRequest(req *http.Request) (grainBackupFormat, error) {
	raw := req.URL.Query().Get("format")
	if raw == "" {
		raw = req.PostForm.Get("format")
	}
	return parseGrainBackupFormat(raw)
}

// frameGrainBackupMetadata wraps canonical unframed GrainInfo bytes in the
// standard capnp stream framing that Sandstorm's capnp::writeMessage emits:
// a segment table (segment count - 1, then each segment's word count) padded
// to an 8-byte boundary, followed by the segment bytes. For a single segment
// that is three little-endian uint32s (0, words, 0) before the segment.
func frameGrainBackupMetadata(canonical []byte) ([]byte, error) {
	// Validate that the bytes really are a GrainInfo before framing them; a
	// malformed message must fail here rather than produce a plausible zip.
	msg := &capnp.Message{Arena: capnp.SingleSegment(canonical)}
	if _, err := grain.ReadRootGrainInfo(msg); err != nil {
		return nil, fmt.Errorf("metadata is not a grain.GrainInfo: %w", err)
	}
	var buf bytes.Buffer
	if err := capnp.NewEncoder(&buf).Encode(msg); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeGrainBackupMetadata decodes the metadata bytes according to the
// archive's format: stream-framed for Sandstorm, a single unframed segment
// for the Tempest legacy format.
func decodeGrainBackupMetadata(format grainBackupFormat, data []byte) (grain.GrainInfo, error) {
	if format == grainBackupFormatSandstorm {
		msg, err := capnp.Unmarshal(data)
		if err != nil {
			return grain.GrainInfo{}, err
		}
		return grain.ReadRootGrainInfo(msg)
	}
	msg := &capnp.Message{Arena: capnp.SingleSegment(data)}
	return grain.ReadRootGrainInfo(msg)
}

// hasStreamFraming reports whether data is exactly one capnp message in the
// standard stream-framed wire form (the form capnp.Marshal and Sandstorm's
// capnp::writeMessage produce), as opposed to a bare single segment.
func hasStreamFraming(data []byte) bool {
	if len(data) < 8 {
		return false
	}
	segCount := int(binary.LittleEndian.Uint32(data[0:4])) + 1
	if segCount <= 0 || segCount > 512 {
		return false
	}
	tableEnd := 4 + 4*segCount
	if tableEnd > len(data) {
		return false
	}
	total := (tableEnd + 7) &^ 7
	for i := 0; i < segCount; i++ {
		words := uint64(binary.LittleEndian.Uint32(data[4+4*i:]))
		if words > uint64(len(data))/8+1 {
			return false
		}
		total += int(words * 8)
		if total > len(data) {
			return false
		}
	}
	return total == len(data)
}

// detectGrainBackupFormat reports the archive's layout without decoding the
// metadata into a GrainInfo.
func detectGrainBackupFormat(zr *zip.Reader) (grainBackupFormat, error) {
	format, _, err := inspectGrainBackup(zr)
	return format, err
}

// inspectGrainBackup classifies an archive and returns its metadata bytes.
// The root tree (data/ vs var/) and the metadata framing must agree; an
// archive with both trees, neither tree, or a mismatched pairing is rejected
// as ambiguous.
func inspectGrainBackup(zr *zip.Reader) (grainBackupFormat, []byte, error) {
	var (
		metaBytes []byte
		found     bool
		hasData   bool
		hasVar    bool
	)
	for _, f := range zr.File {
		name := normalizeZipName(f.Name)
		if name == "metadata" {
			if found {
				return "", nil, restoreErr(http.StatusBadRequest,
					"backup has more than one metadata entry")
			}
			found = true
			data, err := readZipEntry(f, maxRestoreMetadataBytes)
			if err != nil {
				return "", nil, err
			}
			metaBytes = data
			continue
		}
		switch {
		case name == "data" || strings.HasPrefix(name, "data/"):
			hasData = true
		case name == "var" || strings.HasPrefix(name, "var/"):
			hasVar = true
		}
	}
	if !found {
		return "", nil, restoreErr(http.StatusBadRequest,
			"backup has no metadata entry")
	}
	if hasData && hasVar {
		return "", nil, restoreErr(http.StatusBadRequest,
			"backup is ambiguous: it contains both data/ and var/ trees")
	}
	if !hasData && !hasVar {
		return "", nil, restoreErr(http.StatusBadRequest,
			"backup is ambiguous: it contains neither a data/ nor a var/ tree")
	}
	framed := hasStreamFraming(metaBytes)
	if hasData {
		if !framed {
			return "", nil, restoreErr(http.StatusBadRequest,
				"backup is ambiguous: it has a Sandstorm data/ tree but its metadata is not framed Sandstorm metadata")
		}
		return grainBackupFormatSandstorm, metaBytes, nil
	}
	if framed {
		return "", nil, restoreErr(http.StatusBadRequest,
			"backup is ambiguous: it has a Tempest var/ tree but its metadata is framed Sandstorm metadata")
	}
	return grainBackupFormatTempest, metaBytes, nil
}
