# Why Tempest does not visually copy Sandstorm

Tempest was started by Ian Denhardt (zenhack) as a reimplementation of
Sandstorm. The shell layout deliberately differs from Sandstorm's; it is not an
attempt at a pixel-for-pixel visual clone. This page records the evidence from
zenhack's commits and Tempest status updates for the main layout decisions, and
notes what is and is not explicitly documented.

## Short answer

The core visual divergence is deliberate. The clearest evidence is an explicit
commit rationale, not just an inference: zenhack removed Sandstorm-style top-bar
navigation and moved everything into the sidebar after seeing mockups from
Lyre. Other UI work (palette, size scale, typography, modals, tab styling) was
built as Tempest's own design system, with some Sandstorm assets reused rather
than its layout copied.

## The explicit layout decision

Commit `81ec37fc` (2023-01-19), "UI: Get rid of topbar.", has this body:

> Put everything on the sidebar. Some of Lyre's mockups have convinced me
> and Jake that this is workable and a good idea.

The diff removes `.main-ui__topbar` from the Go view and renames the
`--topbar-*` CSS variables to `--sidebar-*`. Sandstorm's shell has a fixed top
bar (`shell/imports/client/shell.html`, `shell/client/styles/_topbar.scss`)
plus a grain sidebar. Tempest instead puts the server title, navigation,
logout, and open-grain list in the sidebar. That is the main structural layout
difference, and it was a conscious choice made with input from Lyre and Jake.

## It started as an attempt to reproduce Sandstorm's structure, then diverged

- Commit `7d57f95` (2022-10-27), "Work on reproducing basic UI structure.",
  shows that early UI work did begin by copying Sandstorm's basic structure.
- The roadmap's UI section asked for Tempest's own color, size, and font
  palettes, dark mode, internationalization, and accessibility. On accessibility
  it said Sandstorm "was reportedly pretty good on this, we should not regress";
  parity here meant accessibility, not identical visuals.

## A separate Tempest design system

Other commits by zenhack show an independent visual design system:

- `e86fe63` (2023-02-16), "Split grain list and active grain list" separates
  the open-grain list from the list of all grains.
- `b3bd6db`, "Style tweaks for the grain list", adds Tempest-specific active
  and hover styling.
- `a6479c6` (2023-02-09), "Separate light & dark palettes", introduces light
  and dark palettes selected by media queries, to be refined independently over
  time.
- `7eadc5b` (2023-03-21), "Define a size scale", adds a deliberate custom
  spacing and size scale to `style.css`.
- `4856d12`, "Set the width of the sidebar to a fixed value."
- `03bc368` (2023-05-15), "Use a sans-serif font for the UI text. Any
  sans-serif font will do, but serifs look very wrong on UI elements like
  buttons." This is a typography rationale, not Sandstorm matching.
- Modal styling is bespoke: `dfb4508` centers modals over the main content
  area, `65dff3f` adds a modal background, `9123c01` positions the close
  button, and `8fb9270` changes modal padding.
- `16f9ee8` alphabetizes component classes in `style.css`, `27546a2` renames
  CSS classes, and `450bf6e` uses BEM classes for grain tab title links.

Some Sandstorm assets were reused: `ce7a9d9` says "The icon is pulled directly
from sandstorm", and `b08e8d5` imports the share icon from Sandstorm. Asset
reuse is not layout parity.

## What the zenhack blog Tempest status updates say

zenhack's blog domain, zenhack.net, has a new owner. The original posts by
zenhack are available at
https://web.archive.org/web/20230728221626/https://zenhack.net/

- "Introducing Tempest" (2023-01-06) explains the motivation and technology
  stack. It says nothing about preserving Sandstorm's visual layout.
- "Tempest Status Update (March 2023)" says "There have been a few improvements
  to the UI": the stylesheet observes the browser's dark/light-mode setting,
  and "The list of open grains is now separate from the one for all grains."
  It also explains keeping iframes mounted for all open grains. These are
  independent UI design decisions.
- "Tempest Status Update (April 2023)" reports "various UI improvements", a
  close button for open grains, and "a number of styling improvements". It
  notes copying one Sandstorm behavior (the new-grain title
  "Untitled <appTame> <nounPhrase>"), but explicitly refuses another: for
  manifests without `nounPhrase`, Sandstorm has legacy fallback logic, and
  zenhack writes "I'm not going to implement this for Tempest; instead if
  `nounPhrase` is not set it defaults to `grain`." This shows a policy of
  selective parity, not bug-for-bug or pixel-for-pixel imitation.
- The February 2023 and May 2023 updates cover the sandbox, app installation,
  HTTPS, and related work; they make no layout-parity claims.
- Older Sandstorm posts such as "Sandstorm And The Social Web" (2016) are
  unrelated to Tempest's UI.

## Caveats

- The grain list lists each saved view as its own row with view actions (open
  as `#/view/<viewId>`, rename, drop; root rows keep `#/grain/<id>` and the
  grain lifecycle actions). Sharing from a saved view still opens the grain's
  share dialog and is labeled as grain-level; this is a functional limitation,
  not a layout restructure, and the sidebar-only layout is unchanged.
- No commit or blog post explicitly says "we will not visually match
  Sandstorm" or enumerates every visual difference. Only the top-bar removal
  has an explicit "this is a good idea" rationale; the rest is a consistent
  pattern of independent styling commits.
- The current JavaScript shell was written during the later M12 migration, not
  by zenhack. M12-21's parity reference was zenhack's Tempest wasm shell and
  `style.css`, not Sandstorm, so the JavaScript shell was built to preserve
  Tempest's layout rather than Sandstorm's. Pixel-level details in the current
  shell are later implementation choices, though they inherit the deliberate
  no-top-bar, sidebar-centric structure.
- The core layout divergence is deliberate and documented; smaller visual
  differences are part of Tempest's own evolving stylesheet rather than
  accidents, though not every one is individually justified in writing.
