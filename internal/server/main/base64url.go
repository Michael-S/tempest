package servermain

import (
	"encoding/base64"
	"errors"
)

var (
	errNotUnpaddedBase64URLChars = errors.New("invalid characters in unpadded base64url")
	errNotBase64URLEncoding      = errors.New("not a valid base64url encoding")
)

// decodeStrictBase64URL decodes s as unpadded base64url: only the URL alphabet
// is accepted, with no padding, whitespace or standard-alphabet characters.
// The two error sentinels let callers keep their field-specific wording.
func decodeStrictBase64URL(s string) ([]byte, error) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-', c == '_':
		default:
			return nil, errNotUnpaddedBase64URLChars
		}
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, errNotBase64URLEncoding
	}
	return raw, nil
}
