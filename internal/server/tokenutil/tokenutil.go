package tokenutil

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"

	"zenhack.net/go/util"
)

// HashToken returns the sha256 of a bearer token, the form stored in the
// database for invites and sturdy refs. Storage never keeps the token itself,
// so a database leak does not yield a usable link.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func GenToken() []byte {
	var token [32]byte
	_, err := rand.Read(token[:])
	util.Chkfatal(err)
	return token[:]
}

func Gen128() []byte {
	return GenToken()[:16]
}

func Gen128Base64() string {
	return base64.RawURLEncoding.EncodeToString(Gen128())
}
