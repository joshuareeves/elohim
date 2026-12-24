# Spec m2/accounts-and-sessions

**Status:** Done · **Milestone:** M2 · **Depends on:** [m2/hub-tls](hub-tls.md) · [M2 index](README.md)

The hub gets users. The first admin is created with a token from the hub's log, people sign in with a password, and every API operation checks a permission. It ends in a hub that shows nothing and does nothing for a caller who isn't signed in, and whose audit log names who did what.

## Decisions

**Agreed by the owner on 2026-12-21,** as one spec although it has more than 15 ACs: most of it only makes sense together, and tasks keep the diffs small.

- **Scope:** accounts, passwords, sessions, roles and permissions. The second factor is the next spec, [m2/second-factor](second-factor.md). Managing other users comes with `m2/access-screens`; until then the first admin is the only account a person can create, and tests cover the other roles.
- **The first admin needs a setup token** ([ARCHITECTURE §9.7](../../ARCHITECTURE.md#97-the-hubs-own-tls)). While the hub has no users, it logs a new token at each start, valid for one hour. This includes a hub from M1, which keeps its data. `m2/first-run-setup` later builds the full flow around this step.
- **Passwords:** argon2id from `x/crypto`, with its parameters stored beside each hash so they can be raised later. At least 15 characters, at most 128, and no rules about kinds of characters.
- **Sessions live in SQLite,** which holds only a hash of the token. A session ends 24 hours after its last use, and 14 days after sign-in at the latest (decided by the owner, 2026-12-21). A page left open doesn't count as use, so a forgotten tab signs out.
- **Permissions, not roles, guard operations.** Each operation names one permission, and each role is a fixed set of them. An operation without one is refused, so forgetting it can't open anything.

| Permission | Operations | Viewer | Operator | Admin |
|---|---|---|---|---|
| Read | every `GET`, and the live channel | yes | yes | yes |
| Own account | sign out, change one's own password | yes | yes | yes |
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
  - **a** Users, password hashing, sessions and the first admin, in the hub and the API: ACs 1, 3 and 4, the hub's part of AC 2, the times of AC 6, the bound on hashing in AC 7, and the operation that says who is signed in.
  - **b** Signing in and out, the login limits (also for setup) and changing the password, in the hub and the API: ACs 5, 7 and 8, the first sentence of AC 4, the rest of AC 6 except the live channels, and what AC 15 says about these actions.
  - **c** The command `login allow`: AC 9.
  - **d** The field in Settings, and the docs: AC 18. It runs beside task a.
  - **e** The setup and sign-in pages, the end of a session in the UI, the user in the app shell, and browser tests that sign in: ACs 2, 13 and 14.
  - **f** A permission for every operation, the live channel tied to its session, and users in the audit log: ACs 10, 11, 15 and 17, and the live channels of AC 6.
  - **g** What a role can't do in the UI, and the search of all output for secrets: ACs 12 and 16.
  - **h** A limit on open database connections: the part of AC 7 that says that attempts can't use up the hub's memory. Found while building task a, and built beside its review.
  - **i** A limit on open connections to the hub: AC 19. Found while building task h, which leaves it open, and built beside the others.
  - **In sequence** except d and h: a, b, c, e, f, g.

- **Settled before building tasks a to c (ACs 1–9, part of 15)** *(pre-build question pass, 2026-12-22)*:
  - **Use of a session** is a request with the header `Elohim-User-Present: true`, which the UI adds to every call when there was a key press, click, touch or scroll in the last minute. A request without it is answered but doesn't extend the session. Open pages send many requests by themselves, also from hidden tabs, and a forgotten mark then signs out too early, which gets noticed, instead of never. The hub writes the time of last use at most once a minute. A page that is only looked at for 24 hours signs out.
  - **The wait per username:** the fifth failure starts a wait of 1 minute, and each failure after it the next: 2, 4, 8, 15, 15 minutes. The count is forgotten one hour after the last failure. That leaves fewer than 200 guesses a day.
  - **The limit per address** is a sliding window of 15 minutes. If both waits apply, the answer gives the longer one.
  - **An attempt during a wait** is neither hashed nor counted. **A success clears no count:** otherwise a wait that ends early would show that the username exists, and an account of one's own would reset the address's count between guesses.
  - **An attempt counts as a failure from before the hashing,** and that is taken back if the password is right, so that guesses sent at once can't get past the limit. One that the client cancels still counts. The five failures under `login allow` work the same way.
  - **The counts are in memory,** for usernames that exist and those that don't alike, by a hash of the name, since people type passwords there. The number of entries is capped. A restart ends all waits, which nobody can cause from outside.
  - **Per address means per /64 network for IPv6,** where one device can use any number of addresses. The devices of a home network then share one count over IPv6. `login allow` is for the one address that the sign-in page names, and gets past the network's wait too.
  - **Addresses are compared** as the hub records them: an IPv4 address in IPv6 form as IPv4, without a zone.
  - **Changing the password** waits only after wrong current passwords typed for a change by that user, by the same steps, since open sessions aren't affected by the login limits. Otherwise a stranger who keeps a username waiting could also keep its owner from changing the password. Those failures count towards the username and the address too.
  - **Setup** has only the limit per address. The token is checked first, in constant time, and the password is hashed only if it's right. A right token with a username or password that breaks the rules is a 400 with the fields, uses up nothing and isn't a failure. `login allow` doesn't cover setup. The error for a wrong or expired token says that restarting the hub gives a new one. With a user, setup answers 409.
  - **The setup token** is logged as a warning, so that `ELOHIM_LOG_LEVEL=warn` doesn't hide it. Its hash is only in memory.
  - **Races:** the user of a setup is stored on the condition that there is none, in a transaction that begins with a write. Creating a session and changing a password each check in their transaction that the user's hash is still the one that was verified, so that a sign-in with the old password can't outlive the change.
  - **Refusals:** a wrong current password is a 400 with the field, and a failed sign-in is a 400 without one, since the hub doesn't say which part was wrong. Neither is ever a 401, which means that the session is over. A wait is a 429 with `Retry-After` and a problem type of its own that has the seconds and, at sign-in, the caller's address. A full queue for hashing is a 503 with a short `Retry-After`; it doesn't count as a failure.
  - **Hashing:** argon2id with 64 MiB, 3 passes and 4 lanes (the second recommendation of RFC 9106), so about 128 MiB for two at once. Eight more may wait. Tests may use cheaper ones. Setup and password changes use the same two places.
  - **Usernames:** 1 to 64 ASCII letters, digits, `.`, `_` and `-`, unique without regard to case, shown as typed at setup. At sign-in, any other name is an unknown one.
  - **Passwords:** the length is in Unicode code points, nothing is trimmed, and they are normalized to NFC so that an accented letter is the same from every system. This makes `golang.org/x/text` a direct dependency. At sign-in, one that is too long is a wrong one, with the same work done.
  - **Closing the browser doesn't sign out** (decided by the owner, 2026-12-22). The cookie has a `Max-Age` of 14 days, as long as a session can last, and the hub's two times decide.
  - **The cookie** is named with the `__Host-` prefix and has `Path=/`, since browsers share cookies between the ports of one name. Only signing out clears it, never a 401: a late answer to an old session must not delete a new one's cookie.
  - **A session has a random ID of its own,** beside the hash of its token. The audit log names that ID. Signing in ends the session that the request came with. Sessions that have run out are deleted.
  - **Who is signed in** is an operation of its own, with the user's ID, name and role; without a session it answers 401, like the rest.
  - **Audit:** every checked failure gets an entry. A refused attempt gets none, since the log is kept forever; instead, one entry says when a username, if it exists, or an address begins to wait. The hub's log follows the same rule. A failed sign-in has the actor `anonymous`, with the user as its target if there is one. Failed setups are recorded too. A sign-in whose entry can't be written fails.
  - **`login allow`** follows the rules of [`tls reset`](hub-tls.md): it creates and migrates nothing, and refuses a database of another version. It doesn't need the master key. Flags may stand before or after the address. Running it again starts afresh. Any successful sign-in from the address ends it. Failures under it still count towards both limits. Every attempt that would have had to wait without it says so in its audit entry. Its actor is `system`.

- **Settled while building task a** *(2026-12-22)*:
  - **A wrong or expired setup token** is a 400 at `/token`, like a wrong current password. A setup that is refused because there is a user isn't audited, or anyone could fill the log with it.
  - **A successful setup** has one audit entry, `setup.completed`, with the new user as its actor and the session's ID. A failed one is `setup.failed`.
  - **Database connections are limited too** (task h). Each request that reads a database could open a connection of its own, without a limit, and clients that cancel made these pile up: 100 of them took the hub to several gigabytes in seconds, with or without passwords. Setup, signing in and the lookup of a session all read the database before anyone is signed in, so closing the API wouldn't end it.

- **Settled before building task e (ACs 2, 13, 14)** *(pre-build question pass, 2026-12-22)*:
  - **Opening the app counts as use** (decided by the owner, 2026-12-22), so that a daily look at a page keeps the user signed in. Loading a page counts if the tab is visible and it isn't a reload, so a forgotten tab and a page that reloads itself still don't. A browser that opens its tabs again at its start may count too.
  - **Unsaved changes are lost when a session ends** (decided by the owner, 2026-12-22), and the sign-in page says so. Keeping them would need a way to restore them in every form, and would keep data that has to go away. To be looked at again with the compose editor in M4.
  - **A new password is typed twice** (decided by the owner, 2026-12-22), at setup and when changing it, in a second field "Repeat password". Only the page compares the two; the API takes the password once. Setup signs in at once, so a typo would show only at the next sign-in, and there is no way to reset a password before `m2/second-factor`.
  - **The user's account** (decided by the owner, 2026-12-22): a person icon at the bottom of the rail, with the name and role beside it when the rail is expanded, opens a menu with the name, the role, "Your account" and "Sign out". "Your account" is a page of its own at `/account`, not a part of Settings, which is about the hub. For now it has one card, "Change password", a form with its own button and not the Save bar. The second factor, recovery codes, the user's sessions and preferences go there when they come. ARCHITECTURE §12 and the style guide get a line on this.
  - **Sign-in and setup show in place of the app shell,** at whatever address was opened. The address doesn't change, so there is no parameter with an address in it to abuse, and signing in, Back and a reload need nothing more. "The page's data goes away" means that the shell is unmounted, and that the query client and the live channel are made anew for each session. An install bundle, which holds a token, goes too.
  - **Only the operation that says who is signed in decides that a session has ended.** The app asks it at the start, every minute while the tab is visible, when the tab becomes visible or comes back from the browser's memory, after any 401, when the live channel drops, and when another tab says that someone signed in or out. If it answers with a user after a 401, reads are fetched again, and a write says that it wasn't saved. No write is ever repeated by itself. An answer from before a sign-in or a sign-out is ignored.
  - **Somebody else signed in in another tab:** the tab drops everything, as at the end of a session, and starts again as the new user. The same user: it carries on. A tab with the sign-in page goes on to its address by itself.
  - **A hub that can't be reached isn't the end of a session.** Only a 401 is. At the start there is a page of its own in the same layout, with the reason and Retry, which also tries by itself every few seconds. Later the shell stays, as today. The order at the start is who is signed in, and after a 401 whether setup is needed.
  - **A page that the browser brings back from its memory** is hidden until the hub has said who is signed in, so that nobody sees the page of a user who has signed out. If it is the same user, it shows again as it was.
  - **While the app waits for its first answer,** it shows nothing, and after a second a page that says that it connects to the hub.
  - **"Sign in" stays enabled during a wait,** or `login allow` would be of no use, and another username may have no wait. The text under the password counts down and ends with "You can try again now." Nothing is sent by itself, and what was typed stays.
  - **A failed sign-in** says under the password that the username or the password is wrong. A 503 says that the hub is busy and to try again in a few seconds.
  - **Signing out** first goes to the Overview, so that a page with unsaved changes or an install bundle asks as usual. If the hub can't be reached, the page says that the user is still signed in.
  - **`Elohim-User-Present`** is added in the one API client. Key presses, pointer presses, touch moves and the mouse wheel count, and only real ones. `scroll` events don't: a page that grows causes them too. The first activity after a minute without a request asks who is signed in, so that somebody at work on a page that sends nothing counts too.
  - **Forms:** real forms with a submit button, and the `name` and `autocomplete` values that password managers go by. No `maxlength`, which would cut a pasted password. The length is a hint from the start and an error only after submitting. The setup page says that the token is in the hub's log, is valid for an hour, and that a restart gives a new one.
  - **Focus and screen readers:** the focus is on the first field, after an error on the field it's about, and after signing in on the page's heading. Why the sign-in page shows is announced, as are the start and the end of a wait, not each second. The tab's title doesn't name the page behind.
  - **Setup finished elsewhere:** the sign-in page says that the hub is set up already, and that someone else did it if it wasn't the user.
  - **Narrow** means below 768px, where the page frame changes too.
  - **Browser tests:** the shared hub is set up once, and its session is used by all tests. Each hub of a test's own is set up over the API. Tests that sign out, change the password or fail on purpose have a hub of their own. A 401 from the question who is signed in is the one console error that is allowed.
  - **The dev server:** its browser test signs in and reloads, which shows whether the browser keeps a `__Host-` cookie from `http://localhost`. If not, the proxy renames the cookie, in development only.

- **Settled before building tasks f and g (ACs 10–12, 15–17, the live channels of AC 6)** *(pre-build question pass, 2026-12-22)*:
  - **Permissions are one table in Go,** from each route to its permission or "public". Every handler is wrapped with its check when it is registered, the live channel's too. A route that isn't in the table refuses everyone, an Admin too, and is logged as an error.
  - **The order of the checks:** `Host` (403), the declared size of the body (413), cross-origin (403), session (401), unknown path or method (404, 405), permission (403), parameters and body (400, 413), then the operation. So without a session everything under `/api/` that isn't public is a 401, and nothing of a body is read for a caller who may not send it. `HEAD` follows its `GET`. Two exceptions: a path that isn't in its plain form is a 404 before the session is checked, the same for every such path. And whether a capability needs more than Read shows only once its request has been read, so a malformed one is a 400 before the 403.
  - **Read-only capabilities need only Read,** since a Viewer sees everything: panels run them by themselves to show data. The module registry refuses any other to a caller without "Operate machines", before it checks or sends anything. One that isn't declared counts as not read-only. The word is the agent's, but a hostile one can only mislabel what runs on its own machine. In the UI, forms and header actions always need "Operate machines", because a screen's declaration doesn't say which of theirs are read-only.
  - **The answer that says who is signed in lists the user's permissions,** as do those of setup and sign-in. The UI asks for a permission, never for a role, which it only shows and names in reasons. It ignores a permission that it doesn't know, so that a tab stays usable after an update of the hub.
  - **A live channel** is closed at once when its session is ended by an action in the hub. Its session is also looked up every 30 seconds, never as a use, for one that runs out or is ended by another process, and once more right after the channel is registered. The close code is 4401, in `api/live.schema.json`. After it, and after a connection that never opened, the UI asks who is signed in before it reconnects.
  - **What the UI does for a role that can't:** controls are disabled, with the role as the reason, before any other reason (style guide §5). Links that lead to a page for creating something become disabled buttons, and that page, opened by its address, says why, without a form. If the role changes while such a page is open, its form goes, with what was typed. Forms show the stored values, disabled, with one line above. Navigation and reading stay the same. The style guide gets a line on this.
  - **Retry on a failed module** stays with "Manage machines", since it saves the module's settings. To be looked at again with M4, when Operators get to restart things.
  - **The audit log's actor:** the caller (user, session and address) is an explicit parameter in place of the address, so it can't go missing unnoticed. An operation without one fails. The user is the actor of everything that their request changes directly; what follows later, and commands on the host, stay `system`; `anonymous` is left for failed sign-ins and setups. Old entries stay as they are.
  - **A 403** gets no audit entry, but a line in the hub's log with the user, the session, the route and the missing permission. *(Changed by [m2/hub-image](hub-image.md), ACs 3 and 4: the hub's log has the user's ID and not the username.)*
  - **The search for secrets** (AC 16) runs the real program at the level `debug` and covers both of its output streams, the commands, every answer with its headers, every live message, `audit.db`, `metrics.db`, and `elohim.db` with its snapshots for passwords and tokens. In a browser it covers the address, the storage and the console. The cookie's header in an answer that starts a session is the one exception. It includes a password typed as the username, also in the form the login limits make of it, as the setup token, and in a malformed body, of which not even one character is logged; not one that a client puts in a URL, or sends as the name of a field or a topic, which the hub repeats only to its sender. It fails if a route was never called, an expected audit action is missing or no live message came, and it finds each secret where it belongs, so that it can't pass by looking at nothing. *(Changed by [m2/hub-image](hub-image.md), ACs 3 and 4: a password in a URL isn't logged either.)*
  - **Tests** get a Viewer and an Operator from a test-only package. The expected results of every operation with every role are written out by hand, not taken from the hub's table.
  - **`GET /api/v1/version` is closed too.** Probes use `GET /api/v1/setup`.
  - **Every answer under `/api/` has `Cache-Control: no-store`,** so that nothing stays in a browser after signing out.
  - **The texts that say M1 has no authentication** go with the warning of AC 17, as does the one on a host's page that a module's settings can be set through the API. The check of `Host` stays as it is.

  - **The size of a body** follows from the table too: 16 KiB for a public route, 1 MiB for the others, in place of task i's list of paths. A test sends a body without a session to every route that isn't public and checks that it's refused before anything of it is read.
  - **The test that runs every operation with one database connection** (task h) fails for a route in the table that it never called. Until then, each task adds its own operations to it.
- **Settled while building task c (AC 9)** *(2026-12-22)*:
  - **An attempt that skips a wait** counts for the username and the address only once it has failed or was given up, not from before the hashing. Otherwise a caller at another address sees the wait get longer and shorter again, which says that the username exists and that its owner has just signed in. The allowance's own five count from before the hashing, so no more than five guesses get through at once.
  - **A failure under an allowance** makes the wait longer for everyone, as before. Someone who keeps asking can see that an attempt was let through, but not whether the username exists, since it looks the same for one that doesn't.
  - **All failures from the address count for the five,** also one that had no wait to skip, as any success ends the allowance.
  - **A given-up attempt that counted for an allowance** gets a `sign_in.failed` entry with the detail `clientGone`, also if it had no wait to skip, or nothing would say what used the allowance up. Without an allowance, a given-up attempt gets none, since nothing was checked.
- **Settled before building task i (AC 19)** *(pre-build question pass, 2026-12-22)*:
  - **The limits** are constants: 64 connections for each address and 260 in total. They were to be 100 and 500, and lower if the hub's peak passed 512 MiB in the measurements, which it did. A browser has one connection and one more for each tab's live channel, so two people with 30 tabs each behind one address fit. The total is more than four times the other, since one machine can have an IPv4 address and several IPv6 networks.
  - **Accepted risk** (by the owner, 2026-12-22): someone on the internal network with five or more addresses can take all 260 places, or keep the processors busy with handshakes, and so keep others from connecting for as long as they keep it up. Open connections go on, the hub keeps monitoring its machines, nothing is lost or exposed, and the log names an address to block. A limit on how often an address may connect would also refuse real users, for example a browser that opens many tabs again at once.
  - **Accepted risk, the queue for hashing** (by the owner, 2026-12-22): someone on the internal network with hundreds of addresses can keep the queue of AC 7 full, so that others get a 503 when signing in. Measured in task b: 248 addresses stopped almost every other sign-in for four minutes, and about 820 could do it for good. `login allow` doesn't help, since it skips the waits and not the queue. Whoever is signed in carries on. It has the effect of the risk above and needs far more addresses, so a place of its own for `login allow` wouldn't stop an attacker.
  - **A place is taken** when a connection is accepted and freed once, when it is closed, so an open live channel counts for as long as it lasts. A connection above a limit is closed at once and doesn't wait.
  - **One connection** may have 8 requests at a time over HTTP/2, and 16 KiB of headers for each (32 of both before the measurements). A browser queues the rest itself; over HTTP/1.1 it would send six at a time. The headers aren't smaller, since a browser also sends the cookies of other apps on the same host name. The bodies of setup and sign-in are limited to 16 KiB. From the measurements, each of which it takes to stay below 512 MiB: at most 100 header values, HTTP/2 frames of 16 KiB, 64 KiB of unread bodies for a connection, and the UI's files sent in pieces of 4 KiB, always whole (a request for ranges gets the whole file). A path that isn't in its plain form (`//`, `/./`, `/../`) gets a 404, not a redirect, since a redirect repeats the query several times over. So `//evil.example/hosts`, which isn't an address in the app, never gets to the sign-in page of AC 13.
  - **The hub tells Go's garbage collector to stay below 400 MiB** if it can, unless `GOMEMLIMIT` is set. Without that, a client that keeps replacing its requests took the hub to 1.4 GiB from five addresses, although little of it was in use. With all limits, the highest peak was 457 MiB, from clients that never read, send trailers, and leave thousands of control frames unanswered. The hub normally uses far less, about 31 MiB when idle; one that really needs more still gets it, and spends processor time on collecting.
  - **Loopback isn't exempt,** and there is no exception for a proxy, since the hub is never behind one (ARCHITECTURE §9.7).
  - **The live channel's cap of 256** stays one pool. m1/ui-shell planned one per session; the limit for each address replaces that, and from task f on only signed-in users have a live channel.
  - **No write timeout,** and no closing of old connections to make room: a request a minute holds a place just as well, and a flood would push out real users.
  - **The log** gets a warning at most once a minute, the first at once, with how many were closed since the last one, which limit it was, and the address with the most open connections, with their number. That is one to block; the latest address that was refused can be a victim's, since whoever holds every place is never refused. What is closed after a warning is counted in the next one, whenever that comes. No audit entry.
  - **An address** is counted by the function that task b has for the login limits.
- **Settled before building task d (AC 18)** *(pre-build question pass, 2026-12-22)*:
  - **The field** (decided by the owner, 2026-12-22) is a text field of several lines, labelled "Redirect servers", with one server per line, right after the release files URL. It waits for Save like the others.
    - Left empty, it allows no other server. It never means the default, as an emptied field does elsewhere.
    - The button "Use the default" under it fills in the default list, and Save stores it. While the field shows the default, the button is disabled, with the reason.
    - Its hint says what the list is for, that empty allows no other, that install commands made earlier keep the old list, and to add only servers that one knows, since the hub and the hosts connect to them.
    - The default stands in the screen's declaration, and a test compares it with the hub's.
    - The style guide gets a line on fields that hold a list.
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

### Connections

19. The hub has a limit on open connections, in total and for each address (IPv6 per /64, as for sign-ins). One above a limit is closed before the TLS handshake. What one connection can make the hub hold is limited too. So clients without a session can't use up the hub's memory, and one address can't take every connection. *(Added 2026-12-22, from the measurements of task h.)*

## Out of scope

- TOTP, recovery codes and resetting a forgotten password (`m2/second-factor`).
- TLS, passkeys and step-up, and with them the actions that need step-up.
- Creating, changing and removing other users, listing sessions, login policy, and viewing the audit log (`m2/access-screens`).
- A long-lived, read-only session for a wall display ([ARCHITECTURE §16](../../ARCHITECTURE.md#16-roadmap), Later).
- API tokens for the CLI and integrations, custom roles, and permissions per group of machines.
