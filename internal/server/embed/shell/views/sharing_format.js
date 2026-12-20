// Pure helpers for the share dialog and shared-links page (M12-12).
//
// They mirror the wasm shell's model.go / view_dialogs.go / view_sharing.go
// logic exactly and take no DOM or state dependency so they can be unit-tested
// directly.

export const SHARE_ROLE_FULL_ACCESS = -1;
export const SHARE_ROLE_CUSTOM = -2;
export const MAX_SHARE_NOTE_LEN = 255;

function translate(t, key, ...args) {
  return typeof t === "function" ? t(key, ...args) : key;
}

// allPermissions returns an all-true permission set of length n. Permission
// ids are indexes into the app's ViewInfo.permissions, so the list length is
// the app's current permission count.
export function allPermissions(n) {
  const count = Number.isFinite(Number(n)) ? Math.max(0, Math.trunc(Number(n))) : 0;
  const perms = new Array(count);
  for (let i = 0; i < count; i++) {
    perms[i] = true;
  }
  return perms;
}

// rolePermissions expands a role's permission list to length n: a role may be
// shorter (the app gained permissions since the role was defined) or longer
// (it lost some); indexes past the end are dropped, missing ones are false.
export function rolePermissions(role, n) {
  const count = Number.isFinite(Number(n)) ? Math.max(0, Math.trunc(Number(n))) : 0;
  const perms = new Array(count).fill(false);
  const source = role && Array.isArray(role.permissions) ? role.permissions : [];
  const limit = Math.min(count, source.length);
  for (let i = 0; i < limit; i++) {
    perms[i] = !!source[i];
  }
  return perms;
}

// anyChecked reports whether at least one permission is requested.
export function anyChecked(perms) {
  if (!Array.isArray(perms)) {
    return false;
  }
  for (const ok of perms) {
    if (ok) {
      return true;
    }
  }
  return false;
}

// truncateRunes cuts s to at most n Unicode code points, matching Go's
// []rune truncation (a multi-byte or astral character is never split).
export function truncateRunes(s, n) {
  const text = s === null || s === undefined ? "" : String(s);
  const limit = Number.isFinite(Number(n)) ? Math.max(0, Math.trunc(Number(n))) : 0;
  const chars = Array.from(text);
  if (chars.length <= limit) {
    return text;
  }
  return chars.slice(0, limit).join("");
}

// permissionLabel is the app's title for a permission, falling back to its
// name and then to "Permission N" (1-based).
export function permissionLabel(t, perm, index) {
  const p = perm || {};
  const title = p.title === null || p.title === undefined ? "" : String(p.title);
  if (title !== "") {
    return title;
  }
  const name = p.name === null || p.name === undefined ? "" : String(p.name);
  if (name !== "") {
    return name;
  }
  return translate(t, "share.permission_index", String(index + 1));
}

// roleLabel is the app's role label, falling back to its title and then to
// "Role N" (1-based).
export function roleLabel(t, role, index) {
  const r = role || {};
  const verb = r.verbPhrase === null || r.verbPhrase === undefined ? "" : String(r.verbPhrase);
  if (verb !== "") {
    return verb;
  }
  const title = r.title === null || r.title === undefined ? "" : String(r.title);
  if (title !== "") {
    return title;
  }
  return translate(t, "share.role_index", String(index + 1));
}

function viewInfoPermissions(grain) {
  const info = grain && grain.viewInfo;
  return info && Array.isArray(info.permissions) ? info.permissions : [];
}

// describeGrant summarizes a grant's permission set against the app's current
// permission list: "Full access" when every live permission is held (or the
// app declares none), "No permissions" when none is, otherwise the titles
// joined by commas. Obsolete permissions are hidden from the summary but a
// held obsolete bit still counts as "held".
export function describeGrant(t, grain, perms) {
  const defs = viewInfoPermissions(grain);
  if (defs.length === 0) {
    return translate(t, "share.full_access");
  }
  const granted = Array.isArray(perms) ? perms : [];
  const names = [];
  let held = false;
  let all = true;
  for (let i = 0; i < defs.length; i++) {
    const def = defs[i] || {};
    const isGranted = i < granted.length && !!granted[i];
    if (isGranted) {
      held = true;
    }
    if (!def.obsolete && !isGranted) {
      all = false;
    }
    if (isGranted && !def.obsolete) {
      names.push(permissionLabel(t, def, i));
    }
  }
  if (!held) {
    return translate(t, "share.no_permissions");
  }
  if (all) {
    return translate(t, "share.full_access");
  }
  return names.join(", ");
}

// sharePermissionSummary names the permissions a listed link grants. The
// token's set was sized when it was created, so an index past the app's
// current list is reported as unknown rather than misnamed; when no ViewInfo
// is cached the page can only say how many permissions there are.
export function sharePermissionSummary(t, grain, perms) {
  const granted = Array.isArray(perms) ? perms : [];
  let count = 0;
  for (const ok of granted) {
    if (ok) {
      count++;
    }
  }
  if (count === 0) {
    return translate(t, "share.no_permissions");
  }
  if (!grain || !grain.viewInfoKnown) {
    return translate(t, "share.permission_count", count);
  }
  const defs = viewInfoPermissions(grain);
  const names = [];
  for (let i = 0; i < granted.length; i++) {
    if (!granted[i]) {
      continue;
    }
    if (i >= defs.length) {
      names.push(translate(t, "share.unknown_permission"));
      continue;
    }
    names.push(permissionLabel(t, defs[i], i));
  }
  return names.join(", ");
}

// grantLabel is the display label for a named grant: display name, handle,
// then the account id.
export function grantLabel(grant) {
  const g = grant || {};
  const name = g.displayName === null || g.displayName === undefined ? "" : String(g.displayName);
  if (name !== "") {
    return name;
  }
  const handle = g.handle === null || g.handle === undefined ? "" : String(g.handle);
  if (handle !== "") {
    return handle;
  }
  const id = g.accountId === null || g.accountId === undefined ? "" : String(g.accountId);
  return id;
}

// matchLabel is the display label for an autocomplete hit: display name,
// handle, email, then the account id.
export function matchLabel(match) {
  const m = match || {};
  const name = m.displayName === null || m.displayName === undefined ? "" : String(m.displayName);
  if (name !== "") {
    return name;
  }
  const handle = m.handle === null || m.handle === undefined ? "" : String(m.handle);
  if (handle !== "") {
    return handle;
  }
  const email = m.email === null || m.email === undefined ? "" : String(m.email);
  if (email !== "") {
    return email;
  }
  const id = m.id === null || m.id === undefined ? "" : String(m.id);
  return id;
}
