# Reducing client-side browser resource use

This document lists ideas for reducing the resources the Tempest web shell
consumes in the user's browser. Every option here is meant to leave the
shell's visual appearance, accessibility, features and security posture
unchanged. It is a menu of proposals, not an implementation plan.

## Baseline: what the browser currently loads and does

The earlier Go/WebAssembly client was replaced by the no-dependency JavaScript
shell in M12 (see option 8). The current baseline:

- The shell is plain ES modules under `internal/server/embed/shell/`, loaded by
  `internal/server/embed/index.html` (served with `Cache-Control: no-cache` at
  `/` and `/index.html`) plus `style.css` and icons; assets come from the
  embedded `http.FileServer` on the root host.
- There is no npm install, bundler, minifier, separate shell build step or
  WebAssembly module; the JavaScript is embedded and served as source.
- The shell uses explicit targeted DOM updates with stable nodes and event
  delegation rather than a virtual DOM. It keeps one iframe slot per opened
  grain in stable order (`shell/tabs.js`, `shell/state.js`), and polls the
  debug log (2 s while open), grain usage (5 s while focused) and
  activity/notifications (30 s); hidden iframe slots stay attached.
- The shell's state and views live in `internal/server/embed/shell/*.js` and
  are covered by Node tests in `internal/server/embed/jstest/`.

The measurements that motivated options 1-7 in an earlier revision (a ~2.3 MB
WebAssembly module and full-tree virtual-DOM rebuilds) no longer describe the
shipped client. The options below remain a menu of ideas for the JavaScript
shell; WebAssembly-specific details in option 2 are obsolete.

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
  immutable gets this without stale-shell problems. If shell modules ever
  change protocol compatibility with the server's shell bridge, a reload during
  an upgrade must not mix old assets with a new `index.html`.
- Security: the decoded bytes are identical to today, so no origin, header or
  content change is needed. Correct `Vary` and per-encoding ETags are needed
  so caches do not hand a gzip body to a client expecting identity. Static
  shell assets contain no secrets, so compression side channels do not apply.
- Service workers would also cache the shell, but they add a second caching
  layer with its own stale-shell and security considerations, and the shell's
  CSP story around workers is deliberately restrictive for apps. Prefer HTTP
  caching unless offline shell startup becomes a requirement.

## 2. Make the WASM module smaller

**Status:** obsolete after M12. The shell ships as plain JavaScript ES modules
and no WebAssembly module is built or downloaded. The earlier ideas (a module
size budget, post-processing passes, GC/panic build flags and source-level
runtime trimming) applied only to the old Go/WebAssembly build and no longer
apply; keep the JS modules small and unbundled instead.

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

- The shell's feature modules are all imported by `main.js`; loading them on
  demand means real architectural boundaries (dynamic `import()`, a
  message/capability bridge, shared i18n catalogue) or moving pages out of the
  shell entirely. Both are substantial work compared with options 1 and 4.
- Views, markup, accessibility attributes, focus handling and translated
  strings must be reproduced exactly; the existing JS accessibility tests and
  i18n string allowlist are built around `internal/server/embed/shell`, so
  either every new surface is updated in them or the checks need restructuring.
- Server-rendered pages need the same CSRF, session, permission and error
  semantics as the shell's capnp API; that is new security-relevant surface
  even if the behaviour is intended to match.
- First visits to a lazy feature become slower (a second download), and open
  state (dialogs, unsaved form input) must survive a module handoff. The gain
  is concentrated on first load and users who never visit the heavier pages.

## 4. Stop rebuilding the whole view on every message

**Status:** largely obsolete after M12. The JavaScript shell updates targeted
DOM nodes (stable row maps and listeners) rather than rebuilding a virtual DOM
tree on every message. The remaining ideas — keyed rows, batched debug-log
lines, only scrolling when new lines arrived — still apply where a view does
reconstruct children.

**Proposal.** Keep rendering boundaries and identity so unchanged parts of a
view reuse their previous nodes and handlers:

- Give regions stable pre-built nodes or memoised results keyed by the state
  they actually depend on (sidebar shell, unchanged open-grain tab, usage
  panel, debug log). A poll that returns identical values should not touch
  the DOM at all.
- Make event handlers stable (construct once per model/ID rather than once
  per render) so a re-render does not replace the DOM listener.
- Use keyed children where lists are sorted or filtered (grain list, market
  results, activity feed), so insertions and reorders patch the moved node
  rather than rewriting text and attributes in place.
- Render long panels incrementally: append new debug-log lines as a batch
  instead of reconstructing up to 2000 text nodes each time; only scroll when
  new lines arrived and the user has not scrolled away.

**Trade-offs and challenges.**

- The JavaScript shell has no virtual-DOM dependency, so any memoisation is
  local to the views in `internal/server/embed/shell/views/`; keep the
  stable-node and keyed-row patterns rather than adding a framework.
- Memoisation and stable handlers can cache stale state. The existing focus
  trap and title updates are deliberately driven from the shell's render path
  (`shell/a11y.js`, `views/shell.js`), so moving or skipping render work can
  break keyboard focus, `aria-*` updates or screen-reader behaviour in ways
  visual checks will not catch.
- The DOM patch path has behaviours that tests rely on (iframe order never
  changes, hidden nodes stay attached). Changing it must preserve DOM node
  identity for iframes and for any focused input; otherwise the browser
  reloads an iframe or drops focus/caret.
- Requires browser-level verification (real clicks, typing, focus, scroll)
  in addition to the Node tests; the project has no automated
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

**Proposal.** Make the poll chains visibility-aware: pause the shell's
`setTimeout` chains when the document is hidden, and on `visibilitychange`
resume and fetch once immediately so the user never sees stale numbers after
returning. Additionally, compare poll results with the current state and
suppress messages that carry no change (identical usage sample, empty
activity delta, same unread count and notifications). For the 30 s activity
poll, the same data could instead be pushed over the existing long-lived
SSE event stream (`/shell/api/events`, already used for powerbox offers in
`shell/powerbox.js` and `internal/server/main/powerbox.go`),
removing the timer entirely.

**Trade-offs and challenges.**

- "Live while visible, fresh on return" differs from "updates while hidden"
  only for things the hidden page would have displayed later (unread badge
  count when switching back). The user-visible state on return is the same,
  but any code or test that expects a hidden page to keep polling would need
  updating.
- Resuming all chains at once on visibility could burst RPC calls; the
  existing epoch/timer guards in `shell/state.js` and the lazy-debug-log/usage
  panel views must stay correct when a chain is paused and restarted so two
  chains for one grain do not coexist.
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
- Browser JS heaps do not necessarily shrink their reported memory after GC;
  freeing JS objects lowers GC work and heap reuse but may not shrink the
  browser process's reported memory. Allocation reduction (option 4) affects
  that more directly.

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
  a cheap cleanup, not a substitute for options 1 and 4.

## 8. Reconsider the front-end stack (strategic, long term)

**Status:** implemented by M12. The Go/WebAssembly shell was replaced by a
no-dependency JavaScript shell under `internal/server/embed/shell/`, using
session-authenticated JSON under `/shell/api/` plus SSE pushes, with the same
`style.css` and markup contract; the old shell and its build/test tooling were
removed and no WebAssembly module is shipped. No measured memory or
performance numbers are claimed here; the remaining options above are still
candidates for future iteration on the JavaScript shell.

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
