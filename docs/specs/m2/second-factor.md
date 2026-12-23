# Spec m2/second-factor

**Status:** Done · **Milestone:** M2 · **Depends on:** [m2/accounts-and-sessions](accounts-and-sessions.md) · [M2 index](README.md)

Signing in takes a second step: a code from an authenticator app, or a recovery code. It ends in a hub that a stolen password alone doesn't open, and that its owner can always get back into from the hub's host.

## Decisions

**Agreed by the owner on 2026-12-22.**

- **Who needs one:** Admins and Operators must have a second factor, Viewers may. The later step-up for terminals and secrets needs one anyway ([ARCHITECTURE §9.1](../../ARCHITECTURE.md#91-authentication-and-authorization)). With `m2/passkeys-and-step-up`, a passkey counts as the second factor. The login policy in `m2/access-screens` can then change the rule per role.
- **What it doesn't stop:** a fake sign-in page that passes a code on at once. Passkeys do.
- **An unfinished sign-in** is what the right password gives while a step is still missing. It has a cookie of its own, which opens nothing but these steps, in this order:

| Step | When | Time |
|---|---|---|
| Enter a code | the user has a second factor | 5 minutes from the password |
| Choose a new password | the password was a temporary one | 30 minutes from the password |
| Set up the second factor | an Admin or Operator without one | 30 minutes from the password |

- **The session begins after the last step.** So an Admin or Operator never has a session without a second factor. When the time is over, sign-in starts at the password again.
- **The first setup** creates the account and goes straight on to setting up the second factor. Until that is done, the password alone is enough to add one. That was accepted: if someone else does it first, the owner notices at the next sign-in, and a command on the host undoes it.
- **A hub that already has its admin:** the update that brings this ends all open sessions once. The next sign-in leads to setting up the second factor.
- **No "trust this browser".** A session lasts up to 14 days, so a code is needed about as often as the password.
- **Codes** are the kind that every authenticator app supports: SHA-1, 6 digits, 30 seconds. The code before and the one after the current one are accepted too, for clocks that are slightly off. Each works once: the hub remembers the time step of the last one used, and accepts only later ones.
- **Wrong codes have a count of their own per user,** for the app's codes and recovery codes together, at sign-in and on the account page. The fifth starts a wait of 1 minute, which doubles with each one after it, up to 1 hour. Only a right code clears the count. Failed passwords don't add to it, so a stranger can't block this step. Wrong codes also count for the limit per address.
  - **Accepted risk:** someone who has the password and keeps guessing codes for a year gets one right with a chance of 2 to 3%. Each guess is in the audit log, and changing the password ends it.
- **`login allow`** skips the waits of both steps. It ends when the whole sign-in succeeds, or after five failures of either kind.
- **Recovery codes:** ten, each good once in place of a code from the app. The password is still needed. Each has 16 letters and digits (80 random bits) in groups of four, typed with or without dashes and in any case. The hub stores only a SHA-256 hash of each, which is enough at that length.
  - They are shown once, when the first code from the app was right, with Copy and Download. The second factor is on by then. The page says that the codes won't be shown again and that new ones have to be made if they are lost. There is no box to tick.
  - The account page says how many are left, and warns from three down. After a sign-in with one, the app says so too, and suggests replacing the authenticator if the phone is gone.
- **The account page** changes the second factor:

| Action | Needs | Ends the user's other sessions |
|---|---|---|
| Replace the authenticator; the recovery codes stay | a code, from the app or a recovery code | yes |
| Make ten new recovery codes, which cancels the old ones | the same | no |
| Turn it off (Viewers only) | the same | yes |
| Turn it on (Viewers) | the current password | yes |
| Change the password | the current password, as before | yes, as before |

- **The authenticator's secret** is in the vault, encrypted with the master key.
- **The way back in** is two commands on the hub's host, each for the part that was lost, so that the other one still protects the account:
  - `elohim-hub login reset-second-factor <username>` removes the authenticator and the recovery codes.
  - `elohim-hub login reset-password <username>` prints a temporary password that is valid for one hour. The old one stops working at once. Signing in with it takes a code as usual, and then a new password.
  - Both work for every role, end all the user's sessions and unfinished sign-ins, and follow the rules of `login allow`: they work while the hub runs, create and migrate nothing, and don't need the master key. A username that doesn't exist gives an error that lists those that do.
  - The sign-in page has no "Forgot password?": the hub can't send email, and anyone on the network can read that page.
- **One spec,** built in five tasks. A second factor without a way back in can't be released.
- **`pquerna/otp`** makes and checks the codes. The hub takes only six digits and compares time steps itself, since a library that ignores spaces can let a used code through again. The app draws the QR code itself, so the content security policy stays as it is.
- **A reload stays at the same step,** and shows the same QR code and key. A phone's browser may reload the page while its user is in the authenticator app.
- **A wrong code's message** says that the code is wrong or was used already, and to check that the clocks of the phone and the hub are right. During a wait it also says that somebody else may know the password.
- **The commands print a hint at `login allow`,** since whoever forgot a password has often failed five times by then, and a wait doesn't end with a reset.
- **A page for users** on getting back in comes with `m2/backup-and-upgrade`.
- **Tasks,** in sequence:
  - **a** The second factor in the hub and the API: codes, recovery codes, their count, the unfinished sign-in, the account's operations. Nobody has to have one yet.
  - **b** The pages for it: the steps after the password and the account page.
  - **c** It becomes required, also at the first setup, and the update ends open sessions.
  - **d** The two commands, and the step for a new password.
  - **e** The search of all output for the new secrets.

**Decided by the owner after the question pass** *(2026-12-22)*:

- **On the account page the proof comes first:** a code (or, to turn it on, the password), then the QR code, then the first code from the new app. Each step asks for one thing. It all happens inside the card on `/account`. The setup belongs to the session, lasts 30 minutes, survives a reload, and is replaced by starting again. Cancel ends it in the hub too, so that nobody at the same browser can finish it without a proof of their own. The other sessions end only when the first code is right. A recovery code used as the proof is spent, also if the user then gives up.
- **Each step of signing in** shows who is signing in, and has a text button "Start over", which ends the unfinished sign-in in the hub too.
- **The recovery codes stay on the screen until Continue,** also when the user changes tabs to save them. Only the end of the session or another user takes them away. Leaving the page asks nothing; the sentence about it stands above the codes.
- **If the answer with the recovery codes doesn't arrive,** the page says that the second factor may be on, and to make new codes on the account page after signing in.
- **A wait** shows as soon as the code step does, with the address that the hub sees. When the time for a step is over, the page goes back to the password, with a note that says why.
- **The code field** opens the number keys on a phone (`autocomplete="one-time-code"`), and the page removes spaces; the hub takes none. "Use a recovery code" swaps it for a field of its own, whose error doesn't speak of clocks. What can't be a code, by its length or characters, is a 400 at the field that is neither counted nor audited.
- **The entry in the authenticator app** has the issuer "Elohim" and the username. A replacement also has the date ("maple 2026-12-22"), since some apps are reported to overwrite an entry with the same name.
- **After a sign-in with a recovery code** a grey, informational banner at the top of the app says how many are left, with a link to the account page. It goes when it is dismissed or the page is reloaded. "Three or fewer left" on the account page is said in words, without a status color.

**Settled before building tasks a to c** *(pre-build question pass, 2026-12-22)*:

- **The API between the password and the session:** an operation that can finish or advance a sign-in, setup included, answers 201 with the user once there is a session, or 200 with the next step. A public `GET` says which step the request's unfinished sign-in is at, or that there is none, without an error. The operations of the steps have an access kind of their own in the table of permissions: without a live unfinished sign-in they answer the ordinary 401, and their bodies have the limit of public routes. The app asks for the session, then the step, then whether setup is needed.
- **A new secret belongs to one unfinished sign-in,** or on the account page to one session, never to the user. Otherwise somebody with the password could open the setup first and see the secret that the owner then confirms, and nobody would notice. The first right code wins and ends the other setups. A secret that isn't confirmed yet is encrypted in the vault too, and is deleted with the sign-in or session that it belongs to, also when those run out.
- **Only the operation that shows a setup** gives out its secret, again after a reload. That is the exception in AC 15.
- **Unfinished sign-ins and the count of wrong codes are in `elohim.db`.** So the commands can end the first, a restart changes neither, and the count doesn't fade, which the accepted 2 to 3% goes by. A guess is counted before it is checked, in one statement with the check of the wait. Unfinished sign-ins that have run out are deleted when a new one begins; one from the future has run out. A wait never lasts longer than its own length from now.
- **Several tabs share one unfinished sign-in.** A new one ends the one that its request came with. Tabs tell each other when a step begins or ends, so that all show the same one. The tab that sent the first code shows the recovery codes, the others go into the app.
- **A session that is open beside an unfinished sign-in** ends when the new one begins, not before.
- **A wrong first code while setting up** doesn't touch the user's count and doesn't wait for it, since the secret is on the screen. It counts for the address, waits at the address's limit, and is audited. The first right code clears the user's count.
- **The last code used is remembered per authenticator,** not per user: when replacing one, codes of both are used within seconds. If the hub's clock is set back, codes are refused until it catches up; recovery codes work.
- **Limits by step:** at the code step the address's limit applies too, on the account page only the user's count. A wrong password when turning it on counts and waits like one when changing the password. Under `login allow`, a right password that a step follows gives its try back and doesn't end the allowance. The allowance doesn't cover the account page.
- **Races:** the transaction that begins a session also decides whether a step is missing, so a Viewer's sign-in under way while they turn the second factor on gets no session. Each step claims its own row first, so one of two requests wins. A right code whose client gives up before the commit stays usable, but still counts as a guess. So does a right code whose sign-in or session another request has just ended; its audit entry says that this was the reason, not a wrong code.
- **Audit before there is a session:** the actor is `anonymous` with the user as the target, for `setup.completed` too. The unfinished sign-in has a random ID that is no secret, which its entries name. The last step's entries have the user and the new session.
- **Reading the secret to check a code** has no audit entry of its own; the entry for the sign-in, the wrong code or the action stands for it. Nor has showing the QR code again. The secret isn't read during a wait.
- **Turning it off:** the answer about the user's second factor says whether it is on, whether it is required, and how many recovery codes are left, so that the UI doesn't go by the role. The hub answers 403 if it is required. Turning on what is on is a 409.
- **The cookie of an unfinished sign-in** is named with `__Host-` and lasts 30 minutes. It isn't deleted at the end: it leads to nothing then.
- **The QR code** is encoded by the hub, with the library that `pquerna/otp` brings along (`boombuler/barcode`), and drawn by the app as an SVG, dark on a light tile with a margin, since not every app reads a light code on dark. The key has 20 random bytes and is shown in groups of four. Recovery codes use A–Z and 2–7.
- **Tests** sign in repeatedly to the real program with recovery codes, since each code works once and it has no clock to set. The test-only package gives its Admins and Operators a second factor. The product gets no switch for tests.
- **For task d:** a step can lead to another step, and the unfinished sign-in remembers what is done. Whether the second factor is on is a row of its own, so that a command can remove it without the master key. A password change that is itself a step spares its own sign-in.

**Decided by the owner after the second question pass** *(2026-12-23)*:

- **What the commands print.** Both: the stored username and role, that all sessions were ended, what the next sign-in asks for, and the hint at `login allow`, for which the sign-in page shows the address. There is no "are you sure?".
  - `reset-second-factor`, for an Admin or Operator: "Until you have set up a new one, the password alone is enough to do that, so sign in now. If somebody else may know the password, run `login reset-password` first." For a Viewer: that the password alone signs them in now. Whether it should always reset the password too stays an [open question](../../ARCHITECTURE.md#17-open-questions).
  - `reset-password`: the temporary password on a line of its own, that it is valid for one hour, and that a code is still needed if the second factor is on.
- **`reset-second-factor` for a user without one** succeeds. It still ends all sessions, unfinished sign-ins and open setups, is audited with the detail that it was off already, and prints that.
- **The temporary password** is 80 random bits as 16 lower-case letters and digits (a–z, 2–7) in groups of four, typed with the dashes. It is stored and compared like any password. It works until a new password is chosen or the hour is over; of two sign-ins at that step, the first to store a password wins and ends the other. The hour limits when it is accepted: a sign-in that has begun keeps its 30 minutes.
- **One that has run out** is treated as wrong on the page. Only the audit entry says that it had run out.
- **When the time for a step is over,** the note says which password to use: the temporary one, with the hour it works, or the new one if that was chosen already.
- **If the answer to the new password gets lost,** the page asks the hub again. If the hub can't be reached, it says: "The hub didn't say whether it saved the new password. If the temporary one is refused now, the new one is in place."

**Decided by the owner while building task c** *(2026-12-23)*:

- **Accepted risk:** someone who has a password but no code can begin sign-ins over and over, which only the hashing slows down (about 39 a second when measured). That fills the audit log, by about 640 MB a day, and up to about 45 MB of `elohim.db` until those sign-ins have run out and another begins. It gives no access, the audit log names the account, and changing the password ends it. There is no limit per address on right passwords.

**Decided by the owner while building task d** *(2026-12-23)*:

- **`reset-second-factor` while a temporary password is waiting to be used** leaves out the warning that the password alone is enough, with the advice to run `login reset-password` first: that has just been done. In every other case the warning stays.

**Settled before building tasks c to e** *(second question pass, 2026-12-23)*:

- **An operation for another step than the open one** answers 409, and changes, counts and audits nothing; the page then asks which step it is. The hub works the step out in the transaction that claims the row: the code if the second factor is on and none was given, then the new password if the password is temporary, then the setup. Otherwise the temporary password alone could set a new one, without the code. It isn't a 401, since another tab's sign-in hasn't ended, only moved on. Only a code whose sign-in moves on while it is being checked gets the 409 and still counts and is audited, like one whose sign-in has just ended (Races); if it was right, its entry says that this was the reason.
- **A right code that another step follows** has an audit entry of its own, `sign_in.code_accepted`, with the sign-in's ID and the kind of code. The unfinished sign-in remembers the kind, so that the last step's answer and its entry have it, and the notice after a recovery code shows whichever step is last. Like the password, it gives the allowance its try back and doesn't end it.
- **The step for a new password** has no count and no wait: nothing is guessed there, and it is only reached through the limited password step, which is how the rule on rate limits is met. A password that breaks the rules, or is the temporary one again, is a 400 at the field that is neither counted nor audited. The rules are checked before anything is hashed, and the hashing goes through the queue, with a 503 when that is full. Only one new password per user is hashed at a time, and another one meanwhile gets the 503 too: otherwise somebody with a temporary password could fill the queue and keep nearly everybody else from signing in (measured while building task d). "A different one" means different from the temporary password: the hub no longer has the forgotten one.
- **Audit names:** `second_factor.reset` and `password.reset` for the commands, with the actor `system` and the user as the target. The step writes the existing `password.changed` with the sign-in's ID. `sign_in.password_accepted` says when the password was a temporary one. A refused command isn't audited, like `login allow`.
- **The commands** find a username without regard to case, as signing in does, and show the stored spelling. The error for an unknown one doesn't repeat what was typed, since people paste passwords into the wrong place. Without a username it is the same list; without users it says that the hub isn't set up yet.
- **No other command of the hub repeats an argument it doesn't expect** either (settled with task e): not an unknown command, not a surplus argument, not what `login allow` was given instead of an address. The error says what is expected. For a start of the hub it would even reach the log. An unknown flag is still named: it begins with a hyphen, which no code and no temporary password does.
- **`reset-password` stores first, then prints.** If printing fails, it exits with 1 and says on standard error, without the password, that the old one no longer works and to run the command again. If standard output is closed or the null device, it refuses beforehand and changes nothing: writing there doesn't fail, and nobody would see the password.
- **A username that begins with a hyphen** goes after `--`, and the usage text says so.
- **`reset-second-factor` while a temporary password is waiting to be used** says that the next sign-in asks for that one, within its hour, and then for a new one, instead of "the password".
- **A temporary password from the future** has run out, like an unfinished sign-in.
- **The end of all sessions at the update** has no audit entry: nobody did it, and it happens once. The hub's log says that the main database was migrated, and from which version to which.
- **The search for secrets** (task e) plants the authenticator's key (as text, in groups of four, as raw bytes), recovery codes (with and without dashes, in lower case), a temporary password and the token of an unfinished sign-in, each allowed only where AC 15 or its own cookie puts it, their hashes only in `elohim.db` and its snapshots. It fails too if a secret isn't found where it belongs. A six-digit code is searched as a whole number only, and not in raw database files or the UI's own files, where any six digits turn up by chance; its longer forms and its hash are searched everywhere. How long a request took (`"duration":` in the log) and 16 or more hex characters in a row count as one number each, since six digits turn up there by chance too. Wrong codes are taken at random and searched for too. A hash that the hub doesn't store, such as one of the authenticator's key or of a code, may be nowhere.

## Acceptance criteria

### Signing in

1. For a user with a second factor, the right password gives an unfinished sign-in and no session. With its cookie, every operation but those of its steps answers as without a session. A code from the app or a recovery code turns it into a session.
2. A code works once, also when two requests bring it at once, and so does a recovery code. Neither an older code than the last one used nor one more than a step away from the hub's clock is accepted. The code that set the second factor up can't be used to sign in.
3. An unfinished sign-in ends when its time is over, when it is completed, and when the user's password or second factor is changed or reset. Its cookie is as strict as the session's.
4. The count of wrong codes and its waits hold as decided, also for guesses sent at once. Failed passwords don't change it, and an unfinished sign-in more doesn't give more guesses.
5. `login allow` gets past the waits of both steps, and ends as decided.

### Setting it up

6. An Admin or Operator without a second factor gets no session: not at the first setup, at sign-in, after the update or after a reset. After the password they set one up, and are signed in with the first right code. A Viewer signs in with the password alone unless they have turned one on.
7. Setting up shows a QR code, the key as text, and a field for the first code. Nothing changes until that code is right. Then the ten recovery codes show, once, as decided.
8. After the update, all earlier sessions are over.

### Account page

9. The actions in the table work as decided, each only with what the table asks for. An Admin or Operator can't turn the second factor off, in the API either.
10. Until the first code from the new app is right, the old authenticator stays valid. Then only the new one is.
11. The account page shows whether the second factor is on, and how many recovery codes are left. The notice after a sign-in with a recovery code shows as decided.

### Way back in

12. `login reset-second-factor` and `login reset-password` work as decided while the hub runs, each without touching the other part.
13. A temporary password works for one hour and leads only to choosing a new one, which has to follow the rules for passwords and be a different one. Once it has run out, it is like any wrong password.

### Audit and secrets

14. The audit log has an entry for: a right password that a step follows, a sign-in with the kind of code used, each wrong code, the start of a wait, each action in the table, and both commands. The commands' actor is `system`, with the user as the target.
15. No log line, error, answer or audit entry holds an authenticator's secret, a code, a recovery code, a temporary password, the token of an unfinished sign-in, or a hash of these. The exceptions are the one answer or output that gives it to its user. In `elohim.db` the secret is only in its encrypted form. The search from [m2/accounts-and-sessions](accounts-and-sessions.md) AC 16 covers them.

## Out of scope

- The page for users on getting back in (`m2/backup-and-upgrade`).
- Passkeys, security keys and step-up (`m2/passkeys-and-step-up`).
- The login policy, and what an admin can do for other users: creating them, resetting their second factor or password in the UI, and changing their role, which must end the sessions of a Viewer who becomes an Operator without a second factor (`m2/access-screens`).
- A notice to a user that somebody tried codes with their password. The audit log has it.
- More than one authenticator per user.
