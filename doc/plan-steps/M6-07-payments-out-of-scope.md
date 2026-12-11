# M6-07 - Payments and paid apps (OUT OF SCOPE)

Milestone: M6 - Advanced/optional platform
Plan item: M6.7
Status: **out of scope** (plan section 8, decision 8)
Size: scope marker (no implementation work)
Depends on: nothing
Blocks: nothing

## Why this file exists

The plan lists payments/paid apps as M6.7 and immediately marks them out of
scope. This file makes that explicit so nobody starts it, and records what would
be involved if the goal changes from "self-hosted replacement" to "hosted
service parity".

## What is out of scope

- Paid app licensing and the app-market payment flow.
- Sandstorm Oasis / Blackrock managed hosting, cluster orchestration, and
  billing.
- The hosted app market service and Sandcats dynamic DNS.
- The proprietary installer's hosted registration flow.

## What Tempest does instead

- Apps are installed from `.spk` files or an index (`M6-01`); there is no
  purchase step.
- TLS is the operator's responsibility (`M5-06`), with ACME as a convenience.
- Multi-tenancy is per-server; there is no cluster mode.

## If this is ever scheduled

The minimum viable design would need: an entitlement table keyed by app id and
account, a license token delivered to the app at session start (the manifest
already has a place for app-specific data), a payment provider integration, and
refund/revocation semantics. That is a product decision, not an engineering
one - do not start it from this file.

## Definition of done

Nothing to implement. If a future plan includes payments, replace this file
with a real step.
