# Spec m2/accounts-and-sessions

**Status:** In build · **Milestone:** M2 · **Depends on:** [m2/hub-tls](hub-tls.md) · [M2 index](README.md)

The hub gets users. The first admin is created with a token from the hub's log, people sign in with a password, and every API operation checks a permission. It ends in a hub that shows nothing and does nothing for a caller who isn't signed in, and whose audit log names who did what.

## Decisions

**Agreed by the owner on 2026-12-21,** as one spec although it has more than 15 ACs: most of it only makes sense together, and tasks keep the diffs small.

- **Scope:** accounts, passwords, sessions, roles and permissions. The second factor is the next spec, [m2/second-factor](README.md). Managing other users comes with `m2/access-screens`; until then the first admin is the only account a person can create, and tests cover the other roles.
- **The first admin needs a setup token** ([ARCHITECTURE §9.7](../../ARCHITECTURE.md#97-the-hubs-own-tls)). While the hub has no users, it logs a new token at each start, valid for one hour. This includes a hub from M1, which keeps its data. `m2/first-run-setup` later builds the full flow around this step.
- **Passwords:** argon2id from `x/crypto`, with its parameters stored beside each hash so they can be raised later. At least 15 characters, at most 128, and no rules about kinds of characters.
- **Sessions live in SQLite,** which holds only a hash of the token. A session ends 24 hours after its last request, and 14 days after sign-in at the latest (decided by the owner, 2026-12-21). A page left open doesn't count as use, so a forgotten tab signs out.
- **Permissions, not roles, guard operations.** Each operation names one permission, and each role is a fixed set of them. An operation without one is refused, so forgetting it can't open anything.

| Permission | Operations | Viewer | Operator | Admin |
|---|---|---|---|---|
| Read | every `GET`, and the live channel | yes | yes | yes |
| Operate machines | run a module's capability, update an agent | | yes | yes |
| Manage machines | add a machine, issue its token, change it, enable and configure its modules | | | yes |
| Manage the hub | zones, settings | | | yes |

- **What each role is for** (decided by the owner, 2026-12-21): a Viewer sees everything and changes nothing. An Operator works with what is set up: the operations above now, and Docker containers, reverse proxies and their certificates when M4 and M5 bring them. An Admin decides what is set up: machines, modules and plugins, settings.
- **Login limits slow guessing down, per username and per address** (decided by the owner, 2026-12-21). Five failures for one username, from any addresses, make that username wait one minute, doubling up to 15. An address gets at most 20 failures in 15 minutes over all usernames. A username that doesn't exist waits in the same way, so the wait gives nothing away. No account is locked until someone unlocks it. Sessions that are already open aren't affected.
- **The way past a wait is a command on the hub's host** (decided by the owner, 2026-12-21): `elohim-hub login allow <address>`. Someone who fails on purpose can keep a username waiting, and this gets its owner in.
  - For 2 minutes, sign-ins from that address skip both waits. That ends with the first successful sign-in, or after five failures. The password is still needed. The time is short because its user signs in right after the command, and can run it again.
  - It is a command of `elohim-hub`, like `tls reset` ([ARCHITECTURE §9.7](../../ARCHITECTURE.md#97-the-hubs-own-tls)), since `elohim` is a client of the API and would have to sign in first. It works on the hub's database while the hub runs, so it needs the same access to the data folder as the hub. Whoever has that already controls the hub.
  - The answer to a sign-in that has to wait names the caller's address as the hub sees it, which is the one to allow.
- **The cookie is always `Secure`,** since the hub only serves HTTPS ([m2/hub-tls](hub-tls.md)).
- **`releaseRedirectServers` becomes a field in Settings** (decided by the owner, 2026-12-21). So far only the API changes it, with a `curl` command that can't work once the API needs a session. Until API tokens exist, scripts can't use the API.
- **The pages outside the app shell** (layout chosen by the owner from pictures, 2026-12-21): a strip on the left in the `rail` grey with the logo and the name, about two fifths of the width, and the form beside it on the `page` grey, at most 280px wide. Sign-in, setup and later the second factor all use it.
  - On a narrow screen the strip becomes a bar above the form.
  - Under the password, a sign-in that has to wait says for how long and which address the hub sees. It doesn't name the command that gets past the wait, since anyone on the network can read the page.
  - The style guide gets a section on this when the pages are built.
- **Tasks.** The API stays open on `main` until task f closes it, so that every task leaves a working app; nothing is released in between.
  - **a** Users, password hashing, sessions and the first admin, in the hub and the API: ACs 1, 3 and 4, the hub's part of AC 2, the times of AC 6, and the bound on hashing in AC 7.
  - **b** Signing in and out, the login limits (also for setup) and changing the password, in the hub and the API: ACs 5, 7 and 8, the rest of AC 6 except the live channels, and what AC 15 says about these actions.
  - **c** The command `login allow`: AC 9.
  - **d** The field in Settings, and the docs: AC 18. It runs beside task a.
  - **e** The setup and sign-in pages, the end of a session in the UI, the user in the app shell, and browser tests that sign in: ACs 2, 13 and 14.
  - **f** A permission for every operation, the live channel tied to its session, and users in the audit log: ACs 10, 11, 15 and 17, and the live channels of AC 6.
  - **g** What a role can't do in the UI, and the search of all output for secrets: ACs 12 and 16.
  - **In sequence** except d: a, b, c, e, f, g.

- **Settled before building task d (AC 18)** *(pre-build question pass, 2026-12-22)*:
  - **Which messages name the field:** the banner in Settings, the failed update on a host's page, and both install scripts. The scripts stay ASCII, so they say "Settings, Agent distribution" without the arrow. The errors in the logs of the hub and the agent stay.
  - **The banner in Settings** for a refused redirect says that the hub's log names the server, that the right one, if it uses HTTPS, goes on the list, and that saving a changed list tries at once, as a changed URL does. It doesn't show the server's name: that would put text from the distribution point into the API. The explanation of "Verified" says that a changed list, too, isn't tried against a release that is already verified.
  - **The form gets the list field through an option of the core's stored forms,** beside `choices`. Modules don't get one, since the forms of the module contract have no lists. An empty list is a value, never "no value".
  - **The hub checks the entries, on Save.** Its error says which entry is wrong by its number and never quotes it. The page trims the lines and drops empty ones, and shows that cleaned list, so that the numbers fit.
  - **[updating-agents.md](../../updating-agents.md):** the table of failures goes by what the host's page says instead of the API's codes, and a test ties the two together. The section on a download server of one's own stays, rewritten for the field.
  - **`updateguide_test.go`** no longer runs a command. It checks that the guide has no `curl`, no API path and no `releaseRedirectServers`, and that it names the field as the screen does. AC 12 of [m2/hub-tls](hub-tls.md) is marked superseded in that part.

## Acceptance criteria

### First admin

1. While there are no users, each start logs a new setup token, 32 bytes from `crypto/rand`, which replaces the last one and expires after one hour. The hub stores only its hash.
2. While there are no users, the UI shows only the setup page, which asks for the token, a username and a password. Success creates an Admin and signs them in. A wrong and an expired token give the same error, and attempts are limited as in AC 7.
3. Once a user exists, setup is refused for good, also when two requests arrive at once: exactly one succeeds.

### Sign-in and sessions

4. Signing in with the right username and password creates a session. Its token is new for each sign-in, 32 bytes from `crypto/rand`, sent only as a cookie with `HttpOnly`, `SameSite=Strict`, no `Domain`, and `Secure`.
5. An unknown username and a wrong password can't be told apart, by answer or by the work done: the hub hashes in both cases.
6. A session ends when it is idle or too old (Decisions), at sign-out, and when its user changes their password, except the session that changed it. It is refused from the next request on, and its live channels are closed. The live channel alone doesn't keep a session from going idle.
7. The login limits hold as decided, with a 429 problem that says when to try again. At most two passwords are hashed at once, and only a small bounded number wait, so sign-in attempts can't use up the hub's memory.
8. A signed-in user can change their own password by giving the current one. Wrong attempts count towards the login limits.

9. `elohim-hub login allow <address>` works as decided while the hub runs: a sign-in from that address skips the waits, one from any other address doesn't, and it ends by time, by success and by failures. Something that isn't an IP address is refused with an error. The command is in the audit log, as is each sign-in that used it.

### Permissions

10. Without a valid session, every API operation and the live channel answer 401, except: whether setup is needed, setup, and sign-in. The files of the UI stay public and hold no data.
11. Every operation in `api/openapi.yaml` has a permission or is on that list of exceptions, and a test fails when a new one has neither. A role without the permission gets 403 and nothing happens. A test tries every operation with every role.
12. The UI hides or disables what the user's role can't do. The hub's check is the one that counts.

### UI

13. Without a session, any address in the app shows the sign-in page, and signing in continues to that address, never to another site. When a session ends while a page is open, the page's data goes away and the sign-in page appears.
14. The app shell shows who is signed in, with their role, changing the password, and signing out.

### Audit and logging

15. Entries that M1 recorded as `anonymous` now name the user, their session and address. Setup, sign-in, failed sign-in, sign-out and password changes are recorded too. A failed sign-in names the user only if that username exists, because people type passwords into the wrong field.
16. No log line, error, answer or audit entry holds a password, a session token or a hash of either. The setup token appears only in the one log line that announces it. A test searches all output for them.
17. The warning for listening on a network address is gone, since the hub now has sign-in and HTTPS.

### Settings

18. Settings → Agent distribution shows the servers that a release download may be redirected to, and an Admin can change the list or go back to the default. It checks entries as the API does. The `curl` command and what else [updating-agents.md](../../updating-agents.md) says about the API are gone, and the message about a refused redirect names the field.

## Out of scope

- TOTP, recovery codes and resetting a forgotten password (`m2/second-factor`).
- TLS, passkeys and step-up, and with them the actions that need step-up.
- Creating, changing and removing other users, listing sessions, login policy, and viewing the audit log (`m2/access-screens`).
- A long-lived, read-only session for a wall display ([ARCHITECTURE §16](../../ARCHITECTURE.md#16-roadmap), Later).
- API tokens for the CLI and integrations, custom roles, and permissions per group of machines.
