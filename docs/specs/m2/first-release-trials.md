# Trials on real machines: m2/first-release

The steps of the spec [first-release](first-release.md), ACs 2 to 8, 10 and 12, and what came of them. Each run needs the owner's OK first. The owner does the steps, by the user pages, and says what they see. Setup tokens, enrollment tokens, passwords, recovery codes and the master key stay with the owner. The results have no names, addresses or domains.

**In every run:** where a page is unclear or wrong, that is a result too. Before the first change to a machine, note what runs on it (`docker ps`), and compare at the end.

## 1. The hub on its machine (AC 2)

A Raspberry Pi 5 with Docker. **Changes:** `/opt/elohim-hub` and `/opt/elohim-agent`, two containers with their images, volumes and the hub's network, and port 443 and 7475. **Undone** by run 8.

1. Look first, without changing anything: a 64-bit system, the versions of Docker and Compose, the right time, enough space, and nothing on ports 443 and 7475.
2. [Installing the hub](../../installing-the-hub.md), from "Start the hub" to "Add the hub's own machine". One known difference: the page's link to the newest release leads nowhere before `v0.1.0`, so `compose.yaml` comes from the page of `v0.1.0-beta.2`.
3. The master key is saved, and its copy is deleted.
4. The hub's own machine is up in the hub, with its figures.
5. Restart the machine. The hub and the agent are back by themselves, and the hub needs no new token. The machine's other containers are back too.

## 2. A visitor (AC 3)

A Windows 11 PC. **Changes:** an exception for the certificate in each browser.

1. In Chrome, Edge and Firefox: what the warning looks like, what the way to the certificate is called, and which SHA-256 fingerprints are shown. Compare each with the page and with the hub's log.
2. Sign in from the PC. The hub's log has the PC's address, not one of Docker's.

## 3. The native agent on ARM (AC 4)

Another Raspberry Pi. **Changes:** what the install command makes: the service, the program and the state folder. **Undone** with [Removing the agent](../../removing-the-agent.md#linux).

1. Add it in the hub as a Linux machine, and paste the command.
2. It's up, with its figures. What it did before still works.

## 4. The agent on TrueNAS (AC 4)

**Changes:** a custom app with its image and volume. **Undone** by deleting the app with its images.

1. Add it in the hub as "Docker or TrueNAS app", and paste the text as a custom app.
2. It's up, with its figures. Compare the space of the pools with TrueNAS's own page.

## 5. Backups and restoring (ACs 5 and 6)

The TrueNAS and the hub's machine. **Changes:** a user, a dataset and an NFS share on the first, which stay. A line in `/etc/fstab`, perhaps the package `nfs-common`, and for a few minutes a firewall rule on the second.

1. On the TrueNAS: a user with the ID 10443, without a password and without SMB; a dataset that belongs to it, mode 0700, with a quota; an NFS share of it for the hub's machine alone.
2. [Backing up the hub](../../backing-up-the-hub.md): the folder, the NFS share, and the line in `compose.yaml`. Then back up, with the metric history.
3. Block the NFS server on the hub's machine alone, with a table of its own that a restart would remove as well:
   ```sh
   nft add table ip elohim-trial
   nft 'add chain ip elohim-trial output { type filter hook output priority 0; }'
   nft add rule ip elohim-trial output ip daddr 192.0.2.20 tcp dport 2049 drop
   ```
   This takes it away again:
   ```sh
   nft delete table ip elohim-trial
   ```
4. Blocked before a backup, during one, and while the hub is restarted: the other pages work, **Settings → Backups** says what is wrong, and `docker compose stop` ends. After each, take the block away: backups work again without a restart of the hub.
5. Restart the machine with the NFS service unreachable, if that is possible without disturbing others. Otherwise unmount the share: the hub says that it can't write, and nothing lands on its own disk.
6. A last backup. Then, **after checking that the master key is saved and the backup is in the list,** delete the hub with its volumes (`docker compose down --volumes` in the hub's folder), and follow "Restore on a new machine".
7. Everything is back. The hosts are up, or the notice names them as needing a new token, and that works.

## 6. Windows 11 with an agent (AC 7)

The PC from run 2. **Changes:** what the install command makes: the service, the program, the state folder and a firewall rule. **Undone** at the end of run 7.

1. Look first: Microsoft Defender's protection in real time is on; whether Smart App Control is on.
2. Enter **Hub address** in the hub, add the PC, and paste the command into Windows PowerShell as an administrator. Defender leaves the program alone, and the PC is up.
3. From a machine other than the hub's, port 7475 can't be reached.
4. Restart the PC. The agent is back without a new token.

**The figures (AC 8),** on each of the four machines once its agent runs: during a large download, compare the hub's network rates with the machine's own over the same minute, and look for an adapter that is listed twice.

## 7. Updating to `v0.1.0-beta.3`, and back (AC 10)

1. [Updating the hub](../../updating-the-hub.md) to `beta.3`, with "Check that it works".
2. "Go back to the version before", to `beta.2`. The hosts are up.
3. Update again.
4. [Update the agents](../../updating-agents.md) from the hub, one after the other. On the PC, with Defender on.
5. On TrueNAS: stop and start the app, which brings the old version back, and update again. Then put a new bundle in the place of the app's text by hand.
6. Remove the agent from the PC. Nothing of it is left, also after a restart.

## 8. Wiping the trial (AC 12)

1. Remove the agents of runs 1, 3 and 4 with [Removing the agent](../../removing-the-agent.md).
2. Remove the hub with its volumes and its image, and delete the trial's backups from the share. The user, the dataset, the share and the line in `/etc/fstab` stay for the real hub.
3. `docker ps`, the images and the volumes are as they were before run 1.

## Results

None yet.
