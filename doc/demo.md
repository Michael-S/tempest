# Demo mode

Demo mode runs a public, resettable instance: user data is deleted on a
schedule, a banner says so, and email is disabled. It is off by default and must
be enabled explicitly.

## Enable it

Put these in `/opt/tempest/tempest.conf` and restart the service (the CLI's
`/admin/settings` page can edit the live-editable ones):

```sh
DEMO_MODE=true
DEMO_RESET_INTERVAL=24h
DEMO_BANNER_TEXT=Try the apps; everything is wiped regularly.
DEMO_KEEP_ACCOUNTS=id_account_or_handle,alice@example.com
DEMO_RESET_APPS=false
```

| Setting | Restart? | Effect |
|---|---|---|
| `DEMO_MODE` | yes | Starts the reset job and shows the banner. Logs `DEMO MODE ENABLED: all user data will be reset periodically` at startup. |
| `DEMO_RESET_INTERVAL` | yes | Go duration between resets (default `24h`). An invalid or non-positive value disables resets and logs an error. |
| `DEMO_BANNER_TEXT` | no | Extra text shown in the shell, `/login/dev`, and `/signup/{token}`, alongside the "This instance resets every N ..." notice. |
| `DEMO_KEEP_ACCOUNTS` | no | Comma-separated account ids, handles, or email addresses to keep; matching is case-insensitive. |
| `DEMO_RESET_APPS` | no | When true, also removes installed app packages. When false (default), packages stay and are made global so the demo always has apps to try. |

## What a reset does

Each reset runs in one database transaction and then removes container data on
disk:

- **Keeps** accounts that had the `admin` role when the server started (a
  startup snapshot; an admin promoted later is not in the snapshot unless
  listed in `DEMO_KEEP_ACCOUNTS`), plus every account matching
  `DEMO_KEEP_ACCOUNTS` regardless of role.
- **Deletes** all grains (stops containers and purges their directories),
  all sessions, all activity rows, all invite rows, and every other account.
- **Packages:** keeps them by default, clearing ownership so they remain visible
  globally; deletes package rows and `apps/<id>` directories when
  `DEMO_RESET_APPS=true`.
- **Email is disabled everywhere** while demo mode is on: app email sending,
  invite emails, digest notifications, admin SMTP tests, and email login links
  refuse or drop instead of contacting a relay.
- **Guest identities** still count against the per-IP anonymous-account limit
  and non-kept guest accounts are deleted on reset.

The database transaction commits first; container stops, grain directory
removal, and package directory removal happen after it. A second concurrent
reset logs a skip rather than overlapping.

## Backup lock

`tempest backup` holds an `flock` on `<sandstormDir>/backup.lock` for the whole
backup. The demo reset tries the same lock without blocking: if a backup is
running, the reset logs a skip and tries again at the next interval. A backup
started during a reset waits for the lock to be released. The lock is released
by the kernel if a process dies.

## Banner and login pages

When demo mode is on, the shell shows the banner and reset notice, and the dev
login and signup pages render the same notice. The `Sessions` capability
carries the banner text and formatted interval to the shell (`demoBannerText`,
`demoResetInterval`).

## Safety

Demo mode is destructive. Keep `DEMO_MODE=false` in production, make the
service data directory separate from any durable deployment, and take a backup
before changing demo settings if the instance has data you care about.