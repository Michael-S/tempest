# M16-02 - Associate shell form labels and make login forms keyboard-submittable

Milestone: M16 - Accessibility audit fixes
Plan item: M16.2 (accessibility review finding 3 and 10)
Depends on: M16-01
Blocks: M16-03
Size: one day
Status: implemented

## Context

Accessibility review of the shell at commit `763b228`. Labels exist but do not
point at the controls on five views, several controls have no accessible name
at all, and the login email/token steps cannot be submitted with Enter. Line
numbers are as of commit `763b228`.

Confirmed live on the running shell: the three login labels
`label[for="name"]`, `label[for="address"]`, `label[for="token"]` reported no
associated control (`labels.length === 0`) because the inputs have no `id`.

Sites:

- Login form, `internal/server/embed/shell/views/shell.js:196-254`:
  - `devLabel = el("label", { for: "name" })` (line 198) + `devInput =
    el("input", { name: "name" })` (line 199) — no `id` on the input.
  - `emailLabel = el("label", { for: "address" })` (line 206) +
    `emailInput = el("input", { name: "address", type: "email" })` (line 207)
    — no `id`.
  - `tokenLabel = el("label", { for: "token" })` (line 231) + `tokenInput =
    el("input", { name: "token" })` (line 232) — no `id`.
  - `emailSection` (`div.login-email`, line 205) and `tokenSection`
    (`div.login-token`, line 230) are `div`s; their buttons are `type:
    "button"` with click handlers (lines 208-222 and 233-244), so pressing
    Enter in the input does nothing. The send button is disabled until the
    address contains `@` (line 285) with no explanation; the login button is
    disabled until the token is non-empty (line 286). `updateLoginForm`
    (lines 265-287) toggles the sections with `setHidden`.
  - Existing CSS `.shell-login-form > form, .shell-login-form > div` at
    `internal/server/embed/style.css:1213-1214` already styles `form`
    children the same as `div`, so converting the two sections to `<form>`
    needs no layout change.
- Apps page, `internal/server/embed/shell/views/apps.js`:
  - `uploadLabel = el("label", { for: "package" })` (line 248) +
    `fileInput = el("input", { type: "file", name: "package" })` (line 249) —
    no `id`.
  - `globalLabel = el("label", { for: "install-global" })` (line 250) +
    `globalInput = el("input", { type: "checkbox", name: "install-global" })`
    (line 251) — no `id`.
  - `select = el("select", { class: "app-card__action" })` (line 155) has no
    accessible name (no label, `aria-label`, or `aria-labelledby`). It is
    built inside `makeAppCard` where `title = appTitle(app, t)` (line 104) is
    available; each card has its own select.
- Market page, `internal/server/embed/shell/views/market.js:391-395`:
  `globalLabel = el("label", { for: "market-install-global" })` and
  `globalInput = el("input", { type: "checkbox", name:
  "market-install-global" })` — no `id` on the input.
- Open-grain rename, `internal/server/embed/shell/views/open_grains.js`:
  `renameInput = el("input", { name: "title" })` (line 69) is placeholder-only
 ; `updateOpenGrainRow` sets the placeholder at lines 251-252 and has the
  grain `title` variable (line 170: `const title = grain && grain.title ?
  grain.title : "";`). There can be several open-grain rows in the DOM, so do
  not use a fixed `id`; set an `aria-label` per row instead.
- Share people search, `internal/server/embed/shell/views/sharing.js:64`:
  `addInput = el("input", { id: "share-add-person", name: "share-add-person" })`
  has only a placeholder set at line 83; no label or `aria-label`.
- Share link result, `internal/server/embed/shell/views/sharing.js:505-510`:
  the readonly URL `<input class="share-link__url" value=...>` has no label,
  no `aria-label`, and no `id`; add an `aria-label`.
- Powerbox network request, `internal/server/embed/shell/views/powerbox.js:195-201`:
  the hosts `<input class="powerbox-request__hosts">` has only a placeholder;
  its explanation paragraph is built at lines 224-228
  (`.powerbox-request__network-explain`) with no id. Add an `aria-label` and
  link the explanation with `aria-describedby`.
- Account profile fields already have matching `for`/`id` pairs
  (`account.js:234-337`); add `autocomplete` attributes as noted in R7.
- `dom_stub.js` events: `dispatchEvent` adds `preventDefault`/`defaultPrevented`,
  `form.submit()` sets `submitted = true` and dispatches a `submit` event, but
  `button.click()` does **not** synthesize form submission. Existing tests in
  `shell_view.test.js:229-312` click `sendButton`/`loginButton`; convert them
  to submit the form (or dispatch a submit event) after the form change.
- The new catalog keys and allowlist rules: `en.json` is generated/normalized
  by `go generate ./internal/browser/intl/...`; every new JS literal must be
  a catalog key or in `internal/server/embed/jstest/string-allowlist.txt`.
  Current allowlist lacks `"id"`, `"autocomplete"`, `"username"`,
  `"one-time-code"`, `"aria-describedby"`, `"aria-invalid"` and the new class
  names used below.

## Goal

Every labeled field in the shell resolves to its control, every input/select
has an accessible name (visible label, wrapping label, or `aria-label`), the
login email and token entry can be submitted with Enter or the button, the
email field explains invalid input, and profile fields declare their
autocomplete purpose. No existing login/install/share/rename behavior changes.

## Requirements

R1. Login form (`shell/views/shell.js`):
   - Add `id: "name"` to `devInput`, `id: "address"` to `emailInput`, and
     `id: "token"` to `tokenInput` so the existing labels resolve.
   - Add `autocomplete`: `devInput` `"username"`, `emailInput` `"email"`,
     `tokenInput` `"one-time-code"`.
   - Convert `emailSection` from `el("div", { class: "login-email" })` to
     `el("form", { class: "login-email" })` and `tokenSection` from `div` to
     `form`. Give each a submit listener that calls `event.preventDefault()`
     and then performs the same guarded action the current click handler
     does (`sendLoginEmail(address)` when the address contains `@`;
     `navigateToLoginToken(token)` when non-empty). Change `sendButton` and
     `loginButton` from `type: "button"` to `type: "submit"`. Remove the old
     click listeners (or keep one shared `submitEmail()`/`submitToken()`
     helper called only from the form's `submit` listener) so a single
     submission does not fire twice.
   - Keep the `setHidden(emailSection, !!lf.tokenSent)` /
     `setHidden(tokenSection, !lf.tokenSent)` behavior (works on form
     elements because `[hidden] { display: none !important; }` exists) and the
     disabled-button guards.
   - Add an email help paragraph under the email input:
     `const emailHelp = el("p", { class: "login-help", id: "login-email-help" })`.
     Set `emailInput` `aria-describedby="login-email-help"`. In
     `updateLoginForm`, set the help text to `t("login.email_help")` when the
     address is empty or valid, and to `t("login.email_invalid")` when the
     address is non-empty and lacks `@`; set `aria-invalid` on the input to
     `"true"` only in the invalid case (remove when valid/empty). Append the
     help paragraph inside the email form directly after the input (or after
     the button; keep DOM association stable). Add a small CSS rule for
     `.shell-login-form .login-help` near `.shell-login-form` at
     `style.css:1206-1225` using `color: var(--muted-color); font-size:
     var(--font-size-sm);` and normal paragraph margins.

R2. Apps page (`shell/views/apps.js`):
   - Add `id: "package"` to `fileInput` and `id: "install-global"` to
     `globalInput` so the existing labels resolve.
   - Give the per-card action `<select>` an accessible name containing the app
     title: when building it, set `aria-label` to
     `t("apps.action_select_for", title)` (or include it in the `el()` attrs
     using the `title` variable available in `makeAppCard`). The label must
     identify the app so repeated selects in a list are distinguishable.

R3. Market page (`shell/views/market.js`):
   - Add `id: "market-install-global"` to `globalInput`.

R4. Open-grain rename (`shell/views/open_grains.js`):
   - In `updateOpenGrainRow` (where the placeholder is set at lines 251-252),
     set `row.renameInput` `aria-label` to
     `t("grain.rename_for", title !== "" ? title : id)`. Keep the placeholder.

R5. Share dialog (`shell/views/sharing.js`):
   - Set `addInput` `aria-label` to `t("share.add_label")` inside
     `createPeopleSection`'s `update(t, ...)` where the placeholder is set
     (line 83), not at construction (the translator `t` is not available
     when `addInput` is created); keep the placeholder.
   - Set the readonly share URL input (`sharing.js:505-510`) `aria-label` to
     `t("share.link_url_label")` (`t` is in scope in that update function).

R6. Powerbox network request (`shell/views/powerbox.js`):
   - Give the explanation paragraph at lines 224-228 an `id` such as
     `powerbox-network-explain`; give the hosts input `aria-label`
     `t("powerbox.network_hosts_label")` and `aria-describedby` equal to that
     id. Keep the placeholder and the existing `disabled` grant-button logic.

R7. Account profile autocomplete (`shell/views/account.js`):
   - Add `autocomplete: "name"` to `displayInput` (lines 235-239) and
     `autocomplete: "username"` to `handleInput` (lines 253-257). Do not change
     their existing labels/ids.

R8. Catalog and allowlist:
   - Add these keys with English values:
     - `login.email_help` = `"Enter your email address and we will send you a login link."`
     - `login.email_invalid` = `"Enter a valid email address."`
     - `apps.action_select_for` = `"Action for {0}"`
     - `grain.rename_for` = `"Rename {0}"`
     - `share.add_label` = `"Add a person"`
     - `share.link_url_label` = `"Share link"`
     - `powerbox.network_hosts_label` = `"Hosts"`
   - Run `go generate ./internal/browser/intl/...`; if keys are inserted with
     empty strings, fill the values and rerun `go generate` until
     `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
   - Add newly used non-UI JS literals to `string-allowlist.txt` in the proper
     groups (expected: `"id"`, `"autocomplete"`, `"username"`,
     `"one-time-code"`, `"aria-describedby"`, `"aria-invalid"`, `"login-help"`,
     `"login-email-help"`, `"powerbox-network-explain"`, `"form"` if not
     already present, plus any other literal the gate reports). Never
     allowlist visible UI text.

R9. Tests:
   - `shell_view.test.js` login test (lines 229-312), update and extend:
     - assert `devInput` id `"name"` / `emailInput` id `"address"` /
       `tokenInput` id `"token"`; use
       `document.querySelector('label[for="address"]')` and `document.getElementById`
       to prove each label resolves; assert `emailInput` has
       `aria-describedby="login-email-help"` and the referenced element exists
       in `document`; assert autocomplete attributes;
     - assert `.login-email` and `.login-token` are `FORM` elements and their
       buttons are `type="submit"`;
     - trigger submission with the form's submit event
       (`emailForm.submit()` or `dispatchEvent({ type: "submit" })`, not
       `sendButton.click()`) and keep asserting the existing
       `POST /shell/api/login/email` payload and the token navigation;
       verify pressing/clicking does not send twice if you keep any click path;
     - assert typing an invalid non-empty email sets `aria-invalid="true"` and
       the help text `"Enter a valid email address."`; valid input clears
       `aria-invalid` and shows the help text.
   - `apps.test.js`: extend an existing card render test to assert
     `label[for="package"]` resolves to an input with id `"package"`,
     `label[for="install-global"]` resolves to the checkbox with that id, and
     the action select has an `aria-label` containing the app title.
   - `market.test.js` (or `account_tokens_pages.test.js` if the market tests
     live there — check `internal/server/embed/jstest/market.test.js`): assert
     the global checkbox has id `"market-install-global"` and the label
     resolves to it.
   - `open_grains.test.js`: in the focused-tab/rename test assert
     `renameInput` has `aria-label` `"Rename <title>"`.
   - `sharing.test.js`: assert the people add input has `aria-label`
     `"Add a person"` and the link URL input has `aria-label` `"Share link"`.
   - `powerbox.test.js`: assert the hosts input has `aria-label` `"Hosts"` and
     `aria-describedby` pointing to an element in the rendered dialog.
   - `account_pages.test.js`: assert the display name/handle inputs carry
     `autocomplete="name"` / `autocomplete="username"`.

## Design

Use real forms for the two login sections so Enter works natively and screen
readers announce the submit controls:

```js
function submitEmail() {
  const address = emailInput.value || "";
  if (!address.includes("@")) {
    return;
  }
  if (typeof actions.sendLoginEmail === "function") {
    const result = actions.sendLoginEmail(address);
    if (result && typeof result.catch === "function") {
      result.catch((err) => dispatch({ type: "AddError", error: err }));
    }
  }
}
const emailSection = el("form", { class: "login-email" });
emailSection.addEventListener("submit", (event) => {
  if (event && typeof event.preventDefault === "function") {
    event.preventDefault();
  }
  submitEmail();
});
const sendButton = el("button", { type: "submit" }, "");
```

Do the same for the token section (`submitToken()` calls
`navigateToLoginToken(token)` when non-empty). Keep `emailSection`/
`tokenSection` as stable nodes so `updateLoginForm` can still toggle them with
`setHidden` and keep focus/caret across renders.

For `aria-invalid`/help, update in `updateLoginForm` on every render (the input
event already dispatches `LoginEmailInput` and rerenders):

```js
const address = String(lf.emailInput || "");
const invalid = address !== "" && !address.includes("@");
setText(emailHelp, t(invalid ? "login.email_invalid" : "login.email_help"));
setAttr(emailInput, "aria-invalid", invalid ? "true" : false);
```

(The `disabled` guard on `sendButton` can remain; the help text explains the
requirement while the button is disabled.)

For the Apps select, use the existing title variable:

```js
const select = el("select", {
  class: "app-card__action",
  "aria-label": t("apps.action_select_for", title),
});
```

For the powerbox explanation and input, create the explain paragraph with
`{ class: "powerbox-request__network-explain", id: "powerbox-network-explain" }`
and the input with
`"aria-label": t("powerbox.network_hosts_label"), "aria-describedby": "powerbox-network-explain"`.

## Steps

1. Edit `shell/views/shell.js` (login ids, autocomplete, forms, help paragraph
   and styles) and `style.css` (`.login-help`).
2. Edit `apps.js`, `market.js`, `open_grains.js`, `sharing.js`, `powerbox.js`,
   `account.js` for ids/`aria-label`/`aria-describedby`/`autocomplete`.
3. Add the new catalog keys and string-allowlist entries (R8); run
   `go generate` and `intlgen -check`.
4. Extend the JS tests and fix existing login tests to submit the forms
   (R9).
5. Run the Definition of done, commit on
   `step/M16-02-shell-form-labels-keyboard`, flip the `M16-02` Progress row,
   and merge to `main`.

## Tests

- `shell_view.test.js`: labels resolve to controls, autocomplete/describedby
  attributes exist, login forms submit on `submit` (existing request payload
  assertions kept), invalid-email help text and `aria-invalid` toggle.
- `apps.test.js`: package/install-global ids + label resolution and action
  select `aria-label` includes app title.
- `market.test.js`: global checkbox id resolves from its label.
- `open_grains.test.js`: rename input `aria-label` includes grain title.
- `sharing.test.js`: add-person and share URL inputs have their `aria-label`s.
- `powerbox.test.js`: network hosts input has label + describedby target.
- `account_pages.test.js`: profile autocomplete attributes.
- Existing JS suite, `TestJSNoHardcodedStrings`, and `intlgen -check` pass.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `go generate ./internal/browser/intl/...` produces no diff and
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `go test ./internal/browser/intl/... -count=1` passes.
- `./scripts/run-js-tests.sh` passes (Node >= 20; do not prepend the Sandstorm
  bundle's Node 14 directory to `PATH`).
- `go test ./internal/server/embed -count=1` passes.
- `./scripts/doc-check.sh` passes.
- `make check` passes (with the modern Node and `spk` paths on `PATH` per the
  index Environment; run in background with `GOFLAGS=-timeout=30m` if slow).
- Commit `M16-02: shell form labels and keyboard submission` on
  `step/M16-02-shell-form-labels-keyboard`, flip the Progress row, merge to
  `main`.
- No schema change, no legacy import parity mapping.

## Pitfalls

- `dom_stub.js` `button.click()` dispatches only `click`; it does not submit
  its form. After changing buttons to `type="submit"` and moving logic to the
  form's `submit` listener, the existing tests that call `sendButton.click()` /
  `loginButton.click()` will stop issuing requests. Update them to call
  `emailForm.submit()` / `tokenForm.submit()` (which dispatches `submit`) or
  `dispatchEvent({ type: "submit" })`, while still asserting the disabled
  attribute on the buttons.
- Do not attach both a click handler and a submit handler to the same form:
  a real browser submits on Enter and button click, which would duplicate the
  request. One handler on `submit` is enough.
- Keep the `setHidden(emailSection, ...)` / `setHidden(tokenSection, ...)`
  calls; forms are toggled by the same `[hidden] { display: none !important; }`
  rule, and the CSS rule `.shell-login-form > form, .shell-login-form > div`
  already covers the form children. Do not change the `.login-email` /
  `.login-token` class names.
- The `error-notice` live-region work is `M16-03`; do not add roles to error
  notices or status messages here beyond the email help text.
- Do not use fixed ids for the per-row rename input or repeated app selects:
  multiple open-grain rows/app cards can coexist. Use `aria-label` with the
  row's title (and keep the share URL input label on the single instance).
- New catalog keys must exist in `en.json` and be translated; `intlgen` adds
  missing keys as empty strings first. Never add user-visible text to the
  string allowlist.
- The string allowlist is curated by category; add entries under the matching
  commented group instead of appending unrelated literals.
- If a test queries the login form sections as `.login-email > ...`, note the
  tag changed from `div` to `form`; class selectors keep working, tag
  selectors must be updated.

## Implementation notes

Implemented as specified. Summary of the change:

- `internal/server/embed/shell/views/shell.js`: `devInput`, `emailInput` and
  `tokenInput` gained matching `id`s (`name`, `address`, `token`) and
  `autocomplete` values (`username`, `email`, `one-time-code`). The email and
  token sections are now `<form>` elements with one `submit` listener each
  (`preventDefault` then `submitEmail()` / `submitToken()`), and their buttons
  are `type="submit"`; the old click listeners are gone, so a browser Enter or
  button click submits exactly once. The email form has a `p.login-help`
  (`id="login-email-help"`), the input references it with
  `aria-describedby`, and `updateLoginForm` sets the help text to
  `login.email_help` or `login.email_invalid` and toggles `aria-invalid`
  (`"true"` only for a non-empty address without `@`).
- `internal/server/embed/shell/views/apps.js`: `fileInput`/`globalInput` ids
  `package`/`install-global`, and the per-card action `<select>` gets
  `aria-label` `t("apps.action_select_for", title)`.
- `internal/server/embed/shell/views/market.js`: `globalInput` id
  `market-install-global`.
- `internal/server/embed/shell/views/open_grains.js`: `updateOpenGrainRow` sets
  the rename input `aria-label` to `t("grain.rename_for", title || id)` while
  keeping the placeholder.
- `internal/server/embed/shell/views/sharing.js`: people search input
  `aria-label` `share.add_label` in the section update (where the placeholder
  is set); readonly share link input `aria-label` `share.link_url_label`.
- `internal/server/embed/shell/views/powerbox.js`: network explanation
  paragraph gets `id="powerbox-network-explain"`, hosts input gets
  `aria-label` `powerbox.network_hosts_label` and `aria-describedby` pointing at
  it.
- `internal/server/embed/shell/views/account.js`: profile display name and
  handle inputs get `autocomplete="name"` / `autocomplete="username"`.
- `internal/server/embed/style.css`: `.shell-login-form .login-help` rule
  (`margin: 0`, muted color, small type).
- `internal/browser/intl/locales/en.json`: added `apps.action_select_for`,
  `grain.rename_for`, `login.email_help`, `login.email_invalid`,
  `powerbox.network_hosts_label`, `share.add_label`, `share.link_url_label`;
  generator re-run with no further diff.
- `internal/server/embed/jstest/string-allowlist.txt`: added `aria-describedby`,
  `aria-invalid`, `autocomplete`, `id`, `one-time-code`, `username`,
  `login-help`, `login-email-help` and `powerbox-network-explain` in their
  matching groups.
- Tests: `shell_view.test.js` asserts label-to-id resolution for all three
  login inputs, autocomplete/described-by attributes and the help target,
  `<form>` elements and `type="submit"` buttons, invalid/valid help text and
  `aria-invalid`, and submits through `form.submit()` (existing request payload
  assertions kept); `apps.test.js` asserts the package/global ids and label
  resolution plus the select `aria-label` (`Action for Writer`);
  `market.test.js` asserts the checkbox id resolves from its label;
  `open_grains.test.js` asserts the rename `aria-label` before and after a
  rename; `sharing.test.js` asserts `Add a person` on the search input and
  `Share link` on the link input; `powerbox.test.js` asserts the hosts label
  and that `aria-describedby` resolves to the rendered explanation;
  `account_pages.test.js` asserts the two autocomplete values. Each new
  assertion was proven RED by a temporary mutation of the corresponding code
  (13 mutations: removed ids, form tag, labels, describedby and autocomplete
  values, plus forcing `invalid` false).

Notes and deviations:

1. The email help paragraph uses `margin: 0` (matching the other help
   paragraphs in the stylesheet) instead of the browser default paragraph
   margin, so the login form's flex `gap` controls the spacing.
2. In the app/market tests the route node is not attached to the test
   document body, so label resolution is asserted with the matching `for`/`id`
   pair and an in-page `#id` lookup rather than `document.getElementById`;
   the shell login test does use `document.getElementById` because the shell
   root is attached.
3. Post-step line map for the next M16 steps: in `shell.js`, `loginForm` is
   line 207 (unchanged), new `submitEmail` 220, `emailSection` 232,
   `tokenSection` 269, `updateLoginForm` 323, `updateErrors` 517, `update`
   548; in `style.css`, `.shell-login-form .login-help` is 1254 and later
   rules are +5; in `apps.js`, `select` 155, `fileInput` 253, `globalInput`
   255.

No database schema change, so the legacy importer and the `M7-05a` parity
table are untouched. `go generate ./internal/browser/intl/...` produces no
diff, `intlgen -check`, `go test ./internal/browser/intl/...`,
`./scripts/run-js-tests.sh`, `go test ./internal/server/embed`,
`./scripts/doc-check.sh` and `make check` pass; no design questions or
blockers came up.
