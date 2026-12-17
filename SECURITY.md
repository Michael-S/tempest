# Security policy

Tempest is a self-hosted platform that runs untrusted web applications behind
a sandbox. We take security reports seriously and welcome coordinated
disclosure.

## Supported versions

Tempest is preparing for its v1.0.0 release (feature parity with Sandstorm).
Until then only the tip of `main` and the latest tagged release receive
security fixes. Once v1.0.0 is released, the latest release and `main` remain
the supported versions; older releases are not patched.

If you are unsure whether your version is supported, check the commit you are
running (`tempest version`) and report against the latest `main` if in doubt.

## Reporting a vulnerability

Please report security issues privately through GitHub's private vulnerability
reporting:

<https://github.com/Michael-S/tempest/security/advisories/new>

That opens a draft security advisory visible only to you and the maintainers.
If the "Report a vulnerability" button is not available on the repository's
Security tab, the maintainer has not enabled private vulnerability reporting
yet in the repository settings; in that case open a draft security advisory
via the link above or contact the maintainer through GitHub rather than filing
a public issue. Do **not** disclose the issue publicly before a fix is
released.

Please include:

- the affected version or commit (`tempest version` output, or a git commit),
- steps to reproduce, ideally a minimal proof of concept,
- the impact you believe it has, and
- whether a grain sandbox escape, an authentication or authorization boundary,
  or another issue is involved, and logs with any secrets removed.

Please do **not** include any of the following in a report, an attachment, or a
log:

- session keys or `<localstatedir>/sandstorm/session-key`,
- private keys or certificates' private keys (ACME account keys, TLS keys),
- secrets from the database `settings` table, `config.json`, or an env file,
- full database dumps or whole-server backups that contain the above.

Redact secrets; a description of the setup is enough.

## Scope

In scope:

- the Tempest server (`internal/server/`), including authentication, sessions,
  sharing links, named grants, organizations, API tokens and public sites,
- the sandbox launcher and its sandboxing (namespaces, mounts, seccomp,
  capabilities, cgroups, disk quotas) under `c/` and `internal/server/main/`,
- backup/restore, update verification and the release-signing path,
- the wasm shell's handling of app-provided content.

Out of scope:

- bugs in the applications (grains) themselves; report those to the app's
  vendor or upstream Sandstorm,
- kernel bugs in Linux namespaces, seccomp or cgroups themselves (though a
  documented Tempest-side mitigation gap is in scope),
- self-hosted misconfiguration that is already documented as an accepted risk
  in [doc/hardening.md](doc/hardening.md) — check that page and its
  "Accepted risks" section first,
- denial of service from an authenticated user against their own grains or
  account.

## What to expect

We aim to acknowledge a report within 3 business days and to agree a
disclosure timeline with you. Our target is a coordinated fix and disclosure
within 90 days of the report; if a fix takes longer we will keep you updated
and agree an extension. Fixes and credit are coordinated with the reporter.
There is no bug bounty program; we cannot promise payment.

Known non-issues and accepted risks are documented in
[doc/hardening.md](doc/hardening.md), so please check there before reporting.

Thank you for helping keep Tempest and its users safe.
