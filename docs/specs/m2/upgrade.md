# Spec m2/upgrade

**Status:** In build · **Milestone:** M2 · **Depends on:** [m2/backup](backup.md) · [M2 index](README.md)

Updating the hub, and going back to the version before if the new one is bad. Updating is tried from the newest published release, at first `v0.1.0-alpha.1`, and going back works from `v0.1.0-beta.2` on. A user page also leads back in after a forgotten password or a lost phone. It ends with the second pre-release, `v0.1.0-beta.2`. (`v0.1.0-beta.1` is only a tag: its run on GitHub stopped at a test that depended on timing, before the approval, and each number is used once.)

## Decisions

**Agreed with the owner while m2/backup was planned (2026-12-27):**

- **The way back is the command `restore`** from [m2/backup](backup.md). It also lists the snapshots that the hub takes before it changes its main database, as "Before the update from v0.1.0". They aren't on the page under Settings: a hub that needs one may not start.
- **It gives up what the main database recorded since the update,** such as new hosts and changed settings. The audit log and the metric history stay. The replaced data is moved aside as with every restore, so it can be brought back.
- **An update that changed nothing in the main database needs no snapshot.** The old version just starts.
- **The metric history's database only ever gets additions,** like the audit log's, and a test holds us to it. An older hub goes on using a newer one, with a warning in its log. It's set aside only if it's damaged. A complete redesign would get a new file.
- **Updating begins with Back up now,** in the versions that have it.

**Agreed by the owner on 2026-12-28,** with everything else in this spec:

- **There is no way back to `v0.1.0-alpha.1`** (decided by the owner, 2026-12-28): nobody has deployed it. It knows nothing of restores, so it would take special cases that no later version needs. Updating from it works and is tested.
- **Going back begins with the old `image:` line:** put it back and start. If the update changed nothing in the main database, that's all.
  - **Otherwise the old hub refuses to start** and changes nothing, as today, and its log now names the command with the right entry. Stop the hub, run that, start.
  - **The command works in the newer version too,** if the user runs it before putting the old line back.
- **An entry's name** is like a backup's: `before-update-20261228T091500Z-v0.1.0-beta.1`, with the time of the snapshot and the version that ran until then.
  - **The hub records its version** in the main database at each start that has worked, so that a snapshot knows it. A snapshot without that record is from `v0.1.0-alpha.1` and isn't listed.
  - **A snapshot from the middle of an update isn't listed.** If an update fails halfway and starts again, the hub takes another snapshot, which no version could start with.
- **Going back counts as a restore** in everything else: all sessions, unused enrollment tokens and temporary passwords end, the audit log gets an entry, and the Hosts page says which hosts need a new token. **Accepted risk** (by the owner, 2026-12-28), as for a backup: an agent's key from the time of the snapshot counts again until the host gets a new token.
- **The audit log and the metric history are copied,** not moved, so that the data moved aside is complete. That takes as much free space as they have, up to about 1 GB. If the history is damaged, it's left out with a warning.
- **The tested upgrade starts from the newest published release,** as a user has it: its own `compose.yaml` and images. After each release, [release.md](../../process/release.md) has the orchestrator move the test on to that one. **Going back** is tested between the version of this source and a made-up newer one whose main database has a migration more. From `v0.1.0-beta.2` on, the same test also goes back from there to the published release, with that release's own `restore` (added with AC 12, 2026-12-29).
- **Agents stay as they are** when the hub goes back. Those that were updated already go on working with the older hub, as [m1/agent-update](../m1/agent-update.md) promises, and the test shows it.
- **Two user pages:** "Updating the hub", which takes over the part on versions from [Installing the hub](../../installing-the-hub.md#change-to-another-version), and "Getting back in". The refused hub's log and the sign-in's commands stay readable without them.
- **"Getting back in" has four cases:**

  | What happened | What helps |
  |---|---|
  | A wait after failed sign-ins | Wait, or `login allow <address>` |
  | A forgotten password | `login reset-password <username>` |
  | A lost phone | A recovery code to sign in, and a second one to set up another authenticator on the account page. With fewer than two, `login reset-second-factor <username>` |
  | Both | `login reset-password`, then `login reset-second-factor` |

- **Tasks,** in sequence:
  - **a** The metric history on an older hub (AC 1).
  - **b** The recorded version, the entries in the list, restoring one, and the messages (ACs 2 to 6).
  - **c** The upgrade from the published release and back, with the page "Updating the hub" (ACs 7 to 9).
  - **d** The page "Getting back in" (AC 10).
  - **e** The release (ACs 11 and 12).
- **Settled before building task a** *(2026-12-28)*:
  - **A backup with a newer metric history can be restored,** as one with a newer audit log can. Otherwise an older hub that goes on with a newer history would refuse its own backups. This changes [m2/backup](backup.md)'s rule on what counts as "from a newer version": the format and the main database are left.
  - **"Only additions" is stricter for both databases:** a migration may add tables, ordinary indexes and columns. Changing or deleting rows, a trigger and a unique index are forbidden too, since each can change old data or make an older hub's writes fail.
  - **A newer hub has to cope with rows that an older one wrote** after going back, such as an empty new column. The comments on both sets of migrations say so.
  - **This spec adds no migration to `metrics.db`.**
- **Settled before building task b** *(2026-12-28)*:
  - **What the hub records** is one row with three facts: the version of the last start that worked, the schema of the main database at that start, and the version that last began to change the database.
    - The first two are written once the hub listens. If that fails, the start fails: otherwise the next snapshot would silently be no way back.
    - The third is written after the snapshot and before the migrations, or right after them if the table isn't there yet. The refusing hub names it, or says "a newer version" if there is none.
    - The table keeps its form for good, since older hubs read it in newer databases. A comment and a test say so.
  - **An entry is a snapshot whose schema is the recorded one.** Anything else is from the middle of an update. Snapshots with a newer schema than this version knows aren't listed either. A damaged one is named with the reason, as a damaged backup is.
  - **Three entries are kept,** the newest of each of the last three schemas. Snapshots from the middle of updates don't count towards them: of those, only the newest is kept. Otherwise a few failed updates would delete the only way back.
    - The snapshot just taken is never deleted, and "newest" goes by the schema before the time, so that a wrong clock can't cost the way back.
    - One that can't be read is never deleted, since the hub can't tell what it is.
  - **Going back twice works:** the entries older than the chosen one are copied into the restored data. The chosen one isn't, and the data that is moved aside keeps all of them.
  - **After a restore of a backup** there are no entries, as today. They come back with the replaced data.
  - **The refusing hub names the newest entry** that it can use, and says that `restore` without a name lists everything. Without an entry it says so, and which version has to be put back.
  - **The command's last text names the version** whose image has to be in `compose.yaml`, whenever the restored data isn't of the running program's version. No version refuses to start because the user forgot it: it just updates again.
  - **A sentence below the entries** says what to do for a version that isn't listed: put its line back and start it. If it can't use the data, it changes nothing.
  - **Replaced data from a newer version** is normal after going back.
    - Its version comes from its own main database if that can be read, and not from the program that replaced it.
    - The page doesn't offer to restore data that this hub can't use. It says from which version it is, and that the command can restore it. That changes [m2/backup](backup.md), where the version wasn't checked. The command still doesn't refuse.
  - **What is copied:**
    - The lock is taken before copying and held through the swap, so that nothing is added to the audit log in between.
    - A damaged audit log ends the command with nothing changed, and the text says to restore a backup instead: going back mustn't lose the audit log silently. A damaged history is left out with a warning. If either is missing, there is a warning too. "Damaged" is what SQLite calls unreadable; any other error ends the command.
  - **Another master key:** the snapshot tells which one it needs. If the hub has another one, the command asks for it, as for a backup.
  - **The same command again after an interruption** says that it has worked, if the restore that was just finished, or that still waits for the hub's start, is the one with this name. That holds only while the main database is still as the restore left it: if a version has begun to update it since, the name is unknown, and the command lists what there is.
  - **The restore's own files** (`unfinished-restore.json`, `restore-awaiting-start.json`, `replaced.json`) only get additions from now on, since another version may read them. A test has an example of each as it's stored.
  - **Words:** the notice says "At that time, this host was still waiting" instead of "In the backup, …", for every restore. The audit action stays `backup.restored`, with the entry's name.

- **Settled before building task c** *(2026-12-28)*:
  - **The upgrade from the published release (AC 7) is a task of its own,** `task upgrade-check`, since `task check` must not depend on GitHub. [release.md](../../process/release.md) has it run before every tag, and moved on to the new release afterwards, or back after a bad one.
    - The release it starts from is a constant in the repo. The test checks the manifest's signature, and the image's digest in the downloaded `compose.yaml`, before it runs anything.
    - "Back up now" wasn't in it as long as it started from `v0.1.0-alpha.1`, which doesn't have it. Since `v0.1.0-beta.2` it is.
  - **Going back (AC 8) is tested in `task check`,** beside the existing tests of the user pages and within their 20 minutes. The report says how much longer the check takes.
    - The made-up newer version gets its migration from Go's `-overlay`, with a number that no real one will take soon. The product has nothing of it. The existing version without a new migration shows going back with an unchanged database.
    - The two agents belong to hosts that were added before the update, one of them then updated. Both come from this source, so an older protocol is what AC 7 shows.
  - **"Updating the hub"** is `docs/updating-the-hub.md`:
    - **Before:** Back up now. The old `image:` line stays as a comment below the new one. If it's gone, the version's release page has it.
    - **Checking:** `docker compose ps` doesn't say "Restarting", signing in works, Settings shows the new version, the hosts are up and their charts go on. Only then remove old images and update the agents.
    - **Going back** is taught one way: put the old line back and start. If the log refuses, stop, run the command that it names, start. One sentence says that the command works before that too.
    - It says what is lost, how much space it takes, that a backup from before the update is the other way, and that starting the old version deletes the new one's log.
    - One sentence says that there is no way back to `v0.1.0-alpha.1`.
    - What comes after going back is linked in "Backing up the hub", whose text then fits both.
  - **Changing the `image:` line is always enough to run a new version.** Anything else worth changing in `compose.yaml` goes under "Before you update" on the release's page.
  - **The old heading in "Installing the hub" stays,** with one sentence and a link, since published releases link to it. The release page links to the new page.
- **Settled before building task d** *(2026-12-28)*:
  - **"Getting back in"** is `docs/getting-back-in.md`. Its commands use `docker compose exec`, since signing in needs a running hub.
  - **A lost phone takes two recovery codes:** one to sign in, one to replace the authenticator. The page says so, and to make new codes afterwards. That stays as it is until `m2/passkeys-and-step-up` changes what a recovery code does.
  - **It says where a command works but the sign-in still fails:**
    - `login allow` lasts 2 minutes or 5 failures, so run it right before signing in. It also gets past the wait after wrong codes.
    - A temporary password lasts an hour. Resetting doesn't end a wait.
    - After `login reset-second-factor`, the password alone is enough until a new authenticator is set up, so sign in at once. If somebody else may know the password, reset it first.
    - A wrong clock on the phone or the hub's machine makes right codes fail.
    - `login reset-password` without a name lists the users.
  - **It speaks of "a user",** though only the first admin exists until `m2/access-screens`. The tests use that account.
  - **The tests** run each case's commands as written, then sign in completely and use the session. The first makes a real wait and shows that it refuses. The third signs in with one recovery code and replaces the authenticator with another.
  - **The sign-in page gets no link to it.** "Installing the hub" and the release page do.

## Acceptance criteria

### Data on an older hub

1. A hub that finds a metric history of a newer version uses it, with a warning in its log: old samples are shown and new ones are stored. A test fails if a migration of that database does anything but add. A damaged history is still set aside.

### Going back

2. Each start that has worked records the hub's version in the main database. The snapshot before an update holds the version from before it.
3. `restore` lists the snapshots with their name, time and version, as "Before the update from …". It leaves out those from the middle of an update, and those that this version can't read.
4. `restore` with such a name brings back the main database from before the update. The audit log and the metric history have everything up to now. The replaced data can be restored, with which the newer version starts again. An interruption at any step leaves the old data or the restored one.
5. After going back, no session, unfinished sign-in, unused enrollment token or temporary password from the snapshot works. The audit log has an entry, and the Hosts page has the notice as after every restore.
6. An older hub that refuses a newer database changes nothing. Its log names the version that wrote it, and the command that goes back with the entry's name, or says that there is none. The command works in that version too.

### The tested upgrade

7. A hub of the newest published release, installed with its own `compose.yaml` and with an agent, is updated to the version built from this source by changing the `image:` line. The accounts, the authenticator, the host, its history and the audit log are there, and the agent answers without a new token.
8. A hub is updated to a made-up newer version, gets changes there, and goes back with the user page's commands, as they are written. It has the data from before the update, the audit log and the history of the whole time, and agents of both versions answer. Then it can be updated again.

### Docs

9. A user page leads through updating, checking that it worked, and going back with and without a changed database. [Installing the hub](../../installing-the-hub.md), [Backing up the hub](../../backing-up-the-hub.md), [Updating agents](../../updating-agents.md), [release.md](../../process/release.md) and [ARCHITECTURE](../../ARCHITECTURE.md) are current.
10. A user page leads back in for each of the four cases. Tests run its commands as they are written, and sign in afterwards.

### The release

11. "What is new" for `0.1.0-beta.2` is written with the owner. The version is published with the owner's OK and passes `task published-release-check`.
12. The upgrade test then starts from `v0.1.0-beta.2`, and the packages are updated.

## Out of scope

- The hub updating itself, and saying that there is a new version (`m2/hub-update`).
- Going back automatically if a new version doesn't start, and going back to `v0.1.0-alpha.1`.
- Keeping what the main database recorded since the update when going back.
- An agent's own way back after a bad update (M7).
- Trying all of it on a real machine, with a real NFS share (`m2/first-release`).
