package browsermain

import (
	"encoding/base64"
	"sync"
	"syscall/js"
)

const tabIDStorageKey = "tempest-tab-id"

var (
	tabIDOnce sync.Once
	tabIDVal  string
)

// tabID returns an id for this browser tab, minting it once and remembering
// it in sessionStorage so that a reload keeps the same id.
//
// The id is generated here on the root origin rather than inside the grain
// iframe: sessionStorage is per-origin and the iframe runs on
// ui-*.<root>, so it cannot see this value. viewGrainIframe passes the id to
// the iframe in the URL instead.
//
// Caveat: browsers copy sessionStorage when a tab is duplicated, so a
// duplicated tab starts out sharing this tab's id (and therefore its app
// sessions) until its sessionStorage is cleared. Making duplication strictly
// unique would need cross-tab coordination, which is not worth it while the
// shared session is harmless.
func tabID() string {
	tabIDOnce.Do(func() {
		storage := js.Global().Get("sessionStorage")
		if v := storage.Get(tabIDStorageKey); v.Truthy() {
			if id := v.String(); validTabID(id) {
				tabIDVal = id
				return
			}
		}
		tabIDVal = randomTabID()
		storage.Set(tabIDStorageKey, tabIDVal)
	})
	return tabIDVal
}

// randomTabID returns a 128-bit random value, base64url-encoded (22 chars).
func randomTabID() string {
	buf := make([]byte, 16)
	arr := js.Global().Get("Uint8Array").New(len(buf))
	js.Global().Get("crypto").Call("getRandomValues", arr)
	js.CopyBytesToGo(buf, arr)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// validTabID matches the server's validation: base64url, 16..64 characters,
// with no CR/LF (Go's base64 decoder silently ignores newlines, so a length
// check plus decoder acceptance alone would allow them).
func validTabID(tab string) bool {
	if len(tab) < 16 || len(tab) > 64 {
		return false
	}
	for i := 0; i < len(tab); i++ {
		if tab[i] == '\r' || tab[i] == '\n' {
			return false
		}
	}
	_, err := base64.RawURLEncoding.DecodeString(tab)
	return err == nil
}
