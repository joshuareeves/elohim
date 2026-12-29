# Backing up the hub

This page leads through setting up a folder for the backups, backing up, and restoring the hub on the same machine or on a new one. It also says how to move the hub's data or its master key on the same machine.

Open a root shell on the hub's machine (`su -`, or `sudo -i`), and go to the hub's folder. All commands on this page are for that shell, unless it says otherwise:

```sh
cd /opt/elohim-hub
```

Paste each block of commands as a whole. If it shows an error, don't go on to the next step. If the hub is stopped then, `docker compose up -d` starts it again.

## What is in a backup

A backup is one file. It has all settings, users, hosts and the audit log and, unless you turn that off, the history for the charts.

**The master key is in no backup.** You need it to restore the hub on a new machine, so [save it](installing-the-hub.md#save-the-master-key) if you haven't yet. The hub's `compose.yaml` isn't in a backup either.

**Keep the backups private.** The hub's secrets in them are encrypted with the master key. The rest isn't: usernames, the hashes of the passwords, your hosts and the audit log. The hub asks for files that only its own user can read. A network share, or a drive without Linux's permissions, may not keep to that, so check who can open the share.

## Set up the backup folder

The hub backs up into the folder `/mnt/elohim/backups` of its machine. Use another disk or a network share for it: a backup on the hub's own disk is lost along with the hub.

Tried so far are a disk with ext4 and an ordinary folder. The ways for NFS and SMB are tested with a stand-in, but not with a real share yet.

1. Make the folder:

   ```sh
   install -d -m 0755 /mnt/elohim /mnt/elohim/backups
   ```

   It belongs to root, and has to stay that way if you use a disk or a share: while that isn't mounted, the hub then can't write to the folder, and says so. Otherwise it would back up onto its own disk.

2. Choose one: [another disk](#another-disk), [an NFS share](#an-nfs-share), [an SMB share](#an-smb-share) or [an ordinary folder](#an-ordinary-folder). Then go on with [the line in `compose.yaml`](#the-line-in-composeyaml).

   The lines for `/etc/fstab` have `nosuid,nodev,noexec`. Without that, somebody who can write to the disk or the share from elsewhere could become root on this machine.

### Another disk

The disk needs a file system of Linux's, such as ext4, that is only for the backups. Making one deletes everything on the disk, so this page leaves that to you.

1. Find the UUID of the disk's file system:

   ```sh
   lsblk -f
   ```

2. Add this line to `/etc/fstab`, with your UUID and the kind of your file system:

   ```text
   UUID=0a3407de-014b-458b-b5c1-848e92a327a3 /mnt/elohim/backups ext4 nofail,nosuid,nodev,noexec 0 2
   ```

   With `nofail`, the machine also starts without the disk.

3. Mount the disk, and give it to the hub's user alone:

   ```sh
   mount /mnt/elohim/backups
   mountpoint /mnt/elohim/backups &&
     chown 10443:10443 /mnt/elohim/backups &&
     chmod 0700 /mnt/elohim/backups
   ```

   It has to say that the folder is a mountpoint. If it says that it isn't, check the UUID: `mount` doesn't complain about a wrong one here.

### An NFS share

The machine needs the package `nfs-common` (Debian, Ubuntu) or `nfs-utils` (most others). On the server, let only the hub's machine use the share, since the backups cross the network unencrypted. The hub writes as the user with the number 10443: the shared folder has to belong to that user, or the server has to count all users as one who may write there.

1. Add this line to `/etc/fstab`, with your server and its folder:

   ```text
   192.0.2.20:/backups /mnt/elohim/backups nfs nofail,nosuid,nodev,noexec 0 0
   ```

   With `nofail`, the machine also starts without the share.

2. Mount the share:

   ```sh
   mount /mnt/elohim/backups
   mountpoint /mnt/elohim/backups
   ```

   It has to say that the folder is a mountpoint.

### An SMB share

The machine needs the package `cifs-utils`. On the server, make a user who may write to the share, and nothing else.

1. Make a file for that user's name and password, which only root can read:

   ```sh
   touch /etc/elohim-backup-share &&
     chmod 0600 /etc/elohim-backup-share
   ```

   Open it in an editor, and write these two lines into it, with your user and password:

   ```text
   username=elohim-backup
   password=the password of that user
   ```

2. Add this line to `/etc/fstab`, with your server and the share's name:

   ```text
   //192.0.2.20/backups /mnt/elohim/backups cifs credentials=/etc/elohim-backup-share,uid=10443,gid=10443,file_mode=0600,dir_mode=0700,seal,nofail,nosuid,nodev,noexec 0 0
   ```

   With `nofail`, the machine also starts without the share. With `seal`, the backups cross the network encrypted. That needs SMB 3. If mounting fails because the server is too old for it, leave out `seal,`. Then others in your network may be able to read them on their way.

3. Mount the share:

   ```sh
   mount /mnt/elohim/backups
   mountpoint /mnt/elohim/backups
   ```

   It has to say that the folder is a mountpoint.

### An ordinary folder

This is for when something else copies the backups to another machine or disk. Only do this if you mount nothing at the folder:

```sh
install -d -o 10443 -g 10443 -m 0700 /mnt/elohim/backups
```

The hub warns that the folder is on the same disk as its data, if it is.

### The line in `compose.yaml`

1. In the hub's `compose.yaml`, find this line:

   ```yaml
         # - "/mnt/elohim:/var/lib/elohim-hub-backup:rslave"
   ```

   Take away the `# `, so that the line looks like this:

   ```yaml
         - "/mnt/elohim:/var/lib/elohim-hub-backup:rslave"
   ```

   With `rslave`, a disk or a share that is mounted later, or that comes back, shows up in the hub without a restart.

   If your file is from `v0.1.0-alpha.1`, it doesn't have the line. [Update the hub](updating-the-hub.md) first, and then add the line right below `    volumes:`, the one with four spaces in front.

2. Start the hub with it:

   ```sh
   docker compose up -d
   ```

   If Docker says that `/mnt/elohim` "is not a shared or slave mount", run this, and then `docker compose up -d` again:

   ```sh
   mount --make-rshared /
   ```

   That only holds until the machine restarts. Have the machine run it at each start, before Docker. Machines with systemd don't need it.

3. In the hub, open **Settings → Backups**. It shows what kind of folder it is and how much space is free there, or says what is wrong.

If a disk or a share was off when the machine started, mount it once it's back, with `mount /mnt/elohim/backups`. The hub doesn't need a restart.

The hub's pages always call the folder `/mnt/elohim/backups`, also if you put another one in front of the colon in that line.

## Back up

Open **Settings → Backups** and press **Back up now**. The hub goes on working meanwhile. Only an Admin can back up and restore.

- **"Include metric history"** decides if the history for the charts is in the backup. That is by far the largest part. Without it, a restored hub starts with empty charts.
- **The hub's own disk** needs room for a copy of its data while it backs up.
- **The hub doesn't back up by itself yet,** and doesn't delete old backups. To delete one, delete its file.
- **Don't rename the files.** The hub neither lists nor restores a backup with another name. It works again once it has its old name.
- **A file that ends in `.tar.partial`** is one that wasn't finished. The hub deletes it, unless it was cut off at a bad moment. If one is still there while no backup runs, delete it.

## Restore on the same machine

**Everything in the hub goes back to the time of the backup:** settings, users, hosts, the audit log and, if the backup has them, the charts. The hub keeps the data that it has now until the next restore has worked, so you can [go back to it](#go-back-to-the-replaced-data). For that, its disk needs room for both.

**On the page:** under **Settings → Backups**, choose a backup, press **Restore**, and enter a code from your authenticator app. A recovery code doesn't work there. The hub restarts by itself, and the page ends at the sign-in.

**With the command,** if the hub doesn't work or you can't sign in (try [Getting back in](getting-back-in.md) first):

1. List the backups:

   ```sh
   docker compose run --rm elohim-hub restore
   ```

2. Stop the hub, and restore the backup, with its name from the list:

   ```sh
   docker compose stop
   docker compose run --rm elohim-hub restore elohim-backup-20261227T150405Z-v0.1.0.tar
   ```

   If the backup needs another master key than the hub's, the command asks for it. Paste the whole line that you saved. It isn't shown. If your key is [a Docker secret](installing-the-hub.md#the-master-key-as-a-secret), the command says which key to put into its file instead. Keep the old one for as long as you may want to go back to the replaced data.

3. Start the hub:

   ```sh
   docker compose up -d
   ```

## After a restore

These steps are also for a hub that has [gone back to the version before](updating-the-hub.md#go-back-to-the-version-before) with the command `restore`. The time of the backup is then the time right before the update.

1. **Sign in as you did then,** with the password, the authenticator and the recovery codes from the time of the backup. The first code from the app can take up to a minute to work. If somebody had a temporary password, make them a new one.
2. **Do again what you did since the backup to keep somebody out.** A user whom you removed, or whose role you changed, has the old account and role again. Old passwords, authenticators and used recovery codes work again too, also for somebody who got hold of them.
3. **The browser may warn you about the certificate again,** if the hub had another one then. Reload the page, and [compare the fingerprint](installing-the-hub.md#open-it-in-the-browser) with the last one in the log. If you had replaced the certificate because somebody else may have its key, [replace it again](installing-the-hub.md#the-hubs-certificate) now.
4. **Open Hosts.** A notice at the top says what is left to do:
   - **Hosts that need a new token:** their agents got a new certificate after the backup, which happens about every 20 days, or weren't installed yet. For each one, use **Issue new token** in the host's Settings, and run the new command on the host.

     **Do it soon.** Until then, the hub accepts the key that the agent had at the time of the backup. Somebody who has stolen that key, and can take over the host's address in your network, could answer in the agent's place.
   - **Hosts that haven't answered since the restore:** if one of them needs a new token, the notice says so once it answers.
   - **Hosts that you added after the backup** aren't in the hub any more. Add them again. If the agent is installed already, the new command replaces it.

   Once all is done, press **Dismiss**.
5. **Give a new token to every host that somebody broke into since the backup,** also if the notice doesn't name it. The hub would accept a key that was stolen there again.

### Go back to the replaced data

The data from before the restore is in the same list on the page, as "Before the restore on" and the time. With the command, it's called `replaced-data`:

```sh
docker compose stop &&
  docker compose run --rm elohim-hub restore replaced-data &&
  docker compose up -d
```

The two then change places, so you can go back once more. What the hub recorded since the restore isn't in this data, also not in its audit log and charts. The same steps [after a restore](#after-a-restore) are left to do.

**If that data is from a newer version of the hub,** because you went back to the version before, the page doesn't restore it. In `compose.yaml`, first put the line of the newer version back, as in [the first step of an update](updating-the-hub.md#update). Then run the commands above.

If you don't need this data any more, press **Delete** beside it on the page, or use these commands. **Both delete it for good:**

```sh
docker compose stop &&
  docker compose run --rm elohim-hub restore --delete-replaced &&
  docker compose up -d
```

## Restore on a new machine

You need the backup, the master key that you saved, and a version of the hub that is the same as the backup's or newer. The backup's version is at the end of its name.

1. **Stop the old hub for good,** if its machine still runs. Two hubs with the same data lock each other out of the agents. On the old machine, with the hub's folder there:

   ```sh
   cd /opt/elohim-hub &&
     docker compose down
   ```

   That leaves its data where it is. If the old machine is broken, don't let it start in your network again with the hub on it.

2. On the new machine, follow the first two steps of [Start the hub](installing-the-hub.md#start-the-hub), and no further. **Don't make a new master key, and don't start the hub yet.** If you have started it, that does no harm: run `docker compose stop`. The other [choices](installing-the-hub.md#choices-before-the-first-start) there don't have to be the same as on the old machine.

   If you want the master key as a Docker secret, change `compose.yaml` as in the last step of [The master key as a secret](installing-the-hub.md#the-master-key-as-a-secret). These commands make the file for it, with bash, which they start themselves. They ask for the key and don't show it: paste the whole line that you saved, and press Enter.

   ```sh
   install -d -m 0700 /etc/elohim-hub
   bash -c '
     umask 377
     set -C
     read -rsp "Paste the master key, and press Enter: " key &&
       [[ $key == elohim-master-key-v1:* ]] &&
       echo "$key" >/etc/elohim-hub/master.key &&
       chown 10443:10443 /etc/elohim-hub/master.key &&
       echo "The key is saved."
   '
   ```

   If they don't end with "The key is saved.", run them again. If they say that the file exists, it has another key. Put that one aside first:

   ```sh
   mv -n /etc/elohim-hub/master.key /etc/elohim-hub/master.key.old
   ```

3. [Set up the backup folder](#set-up-the-backup-folder) with the disk or the share that has the backups, but don't run `docker compose up -d` there. For an ordinary folder, copy the backup into it, and give it to the hub's user:

   ```sh
   chown 10443:10443 /mnt/elohim/backups/elohim-backup-*.tar
   ```

4. List the backups. The list says that they need a master key which the hub doesn't have, unless you made the secret:

   ```sh
   docker compose run --rm elohim-hub restore
   ```

5. Restore one, with its name from the list. The command asks for the master key. Paste the whole line that you saved. It isn't shown:

   ```sh
   docker compose run --rm elohim-hub restore elohim-backup-20261227T150405Z-v0.1.0.tar
   ```

6. Start the hub, and go through [After a restore](#after-a-restore):

   ```sh
   docker compose up -d
   ```

7. [Add the new machine](installing-the-hub.md#add-the-hubs-own-machine) to the hub, if you want to watch it too.

**If the new machine has another address than the old one,** some things still have the old one:

- **Hub address**, under **Settings → Agent distribution**, if you use it. Do this one first: the commands for Windows machines take the address from there.
- **The firewall of each Windows machine** with an agent. In PowerShell as an administrator there, with the new address:

  ```powershell
  Set-NetFirewallRule -Name elohim-agent -RemoteAddress 192.0.2.11
  ```

- **Every other firewall** that lets only the hub in to TCP port 7475.

The browser warns about the hub's certificate at the new address too. Its fingerprint is the one from the time of the backup.

## Move the data to another folder

This moves the data out of Docker's volume into a folder on another disk of the same machine, with the data from before the last restore.

1. Mount the disk and make the folder, as in the first step of [The data on another disk](installing-the-hub.md#the-data-on-another-disk).

2. Stop the hub, and copy its data:

   ```sh
   docker compose stop elohim-hub &&
     data=$(docker volume inspect --format '{{.Mountpoint}}' elohim-hub-data) &&
     rmdir /mnt/disk/elohim-hub &&
     cp -a "$data" /mnt/disk/elohim-hub
   ```

   If the data is in a folder already, put that one's path after `data=`, in place of everything up to the `&&`.

   The new folder has to be empty: `rmdir` fails otherwise. So a second run doesn't put the old data over newer. If the copy itself failed, delete the new folder and begin again with step 1.

3. Change `compose.yaml`, as in the second step of [The data on another disk](installing-the-hub.md#the-data-on-another-disk), and start the hub:

   ```sh
   docker compose up -d
   ```

4. Open the hub, sign in, and check that everything is there. Only then remove the old volume. **This deletes the old data for good:**

   ```sh
   docker volume rm elohim-hub-data
   ```

## Move the master key to a Docker secret

[The master key as a secret](installing-the-hub.md#the-master-key-as-a-secret) says what that is good for. Before you begin, [save the key](installing-the-hub.md#save-the-master-key), if you haven't yet. Don't make a new one: the hub's secrets are encrypted with the one that it has.

1. Stop the hub, and copy the key:

   ```sh
   docker compose stop elohim-hub &&
     keys=$(docker volume inspect --format '{{.Mountpoint}}' elohim-hub-key) &&
     install -d -m 0700 /etc/elohim-hub &&
     cp -a "$keys"/master.key* /etc/elohim-hub/
   ```

   If a restore has replaced the key, this also copies the one from before, as `master.key.replaced-` and its ID. The hub doesn't find that one by itself any more: to go back to the replaced data, you have to put it in the place of `master.key`. Keep it for as long as that data. Or [delete the data](#go-back-to-the-replaced-data) before you begin.

2. Change `compose.yaml`, as in the last step of [The master key as a secret](installing-the-hub.md#the-master-key-as-a-secret), and start the hub:

   ```sh
   docker compose up -d
   ```

3. Open the hub, and sign in. Only then remove the old volume. **This deletes the keys in it for good:**

   ```sh
   docker volume rm elohim-hub-key
   ```

## If something is wrong

This table goes by a few words of what the hub says, on its page, in the answer of the command or in its log.

| What the hub says | What to do |
|---|---|
| "has no backup folder yet", "No folder for backups is set up" | The line in `compose.yaml` is missing: see [The line in `compose.yaml`](#the-line-in-composeyaml). |
| "is missing in the folder of the machine" | There is no `/mnt/elohim/backups`: see [Set up the backup folder](#set-up-the-backup-folder). |
| "can't write to the backup folder", "can't read the backup folder" | Most likely the disk or the share isn't mounted: run `mount /mnt/elohim/backups`. If it is, the user with the number 10443 isn't allowed to use it. |
| "doesn't answer", "hasn't answered for" | The share or its server is off, or can't be reached. The rest of the hub works without it. |
| "still waiting for the backup folder", "hasn't finished with the folder" | A backup or a restore began before the share stopped answering. Get the share back, and it ends by itself. |
| "on the same disk as the hub's data" | The backups are on the hub's own disk. If they should be on another one or on a share, that isn't mounted. If nothing should be mounted there, copy the backups to somewhere else yourself. |
| "no space left on device" | It also says how much is free and how much is needed. Make room on that disk. If the hub's own disk is full, you can [delete the replaced data](#go-back-to-the-replaced-data). |
| "hasn't started properly with its current data yet", "hasn't started with its current data yet" | Don't delete the replaced data before the hub has started: it could be the only copy that works. |
| "needs the master key with the ID" | The backup was made with another key than the hub has now. Restore it with [the command](#restore-on-the-same-machine), which asks for the key. |
| "mounted from outside" | Your key is a Docker secret. Put the key with the ID that it names into `/etc/elohim-hub/master.key`, and restore again with the command. |
| "from a newer version of the hub" | [Update the hub](updating-the-hub.md#update) to that version or a newer one, and restore again. |
| "it's incomplete", "is incomplete or was changed" | The file can't be used. Take another backup. |
| "its name isn't the one that it was made with" | Give the file its old name back. |
| "there is no snapshot with this name" | Take the name from the hub's log, or from the list that `docker compose run --rm elohim-hub restore` shows. |
| "the hub's audit log is damaged, and would be lost" | [Going back to the version before](updating-the-hub.md#go-back-to-the-version-before) keeps the audit log, which isn't possible now. Restore a backup instead. |
| "a hub is running with this data folder" | Run `docker compose stop`, and the command again. |
| "restore a backup into an empty data folder" | A disk error has most likely damaged the hub's data. In `compose.yaml`, put a new folder in the place of the data's, as in [The data on another disk](installing-the-hub.md#the-data-on-another-disk), and restore a backup with the command. The old data stays where it is. |
| "can be neither restored nor deleted by the hub", "couldn't delete the data that an earlier restore had replaced" | A disk error has most likely damaged the replaced data. [Delete it by hand](#delete-replaced-data-by-hand). |

If the hub doesn't start after a restore, look at [its log](installing-the-hub.md#if-the-hub-doesnt-start). You can [go back to the replaced data](#go-back-to-the-replaced-data) then too.

### Delete replaced data by hand

The hub's message names the folder, which is `replaced-data` or begins with `outdated-data-`. Put that name at the end of these commands. **They delete the folder for good, so check the name:**

```sh
data=$(docker volume inspect --format '{{.Mountpoint}}' elohim-hub-data) &&
  rm -r "$data/replaced-data"
```

If your data is in a folder of the machine, delete the folder with that name in there instead.

If the restore had replaced the master key too, the old one stays beside the hub's, as `master.key.replaced-` and its ID. Delete it once you have no backup any more that needs it.
