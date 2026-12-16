package browsermain

import (
	"strings"
	"syscall/js"

	"zenhack.net/go/tempest/internal/common/tabstate"
	"zenhack.net/go/tempest/internal/common/types"
)

// cachedTabState is the last JSON written by persistOpenTabs. The pagehide
// listener flushes it, so the stored value is refreshed one last time before
// the document goes away without re-reading the model.
var cachedTabState string

// pagehideHandler is kept in a package variable so the browser's reference
// cannot be collected while the page is alive.
var pagehideHandler js.Func

// localStorageGet reads key from the origin's localStorage. Storage access
// can throw (disabled storage, sandboxed iframe, a full quota) and syscall/js
// surfaces that as a panic, so it is wrapped in a recover.
func localStorageGet(key string) (string, bool) {
	var value string
	var ok bool
	func() {
		defer func() { _ = recover() }()
		storage := js.Global().Get("localStorage")
		if !storage.Truthy() {
			return
		}
		v := storage.Call("getItem", key)
		if v.Truthy() {
			value = v.String()
			ok = true
		}
	}()
	return value, ok
}

func localStorageSet(key, value string) {
	func() {
		defer func() { _ = recover() }()
		storage := js.Global().Get("localStorage")
		if !storage.Truthy() {
			return
		}
		storage.Call("setItem", key, value)
	}()
}

func localStorageRemove(key string) {
	func() {
		defer func() { _ = recover() }()
		storage := js.Global().Get("localStorage")
		if !storage.Truthy() {
			return
		}
		storage.Call("removeItem", key)
	}()
}

// loadSavedTabs reads the persisted open-grain list. Any malformed, missing
// or unavailable storage yields the empty state; startup never fails on it.
func loadSavedTabs() tabstate.State {
	raw, ok := localStorageGet(tabstate.StorageKey)
	if !ok {
		return tabstate.State{}
	}
	return tabstate.Decode(raw)
}

// persistOpenTabs saves the shell's open grain tabs (M8-03 R2). It is a
// no-op until the initial grain sync and restore have run (TabStateReady), so
// a deep link opening its grain before the keyring arrives cannot erase the
// saved list. Only more than one open grain is persisted; with zero or one
// the key is removed, so a single open grain does not reopen a tab list.
func persistOpenTabs(m *Model) {
	if !m.TabStateReady {
		return
	}
	tabs := make([]tabstate.Tab, 0, len(m.OpenGrains))
	for _, id := range m.GrainDomOrder.Items {
		if id == "" {
			continue
		}
		if _, ok := m.Grains[id]; !ok {
			// Never save an id the keyring does not know: a deep link to a
			// foreign or deleted grain must not come back on reload.
			continue
		}
		og, ok := m.OpenGrains[id]
		if !ok {
			continue
		}
		tabs = append(tabs, tabstate.Tab{ID: string(id), Path: og.Path})
	}
	if !tabstate.ShouldSave(len(tabs)) {
		cachedTabState = ""
		localStorageRemove(tabstate.StorageKey)
		return
	}
	focused := ""
	if _, ok := m.OpenGrains[m.FocusedGrain]; ok {
		focused = string(m.FocusedGrain)
	}
	cachedTabState = tabstate.Encode(focused, tabs)
	if cachedTabState == "" {
		localStorageRemove(tabstate.StorageKey)
		return
	}
	localStorageSet(tabstate.StorageKey, cachedTabState)
}

// flushTabState writes the cached value on pagehide. The listener skips a
// bfcache freeze (event.persisted) so live state is kept and restored as-is
// instead of being re-saved from a model that may already be stale.
func flushTabState() {
	if cachedTabState == "" {
		localStorageRemove(tabstate.StorageKey)
		return
	}
	localStorageSet(tabstate.StorageKey, cachedTabState)
}

// installTabStatePersistence registers the pagehide flush. The shell also
// saves whenever the open-tab set, focus or path changes (persistOpenTabs),
// so this is the last-chance flush before unload rather than the only save.
func installTabStatePersistence() {
	pagehideHandler = js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) > 0 && args[0].Get("persisted").Bool() {
			return nil
		}
		flushTabState()
		return nil
	})
	js.Global().Call("addEventListener", "pagehide", pagehideHandler)
}

// openGrainTab opens a restored tab without changing focus or starting its
// usage poll; the poll starts when the user focuses the tab.
func (m *Model) openGrainTab(id types.GrainID, path string) {
	if _, ok := m.OpenGrains[id]; ok {
		return
	}
	index := m.GrainDomOrder.Add(id)
	m.OpenGrains[id] = OpenGrain{
		DomIndex: index,
		Path:     strings.TrimLeft(path, "/"),
	}
}
