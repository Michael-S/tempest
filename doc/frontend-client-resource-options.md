# Reducing client-side browser resource use

This document lists ideas for reducing the resources the Tempest web shell
consumes in the user's browser. Every option here is meant to leave the
shell's visual appearance, accessibility, features and security posture
unchanged. It is a menu of proposals, not an implementation plan.

## Baseline: what the browser currently loads and does

Facts observed in the tree:

- The shell is a Go program compiled to WebAssembly by TinyGo
  (`internal/make/make.go`, `buildWebui`) and loaded by
  `internal/server/embed/index.html`. The embedded files are
  `internal/server/embed/webui.wasm` (2,284,135 bytes on disk), `wasm_exec.js`
  (18,014 bytes) and `style.css` (15,397 bytes). Parsing the module's sections
  shows a 1,878,921-byte code section, a 204,846-byte data section and 189,471
  bytes of custom sections; the declared initial memory is only 5 pages
  (320 KiB) and grows at runtime.
- The assets are served by `http.FileServer(http.FS(embed.Content))` on the
  root host (`internal/server/main/server.go:968`) with no compression
  middleware, no `Cache-Control`, and no ETag. Embedded files have a zero
  modification time, so `http.FileServer` sends no `Last-Modified` either.
  A cold or reloaded page therefore has no validator to revalidate against
  and transfers the full uncompressed 2.3 MB module. (`gzip -c` of the current
  `webui.wasm` is 834,692 bytes, about 36.5% of the original; Brotli would
  typically be smaller still.)
- The UI is an Elm-style loop (`internal/browser/main/main.go`, using
  `zenhack.net/go/tea`). Every message updates the model and schedules one
  frame; the whole `Model.View()` rebuilds the entire virtual DOM tree from
  scratch (`internal/browser/main/view.go`) and diffs it against the previous
  tree. The tree includes the sidebar, every open grain tab, the whole current
  page and one iframe slot per grain ever opened this session.
- Views allocate fresh `EventHandler` closures on every render
  (`ms.Event(...)` / `events.OnInput(...)`). `vdom` compares handlers by
  pointer, so every render sees every listener as changed and replaces the
  DOM event handlers (releasing the old `js.Func` objects).
- On top of user-driven messages, three poll chains continuously send
  messages: the debug log panel polls every 2 s while open (up to 2000 lines
  kept and re-rendered; `internal/browser/main/messages_grains.go`), the
  focused grain's cgroup usage polls every 5 s (same file), and the activity
  feed, unread count and ongoing notifications poll every 30 s for the whole
  life of the page (`internal/browser/main/messages_account.go`). Each poll
  result is applied even when the values did not change, so each poll causes
  another full view rebuild and DOM diff. None of them checks whether the
  page is visible.
- The debug log renderer rebuilds a text node per line and schedules a
  scroll-to-bottom timer on every render of an open panel
  (`internal/browser/main/view_grains.go`).
- All open grain iframes stay in the DOM, hidden with
  `display: none` when unfocused, so app state survives tab switches
  (`internal/browser/main/model.go`, `GrainDomOrder`). Their memory can
  dominate the renderer, but unloading them would change behaviour, so it is
  out of scope for this document.

## Options at a glance

Impact and effort are qualitative judgements from reading the code, not
benchmark results.

| Option | Main saving | Effort | Risk of visible/a11y change |
|---|---|---|---|
| 1. Compressed, cacheable shell assets | Transfer bytes, load time, compile cache | Low | Very low |
| 2. Smaller WASM module | Download, compile, startup, baseline memory | Low–medium | Low |
| 3. Load secondary features on demand | Startup download and memory | High | Medium |
| 4. Cheaper view updates | Ongoing CPU, allocation churn, GC | Medium | Medium–high |
| 5. Idle/invisible-tab control of pollers | Background CPU and RPC traffic | Low–medium | Low–medium |
| 6. Memory retention trimming | Live heap and DOM size | Low–medium | Low |
| 7. Small image and render-hint wins | Decode work, request timing | Low | Low |
| 8. Lighter front-end stack (long term) | Almost everything | Very high | High |

---

## 1. Ship compressed, cacheable shell assets

**Idea.** Keep the same files and bytes, but have the server negotiate a
compressed representation and give the browser validators it can reuse. The
static shell is immutable for a given server build, so its cost should be paid
once per build, not once per reload.

**Proposal.** At build time, produce precompressed gzip and/or Brotli copies
of the shell assets and embed them alongside the originals; serve the
matching copy based on `Accept-Encoding`, with `Vary: Accept-Encoding`.
Version the asset URLs (for example a content hash in the wasm, JS and CSS
names, injected into `index.html` at build time) and give versioned assets a
long `Cache-Control` plus an ETag; serve `index.html` with `no-cache` so it
always points at the current hashes. Keep uncompressed copies for clients
that do not advertise an encoding. The current `//go:embed` set and the
`index.html` loader script are the only places that need to know the names.

**Trade-offs and challenges.**

- Build-time compression avoids per-request server CPU, but adds a build
  dependency for Brotli (or a committed/generated artifact) and grows the
  embedded payload in the server binary by the compressed copies.
- Hashed names break anything that names the current paths, including
  `internal/server/embed/index.html`, tests that mention static paths (for
  example the "root static asset" case in
  `internal/server/main/interfacemetrics_test.go`), and any operator notes
  about cache clearing. A small build step would need to rewrite the HTML and
  keep the compressed variants in sync.
- Upgrade correctness: the browser must pick up the new shell with the new
  server. Making only `index.html` non-cacheable while hashed assets are
  immutable gets this without stale-shell problems. If `webui.wasm` ever
  changes protocol compatibility with the server's capnp API, a reload during
  an upgrade must not mix old wasm with a new `index.html`.
- Security: the decoded bytes are identical to today, so no origin, header or
  content change is needed. Correct `Vary` and per-encoding ETags are needed
  so caches do not hand a gzip body to a client expecting identity. Static
  shell assets contain no secrets, so compression side channels do not apply.
- Service workers would also cache the shell, but they add a second caching
  layer with its own stale-shell and security considerations, and the shell's
  CSP story around workers is deliberately restrictive for apps. Prefer HTTP
  caching unless offline shell startup becomes a requirement.

## 2. Make the WASM module smaller

**Idea.** Reduce what must be downloaded, compiled and instantiated on every
cold load without changing a single screen or interaction. The current module
is 2.28 MB, most of it generated code, generic runtime support and data.

**Proposal.** Treat the module size as a build metric (report it in the build
and fail on a regression budget) and investigate three levers:

- Post-processing: run the TinyGo output through `wasm-opt`-style size
  optimisation and strip unused name/debug/custom sections (the file currently
  carries about 189 KB of custom sections).
- Build settings: revisit TinyGo's GC, panic and optimisation settings for the
  wasm target; the build currently uses `-target wasm -panic trap -no-debug`.
  Some settings trade code size for runtime CPU or GC behaviour, so each needs
  measuring in a real browser, not just `ls -l`.
- Source-level trimming: the shell pulls in `encoding/json`, `fmt`,
  `net/url` and other convenience packages for a handful of small payloads
  and formatting tasks. Replacing hot spots with small hand-written helpers
  where it is clearly safe (keeping all behaviour and error handling) may
  remove reusable runtime code that is larger than the feature itself.

**Trade-offs and challenges.**

- Adds tools to the developer/CI image (the build already depends on TinyGo
  and `wasm_exec.js` discovery in `internal/make/make.go`); the Node-based wasm
  tests in `scripts/run-wasm-tests.sh` and `make check` must keep passing.
- Aggressive optimisation flags can change runtime behaviour (GC pacing,
  panic handling, asyncify cost for TinyGo goroutines). Every flag combination
  needs browser verification of responsiveness and memory, which the existing
  test suite cannot do from Node.
- Replacing standard-library use is easy to get subtly wrong (JSON, URL
  escaping, number formatting) and duplicates code the project intentionally
  shares between server and shell. Only small, well-tested replacements are
  worth it.
- This option is orthogonal to option 1: compression makes the download
  smaller, this makes the compiled artifact, parse cost and baseline heap
  smaller too.

## 3. Load secondary feature code only when it is used

**Idea.** The shell carries every feature in one module: grain list and
tabs, sharing, powerbox, market, API tokens, published sites, profile,
activity, debug log. A visitor who only opens a grain pays for all of it.
Loading non-core features on demand would shrink the initial download and
baseline memory.

**Proposal.** Define a small always-loaded core (shell chrome, navigation,
grain list, iframe management, login, powerbox offer handling) and move
self-contained secondary pages (for example Market, API tokens, Published
sites, Account profile) behind separately compiled modules that are fetched
the first time their route is visited. Alternatively, render some of these
secondary pages server-side as plain HTML forms with the same markup and
styles, the way `/admin` pages already work in
`internal/server/main/server.go`, and let the shell navigate to them. The
route and hash contract seen by the user stays the same.

**Trade-offs and challenges.**

- Go/TinyGo does not split a module after linking; "modules on demand" means
  real architectural boundaries (separate entry points, a message/capability
  bridge, shared i18n catalogue) or moving pages out of the wasm shell
  entirely. Both are substantial work compared with options 1 and 2.
- Views, markup, accessibility attributes, focus handling and translated
  strings must be reproduced exactly; the existing accessibility tests and
  i18n string allowlist are built around the wasm package, so either every
  new surface is duplicated into them or the checks need restructuring.
- Server-rendered pages need the same CSRF, session, permission and error
  semantics as the shell's capnp API; that is new security-relevant surface
  even if the behaviour is intended to match.
- First visits to a lazy feature become slower (a second download), and open
  state (dialogs, unsaved form input) must survive a module handoff. The gain
  is concentrated on first load and users who never visit the heavier pages.

## 4. Stop rebuilding the whole view on every message

**Idea.** The largest ongoing client CPU cost is not the DOM size, it is how
often the shell rebuilds and reconciles all of it. Every timer tick and every
keystroke goes through `Model.View()` for the entire application, allocating a
new tree, new attribute maps and new closures, and then rebinding every event
listener because handler pointers differ each render. Doing less of that work
reduces CPU, garbage and GC pauses without changing what is on screen.

**Proposal.** Introduce rendering boundaries and identity so unchanged parts
of the model reuse their previous virtual nodes and handlers:

- Give regions stable pre-built nodes or memoised results keyed by the state
  they actually depend on (sidebar shell, unchanged open-grain tab, usage
  panel, debug log). A poll that returns identical values should not dirty
  the view at all.
- Make event handlers stable (construct once per model/ID rather than once
  per render) so the diff sees no listener change and the DOM listener is not
  replaced. The same applies to the per-render `js.Func` wrappers used for
  `setTimeout` and `requestAnimationFrame` callbacks.
- Replace index-based child diffing with keyed children where lists are
  sorted or filtered (grain list, market results, activity feed), so
  insertions and reorders patch the moved node rather than rewriting text and
  attributes in place.
- Render long panels incrementally: append new debug-log lines as a batch
  instead of reconstructing up to 2000 text nodes each time; only scroll when
  new lines arrived and the user has not scrolled away.

**Trade-offs and challenges.**

- `zenhack.net/go/tea` and its `vdom` package are external dependencies
  (`go.mod`); improving diffing or adding memoisation means either patching
  through a `replace` directive/vendoring or building a thin renderer inside
  `internal/browser/main`. Vendoring adds maintenance and upgrade work, and a
  local renderer is a larger surface to test.
- Memoisation and stable handlers can cache stale state. The existing focus
  trap and title updates are deliberately driven from `View`
  (`internal/browser/main/a11y.go`, `view.go`), so moving or skipping render
  work can break keyboard focus, `aria-*` updates or screen-reader behaviour
  in ways visual checks will not catch.
- The DOM patch path has behaviours that tests rely on (iframe order never
  changes, hidden nodes stay attached). A new diff must preserve DOM node
  identity for iframes and for any focused input; otherwise the browser
  reloads an iframe or drops focus/caret.
- Requires browser-level verification (real clicks, typing, focus, scroll)
  in addition to the Node wasm tests; the project has no automated
  performance benchmark for render work yet, so a before/after measurement
  method would have to be defined first.

## 5. Do no polling work while nobody is looking

**Idea.** Three poll chains run for the life of the page regardless of
whether the tab is visible or the relevant panel is on screen. Browsers
throttle background timers, but the shell still wakes, does RPC work over the
websocket, rebuilds the view and patches the DOM. Suspending that work while
`document.hidden` is true, and refreshing immediately when the tab becomes
visible again, is invisible to someone looking at the page and removes almost
all idle CPU on background tabs.

**Proposal.** Make the poll chains visibility-aware: pause the
`time.After` loop when the document is hidden, and on `visibilitychange`
resume and fetch once immediately so the user never sees stale numbers after
returning. Additionally, compare poll results with the current model and
suppress messages that carry no change (identical usage sample, empty
activity delta, same unread count and notifications). For the 30 s activity
poll, the same data could instead be pushed over the existing long-lived
`ServerEvents` capnp subscription (already used for powerbox offers in
`internal/browser/main/offer.go` and `internal/server/main/powerbox.go`),
removing the timer entirely.

**Trade-offs and challenges.**

- "Live while visible, fresh on return" differs from "updates while hidden"
  only for things the hidden page would have displayed later (unread badge
  count when switching back). The user-visible state on return is the same,
  but any code or test that expects a hidden page to keep polling would need
  updating.
- Resuming all chains at once on visibility could burst RPC calls; the
  existing epoch/timer guards in `messages_grains.go` must stay correct when
  a chain is paused and restarted so two chains for one grain do not coexist.
- Server push centralises change detection on the server and adds event
  types to the capnp schema; the server must handle many connected shells and
  their subscriptions the same way it already does for offers, including
  disconnect cleanup and not leaking data across sessions.
- The debug-log copy handler and scroll timer also touch the DOM on render;
  these need to respect the same visibility logic so no timers fire only to
  write to a hidden document.

## 6. Trim what the client retains in memory

**Idea.** The shell keeps several bounded-but-large structures alive and
renders some of them with one DOM node per item. Trimming retention and DOM
node count lowers steady-state memory and GC pressure while keeping every
feature available.

**Proposal.** Audit per-page state for data that is retained after the page
or panel that shows it is gone (debug log lines, activity entries, market and
sharing payloads, closed dialogs), and release it when the panel closes or
the route changes, matching how `APITokenShown` is already cleared on
navigation. Keep the current caps (2000 debug lines, 200 activity entries)
since those bound a feature, but avoid rebuilding DOM objects for log lines
that did not change and avoid keeping the joined "copy all" string around.
Where a model field is a capnp capability or large slice, release it at the
same lifecycle points as the model drops the reference, as the existing
`SetViews`/`SetTrashedViews` handlers do.

**Trade-offs and challenges.**

- Some state is deliberately kept so returning to a page is instant (for
  example the market index is cached on the server with a private cache
  header). Clearing client copies trades memory for a reload flash when
  navigating back; that must not become a visible regression.
- Virtualising long lists (rendering only visible log lines) saves DOM nodes
  but changes what exists in the accessibility tree, find-in-page, text
  selection and copy-all. That conflicts with the accessibility constraint
  unless the full text remains available to assistive technology, which is
  exactly the expensive part; treat list virtualisation as out of scope for
  this option.
- The Go wasm linear memory only grows in many configurations; freeing Go
  objects lowers GC work and heap reuse but may not shrink the browser
  process's reported memory. Runtime GC tuning (option 2) and allocation
  reduction (option 4) affect that more directly.

## 7. Small image and render-hint wins

**Idea.** The HTML pictures (app icons, avatars, market icons) are small but
are fetched eagerly and decoded on the main thread, and a few shell behaviours
run on every render.

**Proposal.** Add `loading="lazy"` and `decoding="async"` plus intrinsic
`width`/`height` to icon and avatar `<img>` elements that are below the fold
on long lists (apps page, market results), preserving the existing CSS sizes.
Keep the existing `onerror` placeholder behaviour (`icon--missing`) so a
missing icon looks exactly as it does now. Make sure images already fetched
are not re-requested when the list re-renders. Separately, remove per-render
side effects that are cheap but repeated (setting `document.title` to the same
value, rescheduling a scroll timer when no line was added).

**Trade-offs and challenges.**

- `loading="lazy"` can delay an image until layout knows it is near the
  viewport; with screenshots or print output the image must still load for
  printing. Intrinsic dimensions that disagree with CSS cause layout shift,
  so they must be copied from the CSS scale.
- Market icons are proxied remote images (`/account/apps/index/icon/...`);
  lazily loading them reduces server-side fetches too, but changes their
  request timing, which image-related e2e assertions may observe.
- The whole page's CSS is small and already lean, and the icons are usually
  cached (`Cache-Control: public, max-age=86400` in
  `internal/server/main/icons.go`), so the expected saving is modest. This is
  a cheap cleanup, not a substitute for options 1, 2 and 4.

## 8. Reconsider the front-end stack (strategic, long term)

**Idea.** The 2.3 MB Go/TinyGo module and its linear-memory runtime are paid
for every session regardless of how the shell is optimised. The project
already lists "a lighter weight front end, if possible" as a goal. Two
directions exist:

- Rewrite the shell in a much smaller client stack (minimal JavaScript or a
  small component library) that speaks the same capnp-over-websocket API or a
  thin JSON bridge, keeping `style.css` and the same markup contract.
- Keep the Go shell but move more pages to server-rendered HTML with
  progressive enhancement, as the admin pages already are, leaving only the
  grain tabs and interactive dialogs in the client runtime.

**Trade-offs and challenges.**

- This is a full UI rewrite: every page, dialog, keyboard interaction, focus
  trap, aria label and translation must be recreated and re-verified against
  the accessibility and i18n documentation. The existing wasm code shares
  capnp types and validation logic with the server; a second stack either
  duplicates those types or adds a JSON API that becomes new
  security-relevant surface.
- A JavaScript dependency chain adds supply-chain and CSP concerns that the
  current self-contained embedded module does not have. A no-dependency
  vanilla implementation avoids that but is a lot of manual DOM code.
- Until the old shell is retired both would have to be maintained in parallel,
  and the e2e suite (`internal/e2e`, `scripts/run-e2e.sh`) would need to run
  against both. The payoff is large (no wasm download, far lower baseline
  memory), but it is a roadmap-level decision rather than an incremental
  improvement.

## Explicitly out of scope

- Unloading hidden grain iframes or suspending grain containers: this would
  cut renderer memory substantially but destroys app state/timers and changes
  features. The shell deliberately keeps every opened grain attached in
  `GrainDomOrder`.
- Stopping activity/usage/debug updates altogether, reducing retention caps,
  or replacing the polling UI with something showing less information: these
  change features or appearance.
- Adding a service worker as the primary caching mechanism: the app CSP
  already disables workers for app surfaces, and adding one to the shell
  introduces stale-shell and security review costs that ordinary HTTP caching
  avoids.
