# Spec m2/backup

**Status:** Done · **Milestone:** M2 · **Depends on:** [m2/release-workflow](release-workflow.md) · [M2 index](README.md)

Backups of the hub from a page in Settings, into a folder that the user chooses, and restoring them there or with a command. It ends in a hub that can be brought back on a new machine from a backup and the saved master key. The way back after an update comes with `m2/upgrade`.

## Decisions

**Agreed by the owner on 2026-12-27,** with everything below:

- **One way to back up:** the button **Back up now** under Settings → Backups. Schedules come to the same page later and run the same code. There is no command for it. If a use for one turns up, it starts the same backup.
- **The backup folder is set in `compose.yaml`** and left out by default, since a volume on the hub's own disk would look like a safe backup. Without it, backing up is greyed out, and the page shows the line to add.
- **Any folder that the hub can write to will do:** another disk, a USB drive, a network share, a SAN. Nothing assumes a NAS.
- **A warning, never a refusal, if it's on the same disk as the hub's data:** the same file system, or another partition of the same disk. It shows only when the hub is certain. The page never says that a folder is safe. RAID, LVM, ZFS and Btrfs get no handling of their own.
- **A backup has** the main database, the audit log and, by default, the metric history, which a setting leaves out. **It never has the master key.**
- **Restoring has a card of its own on the page,** below the one for backing up, so that it's deliberate: a list to choose from, and a button. The command `elohim-hub restore` does the same with the same code, for a hub that doesn't work or a new machine.
- **The button asks for a code from the authenticator app.** Recovery codes don't count: they are only for getting back into an account. The command asks for none, since whoever can run it controls the hub's machine.
- **Everything goes back to the time of the backup,** the audit log included, and all sessions end. Passwords, authenticators and used recovery codes are the ones from then.
- **The replaced data is moved aside, not deleted,** so that a mistake can be undone by restoring it in the same way. Only the last one is kept. The page shows its size and has a **Delete** button. The cost is up to twice the disk space.
- **No exception for agents** that got a new certificate since the backup, which is every 20 days: the hub goes on refusing them. Instead it shows which hosts these are, why, and how to give them a new token. An exception for certificates of the hub's own authority was the alternative. It would have let in somebody with a stolen key that had been replaced since.
- **Backups have a seal made with the master key.** Otherwise somebody who can write to the backup folder could put an admin of their own into a backup and wait for it to be restored.

**Tried on 2026-12-27** in containers with the hub's restrictions, on Docker 29.10:

| Mounted for the backups | The share is off or hangs when the hub starts | The share comes back |
|---|---|---|
| The share's own folder | If it hangs, the container doesn't start until it answers | Not seen after an unmount, until a restart |
| The folder above it, with `propagation: rslave` | The container starts | Seen without a restart |
| A Docker volume that Docker mounts itself (tried with a missing disk) | The container doesn't start | |

- So `compose.yaml` mounts the folder above, `/mnt/elohim`, and the backups go into the folder `backups` in it. The share or the disk is mounted there, or it's an ordinary folder.
- A program that waits for a share that hangs may not end when asked to. A FUSE file system stood in for the share. A real NFS share is tried in `m2/first-release`.
- The hub's user sees which disk a partition belongs to, without any right.

**Proposed by the orchestrator and agreed with the whole spec:**

- **The line for `compose.yaml`** is `- "/mnt/elohim:/var/lib/elohim-hub-backup:rslave"`, in the short form that most people know. The user page says in a sentence or two what `rslave` does: a share that is mounted later shows up in the container without a restart. Docker refuses `rslave` if the machine's root file system isn't mounted as shared. systemd does that by itself, and the user page names the command for machines without it.
- **A share that hangs never holds up the hub:** not its start, not another page. Only the page for backups says that the folder doesn't answer.
- **A backup is one file,** named after its time and version, readable by its owner only. It's written under another name first and gets its own name once it's complete. The hub makes the copies in its data folder, so it needs that much free space for a moment, and checks for it first. 64 MB more than that have to be free, since the hub goes on writing meanwhile.
- **The hub reads a backup into its data folder and checks the seal of what it read there,** not of the file on the share, which could change in between. Nothing in it is used before that.
- **The seal** is an HMAC-SHA-256 with a key derived from the master key by HKDF, both from Go's standard library. It also shows whether the master key is the right one.
- **The button restores with the hub's own key only.** A backup made with another key is refused there, with a pointer to the command, which asks for that key.
- **Restoring survives an interruption:** the next start has either the old data or the restored one, never a mixture.
- **"Include metric history" is a switch** and takes effect at once.
- **Old backups aren't deleted by the hub** until there are schedules. The user deletes the files.
- **After a restore the hub shows its old certificate** if it was replaced since the backup. The browser then warns, and the user page says so. If it was replaced because its key had leaked, `tls reset` is needed again.
- **Tasks,** in sequence: **a** making and reading a backup, with its seal (ACs 3 to 5); **b** the backup folder and what the hub sees of it (ACs 1, 2), the limit on a share that hangs, and what an interrupted backup leaves; **c** restoring and the command (ACs 7 to 11), in two parts, first the swap with its locks and what the next start does, then the command; **d** the API and the page (ACs 6, 12, 13, and of AC 5 that only one backup or restore runs at a time and that the page says why one failed), in two parts, first the API with the restart after a restore, then the page; **e** the hosts that need a new token (AC 14); **f** the user page and the docs (ACs 15, 16).
- **Settled before building tasks a and c (ACs 3 to 5, 7 to 11)** *(pre-build question pass, 2026-12-27)*:
  - **The file** is a tar without compression: `manifest.json` first (format number, hub version, time in UTC, the ID of the master key, and the name, size and schema version of each database), then `elohim.db`, `audit.db` and, if included, `metrics.db`, and last the seal over every byte before it. Nothing may follow. So the list reads only the beginning of each file, the space needed is known exactly, and a forged file can't unpack into more than its own size. It can get to about 1.1 GB with the full history of 20 machines. The format number leaves room for compression later; a hub refuses a higher one. Old backups have to stay readable.
  - **Accepted risk** (by the owner, 2026-12-27): somebody who can write to the backup folder can put a forged file there that is mostly a gap and nearly as large as the free space on the hub's disk. If an Admin chooses it, the hub writes it out before its seal fails, and then deletes it. For that time, minutes on a large disk, only the reserve of 64 MB is free there. Nothing is restored and nothing is lost. Reading every backup twice was the alternative. It doubles the time, and doesn't help against somebody who controls the share itself.
  - **The key's ID in the manifest** tells "made with another key" from "changed or incomplete". The vault makes and checks the seal, and doesn't hand out the key.
  - **The name** is `elohim-backup-20261227T150405Z-v0.1.0.tar`, and never replaces a file. It has to match the manifest, or the backup is refused: otherwise an old, genuine backup could be put in the place of the newest. A renamed backup isn't listed, which the user page says.
  - **Until the seal fits, everything read is untrusted:** regular files only, no symbolic links, a limit on the manifest's size, and checked characters before anything is shown. The databases are written out while they are read and hashed, and none is opened before the seal fits.
  - **"From a newer version"** goes by the data, as at the hub's start: a newer format, or a newer schema of the main database or the history. A newer `audit.db` is accepted. The message names the version. *(Changed 2026-12-28 by [m2/upgrade](upgrade.md): a newer history is accepted too, since its database only ever gets additions now.)*
  - **The copies** are made in the order main database, audit log, history, so that every change in the first has its entry in the second. The time in the name is from before the first copy. The hashes of sessions stay in a backup, and end with the restore.
  - **A backup has two phases:** the copies into the data folder, then the writing to the backup folder, during which no database is held. The second runs apart, since a write to a share that hangs can't be ended: neither the hub's stop nor anything else waits for it, which is an exception to quality.md's rule on waiting for what was started. After 60 seconds without progress the backup has failed. Until the stuck write is over, new backups and restores from the folder are refused, but not restoring or deleting the replaced data. The same goes for reading a backup. Copies left in the data folder are deleted at the next start, and a partial file on the share by the hub that made it, which it knows by a note in its data folder. If the hub is killed before that note is on the disk, or the setting names another folder by then, the partial file stays. It never counts as a backup, and the user page says that it can be deleted. If the share hangs just while a backup gets its name, which can't be ended either, and the hub ends before it answers, the backup stays although it was reported as failed. It is complete.
  - **Mode 0600 is only asked for.** Shares and drives without Linux's permissions decide themselves, which the user page says.
  - **The swap** is prepared completely under other names, the new key in the key's folder. A marker file, renamed into place, is the point after which it counts. Before anything else, the next start of the hub or of `restore` finishes a swap that has a marker, and clears away one that has none. The current databases are moved as files, with SQLite's own beside them, and needn't be readable.
  - **A lock on the data folder** (`flock`), held as long as the hub runs, tells the command that it runs. The hub takes it before it clears away anything, since a second hub on the same folder would otherwise delete what a running backup needs. A second hub on the same folder waits a few seconds and then refuses to start. A hub of `v0.1.0-alpha.1`, which has no lock, is noticed by its open database. `tls reset` and the `login` commands hold a second, shared lock, which a swap needs for itself.
  - **After the swap,** the next start migrates first, then writes the audit entry, and in one transaction ends all sessions and unfinished sign-ins and stores what was restored, for the notice of AC 14. An interruption in between can give a second entry. The same transaction moves each authenticator's last used code up to the latest that would be accepted now, so that no code used before the restore works a second time. After a restore, a new code can therefore take up to a minute to work. It also ends all enrollment tokens that weren't used by the time of the backup: one that was used since then would work a second time. This holds also if the clock is set back afterwards. Temporary passwords end for the same reason, and need a new `login reset-password` or a new one from an Admin.
  - **The master key:** the command asks for it whenever the hub's own doesn't fit, also on a hub that has started already. The replaced key stays in the key's folder, apart from the data that it opens. If the key is a Docker secret, the command names the ID of the key that is needed, to be put there by the user. The button restores replaced data with another key only if that key is there and the key file can be replaced.
  - **Replaced data** has the fixed name `replaced-data` in the command's list and needs no backup folder. It has no seal, since whoever can write to the data folder controls the hub already. The hub's snapshots move with it. A history that was set aside earlier stays where it is.
  - **When the disk is short of space** (decided by the owner, 2026-12-27): the older replaced data is deleted only once a restore has worked, so for a moment there are three sets of data. If there isn't enough space for that, the restore refuses and says how much the older set takes. `restore --delete-replaced` deletes it, for when the page doesn't work.
  - **A backup without the history** restores to empty charts, as the page says. The current history is among the replaced data.
  - **The command** also checks the container's volumes, as the hub's start does. Its list works while the hub runs. It asks for no confirmation, reads the key without showing it, or from standard input, and never repeats what was typed as a name. It refuses to run as another user than the data folder's owner.
  - **Audited:** the page's failures in the current log, which "nothing has changed" doesn't cover. A restore from the page also in the log that it replaces. The command's failures are only printed. The command's actor is `system`, as with the resets.
  - **The old hub has to be stopped** before a backup of it is restored on another machine: both would use the same identity with the agents, and a certificate that one renews locks the other out. The command's output and the user page say so.
- **Settled while building the first part of task c** *(2026-12-27)*:
  - **A restore has worked** once the restored hub has started: migrated, written the audit entry, ended the sessions, opened its key and history, and listens. Only then is the older replaced data deleted.
  - **Restored data that never worked doesn't push out the replaced data.** If somebody restores a backup before the hub has started with the last one, that one is discarded, and the replaced data stays the last that worked. If nothing would be pushed out, it's kept as replaced data like any other: when there is no replaced data, and when the replaced data itself is restored, which then changes places with it. So going back and forth never loses the only copy. At most one set of data counts as the last that worked, and the note beside it says so. That holds after it was restored too, also before the next start, so another backup restored over it pushes out the set that never worked, not this one. If both have worked, the one that ran last stays.
  - **Replaced data with a damaged note** is neither restored nor deleted, since the note leads to its key. Only a failing disk leaves one. The message names the folder, which the user deletes by hand. The same holds for a folder with data and no note. If a later restore has worked, such data stays too, and the hub's log says so at each start.
  - **The version of replaced data isn't checked before it's restored,** since its databases needn't be readable. The start refuses data from a newer version, and restoring the replaced data again undoes that.
  - **The second lock** is on the data folder itself, not on a file in it, so that a command run as root leaves no file that the hub can't open. The first is on the file `hub.lock`, which stays behind, also when the hub refuses to start.
  - **A key file that can't be read as a key** is kept as `master.key.unusable-<ID>`, and a replaced key without data as `master.key.replaced-<ID>`. Nothing deletes these two.
  - **If the key is a Docker secret,** the hub can't tell afterwards which key the replaced data needs, once the user has put another there. The command says so when it names the other key, and so does the user page: keep the old one for as long as the replaced data. Without it, restoring that data ends in a hub that refuses to start until the old key is back. Nothing is lost.
- **Settled while building the command** *(2026-12-27)*:
  - **If the replaced data is the last that worked,** because the hub hasn't started with the restored data yet, the command says so in its list and before it names `--delete-replaced`: deleting it could then delete the only copy that works.
  - **`--delete-replaced` is audited** as `replaced_data.deleted`, by `system`, before anything is deleted. If the audit log can't be written, the command warns and deletes the data all the same: it's meant for a hub that doesn't work, and whoever can run it can delete the folder by hand too.
  - **If a restore was interrupted,** the list says so, and that the next start or restore finishes it. It leaves out the replaced data, which is another one afterwards. For the same reason `--delete-replaced` deletes nothing if it has just finished a restore, and says so.
  - **A master key without data is no reason to refuse,** unlike at the hub's start: that is a hub that has lost its data. A missing data folder is one, and the command doesn't create it.
  - **The list waits up to a minute for a slow folder,** since nobody waits for a page here. Then it says that a backup can still be restored by its name.
  - **If the command's output can't be written,** as with `restore … | head`, the restore goes on to its end. The command then says on standard error that it's done, and ends with 1.
  - **With `-T`, Docker doesn't let the command hide what is typed.** The command can't notice that, so its help and its message about standard input say that a key typed there is shown, and that without `-T` it's asked for hidden.
  - **If the disk is short of space and the replaced data has a damaged note,** the command names the folder to delete by hand, not `--delete-replaced`, which would refuse.
  - **For task f:** the user page has the backup line and the Docker secret in an order that Compose accepts. If the key's lines are replaced as the page says today, a backup line after them ends up under `secrets:`.
- **Settled before building tasks b and d (ACs 1, 2, 6, 12, 13)** *(second question pass, 2026-12-27)*:
  - **The setting** `ELOHIM_BACKUP_DIR` (`--backup-dir`) names the folder of the backups itself, and the image sets it to `/var/lib/elohim-hub-backup/backups`. In the container it counts as not set up if nothing is mounted at it or at the folder above, elsewhere if the setting is empty. The hub never creates `backups`: while the share is off, it would do so on the machine's own disk.
  - **A share that isn't mounted:** the user page has the folder in its place belong to root, so that the hub can't write there. The warning about the same disk also says: "If it should be a network share or another disk, that isn't mounted."
  - **Looking at the folder** happens only when the page or a backup asks, so that the disks of a NAS can sleep, one look at a time, and nothing waits for it longer than 3 seconds. It touches the folder before it reads the mount table, for systemd's automount, and asks whether the folder can be written to without writing a file. If the share answers but is slow, the look ends after the 3 seconds with the list from before, and the page says that the list is still being read, not that there are no backups. Like a backup, a look and the deleting of partial files at the start run apart, and nothing waits for them if the share hangs.
  - **The same disk** goes by the device numbers in the mount table and by `/sys/dev/block`. The same number always warns. For two different ones without an entry there, there is no warning.
  - **A folder that can only be read** still lists its backups and restores them. Only backing up is disabled.
  - **The state of the folder has a text of its own** for: the folder `backups` is missing, with the command that creates it, which is what everybody sees right after adding the line; it can't be written to, with the user 10443; it can't be read, with the reason; it doesn't answer.
  - **Starting again after a restore from the page** happens within the process, not through Docker, so it works without Docker too.
  - **The API:** `getBackups` (`GET /api/v1/backups`, for every role), `createBackup` (`POST /api/v1/backups`), `restoreBackup` (`POST /api/v1/backups/restore`, with name and code) and `deleteReplacedData` (`DELETE /api/v1/backups/replaced-data`), the last three with the Admin's existing permission. Backing up and restoring answer 202 and go on in the hub, 409 if something runs already. The page asks for the state every 5 seconds, so every tab and every Admin sees the same.
  - **The order at a restore:** the name is known and the folder answers, nothing else runs, and only then is the code checked, which uses it up. Then the backup is read and its seal checked. A recovery code typed in is refused as something that can't be a code, and isn't counted.
  - **The dialog** also says: "Sign in with the password and the authenticator that you had then." The sign-in page says the same after a restore, and which backup it was. The style guide gets a sentence that the dialog of a one-shot action may ask for a code.
  - **While the hub restarts,** the page asks every 2 seconds. After 2 minutes it says to look at the hub's log, and to reload the page if the browser warned about the certificate before. It doesn't reload by itself.
  - **Backups that can't be restored here** are in the table and the list with the reason: another master key, a newer version, incomplete, which goes by the file's size, or a file that the hub can't read. One whose manifest is damaged isn't listed. "Last backup" counts only complete ones with the hub's own key. At most the newest 1000 are listed, and the page and the command say when there are more.
  - **Replaced data** shows whenever there is any, also without a backup folder.
  - **Audit entries:** `backup.created`, `backup.restored`, `backup.restore_refused` for a wrong code, `replaced_data.deleted`, and `setting.changed`. A refusal for the role isn't audited, as everywhere.
  - **The setting for the history** is `backupIncludesMetricHistory`. A running backup keeps the value that it started with.
  - **Deleting the replaced data** asks first, without a code. Sizes and times have the app's usual form.
  - **The panels** are two internal types in a section "Backups", in a new group "Hub".
  - **Tests:** a share that doesn't answer is stood in for by file operations that block on purpose. A missing folder, one without the right to write, and a share that comes back are tested in containers with the real line.
  - **The owner sees pictures of all states** before task d is merged, also of those that the mockup doesn't have: running, failed, no backups yet, the folder's states, and the restart.
- **Settled while building the API of task d** *(2026-12-28)*:
  - **What counts as a failure for the audit log:** a wrong code, and a backup or restore that the state of the folder or of the data refuses, before it begins or later. A 409 because something else runs, and a name that doesn't exist, aren't audited: nothing was attempted then. A folder in which an earlier backup is still stuck counts as the folder's state, so it's audited.
  - **Deleting the replaced data** also gets a 409 while a backup or restore runs, and the other way round.
  - **Replaced data that the button can't restore,** because its master key isn't there or the key file can't be replaced, is in the list with the reason and a pointer to the command, like a backup with another key. The same goes for anything else that rules it out beforehand, such as a kept key that is damaged. Nobody has to type a code to find out.
  - **Copies of a backup that was given up** are deleted at the restart after a restore too, although its write may still wait for the share. That backup has failed already. Once the share answers, the write fails and deletes its partial file.
  - **A backup's entry** is written once the file is there. If that write fails, the backup shows as failed, and the reason says that the file is there.
  - **A restore's entry** goes into the log that it replaces before the swap. If the swap then fails, an entry of the failure follows.
  - **If the swap isn't possible,** for example because a request doesn't end within about 20 seconds or a command uses the databases, the hub starts again with its old data, and the page says why.
  - **The last failure** is kept in memory only, until the next backup or restore begins or the hub ends. The audit log has it for good.
  - **Every role sees** why something failed and the IDs of master keys, which aren't secret. No path of the backup folder is in there.
  - **The sign-in page** gets the time of the restored data and whether it was replaced data, nothing else.
- **Settled while building the page** *(2026-12-28)*:
  - **The page is approved** by the owner, with pictures of all its states. How it looks on a phone is left to the phone pass.
  - **The table shows the newest 10** and has a button for all of them, so that the card for restoring doesn't end up below a thousand lines.
  - **Files that the hub can't read** are named below the table with the reason, since they have no time, version or size, and can't be chosen for restoring.
  - **The length of the history** in the switch's text comes from the hub's setting, which is 30 days by default.
  - **A lost answer to Restore** counts as a restore that may have begun: the dialog says so, and doesn't send another one before the state has been read again.
  - **The restart page** shows as soon as a request fails while a restore runs.
  - **Another tab** ends on the sign-in page when somebody comes back to it, at the latest after a minute.
- **Settled before building tasks e and f (ACs 14 to 16)** *(third question pass, 2026-12-27)*:
  - **A refusal comes from the restore** if the agent's certificate is from the hub's own agent CA, names this machine, isn't stored, and was issued no earlier than the newest one stored for it. The backup's time isn't used, since that goes wrong after a second restore. An old stolen key never matches. The words "because the hub was restored" need a row in `last_restore`.
  - **It has a condition code of its own in the API,** `certificateNewerThanRestore`, since the page picks its advice by the code. The connection's state stays `certificateRejected`.
  - **Hosts that hadn't enrolled at the time of the backup** are in the notice too, if their token was issued before the restore: "In the backup, this host was still waiting for its agent."
  - **A certificate that names another machine:** if the hub doesn't know that machine, a new token is right, and the host is in the notice. If it does, the advice is that the agent of the other host answers there, and to check the address. This one isn't in the notice.
  - **A host leaves the notice** when its agent is accepted. The hub only knows a refusal while the agent answers, so a host that doesn't answer isn't among those that need a token.
  - **The restore for the Hosts page comes from an operation of its own** that reads only the database, for every role, since `getBackups` looks at the folder. The hosts come from the list that the page already has.
  - **The sign-in page** says the time of the backup, not its name, which has the hub's version in it.
  - **Replaced data** has words of its own: "restored to the data that it had until …".
  - **If the folder `backups` is missing,** the page gives the command for an ordinary folder that belongs to user 10443, and says that another disk or a share is mounted there instead, with a link to the user page. This way nobody gives the folder under a share to the hub without being told.
  - **Moving the data to another folder** goes by `docker compose stop` and a copy of the whole folder, the replaced data included, not by a backup and a restore. The old volume is removed last, once the hub works.
  - **Moving the master key to a Docker secret:** the page says to delete the replaced data first, or to keep the replaced keys beside it too. The old volume isn't deleted before the hub has started with the secret.
  - **A new machine:** the backup's version or a newer one, the restore before the first start, the old hub stopped. If the address changes, the setting **Hub address** and the firewall rule of Windows agents have to be changed as well.
  - **The user page has one way each** for a disk, NFS and SMB, all mounted at `/mnt/elohim/backups` and with `nofail`, and says which of them were tried.
  - **Commands that no test can run** are in a list in the test, each with the reason, and a command in neither place fails it. The test puts real names in the place of example values.
  - **Also changed with AC 16:** the table in `CLAUDE.md`, `CHANGELOG.md`, and the links on the release page. In ARCHITECTURE §12, "Storage and backups" becomes two sections. The owner sees the wording of what is added to security.md.
  - **Accepted risk** (by the owner, 2026-12-27): after a restore, an agent's key from the time of the backup counts again, also if it was replaced since. Somebody who stole it from the host back then, and who also controls the host's address on the network, can answer in its place until the host gets a new token. They can show false data for this host and receive the hub's commands for it, nothing more. The notice and the user page say to give out the new tokens soon, and to give one to every host that was broken into since the backup. New tokens for every host after every restore were the alternative.
  - **The notice** (approved by the owner with pictures, 2026-12-27) is a banner at the top of the Hosts page, "This hub was restored to 20 Dec 2026, 18:40", with up to three parts:
    - "3 hosts need a new token:", each a link to the host, then why and what to do, once for all of them: "Their agents got a new certificate after that time, so the hub refuses them. For each one, issue a new token in its Settings and run the new command on the host. Do it soon: until then, the hub would still accept the agent's old key."
    - "1 host hasn't answered since the restore:", with the link, and "If it needs a new token, it shows above as soon as it answers." These are the enrolled hosts that are down and weren't seen since the restore.
    - "Hosts that were added after that time aren't in the list any more. Add them again." This part always shows.
  - **Its color** is the one of a warning while it has one of the first two parts, and grey with the last one alone. The row of a refused host says "The agent's certificate is newer than the one the restored hub knows."
  - **An Admin ends it with Dismiss,** for everybody. It goes into the audit log as `restore_notice.dismissed`, and ends the sign-in page's text about the restore too. The others see the button disabled, with the reason. The row in `last_restore` stays, with the time of the dismissal, so refused hosts keep their reason. The next restore shows the notice again.
- **Settled while building the notice** *(2026-12-28)*:
  - **The built notice is approved** by the owner, with pictures, also the part for hosts that had no agent yet in the backup, the page of a refused host, and "The agent of another host answers at this host's address."
  - **Accepted risk** (by the owner, 2026-12-28): the reason goes by the times at which certificates were issued. If the hub's clock was wrong at some time, an old stolen certificate can look newer than the stored one after a restore. The host then says that its certificate is newer than the one the restored hub knows, although somebody else answers there. The connection stays refused, and the advice is the same as for any other refused certificate, so only the reason is wrong. Not explaining these refusals was the alternative.
  - **The reason needs no proof of the key,** as before: the hub refuses in the handshake, before the other side has shown that it holds the key. Nothing is stored or trusted by it.
  - **"Newer than the restored hub knows"** is only said on a hub that was restored at some time.
  - **A host that never had an agent** leaves the notice as soon as it has a new token, since that is all that the notice asks for. If that token runs out or is refused unused, the host is in the notice again, as it needs another one. A refused host leaves it when its agent is accepted.
  - **A host that answers with another problem,** such as an agent that is too old, isn't in the notice. Its row says what is wrong.
  - **A dismissal** reaches other open pages with their next request, within 15 seconds.
- **Settled while writing the user page** *(2026-12-28)*:
  - **The backup line in `compose.yaml` stands above the key's lines,** so that Compose takes the file with the backups and the key as a secret, in whichever order they're changed. The installing page says to move it in an older file.
  - **The app links to the user page of the hub's own version** on GitHub, or to the one on `main` if the version isn't a release's.
  - **Formatting a disk isn't on the page,** since it deletes everything on it. The page says that the disk needs a file system of Linux's.
  - **The password of an SMB share** goes into a file that only root can read, not into `/etc/fstab`.
  - **Tried so far:** a disk with ext4 by hand, and an ordinary folder. NFS and SMB only run with a stand-in for `mount`, and the page says so.
  - **The four additions to security.md are approved** by the owner (2026-12-28): a backup is untrusted until its seal fits, what a restore ends, no key or readable secret in a backup, and what is audited, with the exception for the command.
  - **One command has no test:** changing the Windows firewall rule. A test compares the rule's name with the installer's.

## Acceptance criteria

### The backup folder

1. With the line from `compose.yaml`'s comment, the hub backs up into the folder. Without them, or while the folder is missing, can't be written to or doesn't answer, the hub starts and works as usual, and only backups aren't possible. A share that comes back is used again without a restart.
2. The page shows the kind of file system and the free space. It warns if the folder is on the same file system as the hub's data or on another partition of the same disk, and in no other case.

### Backing up

3. A backup made while the hub is in use holds a consistent copy of each database, and every change in the main database has its entry in the audit log. The metric history is in it unless the setting leaves it out.
4. The master key is in no backup, and neither is any secret in readable form. The search from [m2/second-factor](second-factor.md) AC 15 covers a backup too.
5. A backup that fails or is interrupted leaves no file that looks like a backup. The page says why it failed. Only one backup or restore runs at a time.
6. Only an Admin can back up, restore, delete the data that was moved aside, or change the setting. Each is in the audit log, failures included.

### Restoring

7. `docker compose run --rm elohim-hub restore` lists the backups, and with a name restores that one. It refuses while the hub runs. A backup of an older version is accepted, and the next start updates it.
8. A backup that is incomplete, was changed, has a seal of another key, or comes from a newer version is refused. Nothing has changed by then.
9. On a new machine, with an empty hub, the command asks for the master key and stores it once it fits the backup. If the key is a Docker secret, it says to put the key there instead. The key appears in no output.
10. After a restore, the hub has the data of the backup, no session and no unfinished sign-in. The audit log has an entry with the backup, and who restored it or that it was the command.
11. The replaced data can be restored in the same way, with its master key if that was replaced too. The next restore replaces it once that has worked, and **Delete** or `restore --delete-replaced` removes it. An interruption at any step of a restore leaves the old data or the restored one.

### The page

12. Settings → Backups has the two cards as in the mockup that the owner approved. **Restore** needs a chosen backup and a code from the authenticator app. A recovery code is refused, and wrong codes count as they do on the account page.
13. A restore from the page ends on the sign-in page of the restored hub, without anybody restarting it. If the restored hub has another certificate, the browser refuses it until the page is reloaded, which the page says.

### Hosts after a restore

14. After a restore, the Hosts page says which backup the hub was restored from, that hosts added since then have to be added again, and which hosts need a new token. Each of these says why its agent is refused and what to do. With a new token and its command the host is up again, and is no longer in the notice. Hosts that haven't answered since the restore are named apart. An Admin can dismiss the notice for everybody, which is in the audit log.

### Docs

15. A user page leads through setting up the backup folder on another disk and on a share, backing up, restoring on the same and on a new machine, moving the data to another folder, and moving the master key to a Docker secret. Tests run its commands as they are written, as far as they can run in a container.
16. [Installing the hub](../../installing-the-hub.md), `compose.yaml`'s comments, [ARCHITECTURE](../../ARCHITECTURE.md) and [security.md](../../standards/security.md) are current.

## Out of scope

- Schedules, deleting old backups automatically, and alerts on failed ones ([ARCHITECTURE §10.4](../../ARCHITECTURE.md#104-backups)).
- The snapshot from before an update, the metric history on an older hub, and the page on getting back in (`m2/upgrade`).
- Downloading a backup in the browser, or uploading one.
- Encrypting backups. The hub's secrets in them are encrypted with the master key already. The rest, such as usernames, password hashes and the audit log, is as private as the folder.
- Restoring after the master key was changed (`m2/master-key-rotation`).
