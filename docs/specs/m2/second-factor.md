# Spec m2/second-factor

**Status:** Drafting · **Milestone:** M2 · **Depends on:** [m2/accounts-and-sessions](accounts-and-sessions.md) · [M2 index](README.md)

Signing in takes a second step: a code from an authenticator app, or a recovery code. It ends in a hub that a stolen password alone doesn't open, and that its owner can always get back into from the hub's host.

## Decisions

**Decided by the owner on 2026-12-22,** unless a line says otherwise.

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

**Proposed with this draft,** not discussed yet:

- **One spec,** built in five tasks. A second factor without a way back in can't be released.
- **`pquerna/otp`** makes and checks the codes. The hub takes only six digits and compares time steps itself, since a library that ignores spaces can let a used code through again. The app draws the QR code itself, so the content security policy stays as it is.
- **A reload stays at the same step,** and shows the same QR code and key. A phone's browser may reload the page while its user is in the authenticator app.
- **A wrong code's message** says that the code is wrong or was used already, and to check that the clocks of the phone and the hub are right. During a wait it also says that somebody else may know the password.
- **The commands print a hint at `login allow`,** since whoever forgot a password has often failed five times by then, and a wait doesn't end with a reset.
- **A page for users,** `docs/getting-back-in.md`: a wait, a forgotten password, a lost phone, both, and the hub's certificate, each with its command, in Docker too.
- **Tasks,** in sequence:
  - **a** The second factor in the hub and the API: codes, recovery codes, their count, the unfinished sign-in, the account's operations. Nobody has to have one yet.
  - **b** The pages for it: the steps after the password and the account page.
  - **c** It becomes required, also at the first setup, and the update ends open sessions.
  - **d** The two commands, the step for a new password, and the page for users.
  - **e** The search of all output for the new secrets.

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
14. `docs/getting-back-in.md` covers each way to be locked out. A test ties its commands to the program's.

### Audit and secrets

15. The audit log has an entry for: a right password that a step follows, a sign-in with the kind of code used, each wrong code, the start of a wait, each action in the table, and both commands. The commands' actor is `system`, with the user as the target.
16. No log line, error, answer or audit entry holds an authenticator's secret, a code, a recovery code, a temporary password, the token of an unfinished sign-in, or a hash of these. The exceptions are the one answer or output that gives it to its user. In `elohim.db` the secret is only in its encrypted form. The search from [m2/accounts-and-sessions](accounts-and-sessions.md) AC 16 covers them.

## Out of scope

- Passkeys, security keys and step-up (`m2/passkeys-and-step-up`).
- The login policy, and what an admin can do for other users: creating them, resetting their second factor or password in the UI, and changing their role, which must end the sessions of a Viewer who becomes an Operator without a second factor (`m2/access-screens`).
- A notice to a user that somebody tried codes with their password. The audit log has it.
- More than one authenticator per user.
