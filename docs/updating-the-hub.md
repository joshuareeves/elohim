# Updating the hub

This page leads through updating the hub, checking that the new version works, and going back to the version before if it doesn't.

Open a root shell on the hub's machine (`su -`, or `sudo -i`), and go to the hub's folder. All commands on this page are for that shell:

```sh
cd /opt/elohim-hub
```

Paste each block of commands as a whole. If it shows an error, don't go on to the next step. If Docker couldn't download a version, the hub goes on running as it was: compare the `image:` line with the one on the page of that release, and run the block again.

## Before you update

1. **Read the page of the new release.** You find it in [the list of releases](https://github.com/joshuareeves/elohim/releases). If it has a part "Before you update", do that first. You can skip versions, but then read that part on the pages in between too.
2. **Back up the hub:** open **Settings → Backups** and press **Back up now**. [Backing up the hub](backing-up-the-hub.md#set-up-the-backup-folder) says how to set that up. You don't need the backup to go back to the version before, but it still helps if something else goes wrong. `v0.1.0-alpha.1` can't back up yet, so skip this step there. There is also no way back to it.

## Update

If the `image:` line in your `compose.yaml` ends with `:latest"`, go on at [If you don't want to name a version](#if-you-dont-want-to-name-a-version) instead.

1. In `compose.yaml`, find the line that begins with `image:`. Put `# ` in front of its `image:`, and put the line from the new release's page above it. The two then look like this, with your versions and with 64 letters and digits in place of the dots:

   ```yaml
       image: "ghcr.io/joshuareeves/elohim-hub:v0.2.0@sha256:..."
       # image: "ghcr.io/joshuareeves/elohim-hub:v0.1.0@sha256:..."
   ```

   The line with the `#` does nothing. It's there in case you want to go back. If you have lost it, the page of that release has it too. An even older one can be deleted.

2. Start the new version:

   ```sh
   docker compose up -d
   ```

   Docker downloads it first. The hub can't be reached for a few seconds then.

## Check that it works

1. Look at the hub and its log:

   ```sh
   docker compose ps
   docker compose logs
   ```

   If it says "Restarting", or the hub isn't in the list, the new version doesn't start. [If the hub doesn't start](installing-the-hub.md#if-the-hub-doesnt-start) says where to look. If that doesn't help, [go back](#go-back-to-the-version-before).

2. Open the hub in the browser, or reload its page. Sign out, and sign in again.
3. Open **Settings → Agent distribution**. The new version stands under **Hub release**. If it's still the old one, look at the `image:` lines in `compose.yaml`, and start the new version again. With `latest`, there may be no newer one yet.
4. Open **Hosts**. After a minute at most, the hosts that were up before are up again, and the charts on their pages go on.

If something is wrong, [go back](#go-back-to-the-version-before) soon: going back can lose what you change in the hub from now on. If all is well:

5. [Update the agents](updating-agents.md), one machine first. Until then, they go on working as they are.
6. The old version stays on the disk. If you like, remove the versions that nothing uses. Going back then downloads the old one again:

   ```sh
   docker image prune --all --force --filter label=elohim.component=hub
   ```

## Go back to the version before

**What you lose:** nothing, if the update changed nothing in the hub's main database. Otherwise your settings, users and hosts go back to how they were right before the update. What you changed since then is gone, such as a new host. The audit log and the charts keep everything.

The hub keeps the data that it has now until the next restore has worked. For that, its disk needs room for a copy of the audit log and the charts, up to about 1 GB.

**There is no way back to `v0.1.0-alpha.1`:** it can't use the newer data, and changes nothing. If you have tried it, [put the new line back](#if-that-doesnt-work). If the new version doesn't work, look for a newer one in [the list of releases](https://github.com/joshuareeves/elohim/releases).

1. The next step deletes the log of the new version. To keep it, for example to report what is wrong:

   ```sh
   (umask 077; docker compose logs >hub-log.txt)
   ```

   Only root can read this file. It has the addresses of the computers that used the hub, so look through it before you pass it on.

2. In `compose.yaml`, take away the `# ` in front of the old line's `image:`, and put it in front of the new line's. If the old line isn't there any more, take it from the page of that release. Then start the old version:

   ```sh
   docker compose up -d
   ```

3. Wait a few seconds, and look at it:

   ```sh
   docker compose ps
   docker compose logs
   ```

   **If it doesn't say "Restarting",** and you can sign in, you're done, and have lost nothing.

4. **If it says "Restarting"** and the log has "the main database has schema version", the old version can't use the data. It has changed nothing. At the end of that line, the log names the data from before the update, which begins with `before-update-`. Put that name in the place of the one here:

   ```sh
   docker compose stop &&
     docker compose run --rm elohim-hub restore before-update-20261228T091500Z-v0.1.0 &&
     docker compose up -d
   ```

   `restore` also works in the new version, before you change the lines, as long as the old line is back when you start the hub. Without a name, it lists what there is.

5. Go through [After a restore](backing-up-the-hub.md#after-a-restore).

**Agents that you have updated already** go on working with the older hub. You don't have to do anything about them.

**To try the new version again,** begin with [Before you update](#before-you-update). If you want what you changed in it back as well, [go back to the replaced data](backing-up-the-hub.md#go-back-to-the-replaced-data).

### If that doesn't work

- **The log has "the main database has schema version", but names no data that begins with `before-update-`,** for example because it says "There is no data from before the update", or because the old version is `v0.1.0-alpha.1`: in `compose.yaml`, put the new line back and start that version again, with `docker compose up -d`. The hub then works as it did before you tried. If you have a backup from before the update, you can restore that instead, as below.
- **The log says "malformed database schema":** the old version can't even read the newer data. It has changed nothing, so go on as if the log had "the main database has schema version". If you leave out the name in the second command, it lists the data from before the update.
- **The log says something else:** see [If the hub doesn't start](installing-the-hub.md#if-the-hub-doesnt-start).
- **The command says something else:** look for it in [the table for backups and restores](backing-up-the-hub.md#if-something-is-wrong). To use the hub until you know more, put the new line back and start that version again.
- **The other way back is a backup from before the update.** With the old line in `compose.yaml`, [restore it with the command](backing-up-the-hub.md#restore-on-the-same-machine). The audit log and the charts then go back to that time too.

## If you don't want to name a version

The line in `compose.yaml` can also be this:

```yaml
    image: "ghcr.io/joshuareeves/elohim-hub:latest"
```

**Note the version before you update.** It stands in **Settings → Agent distribution**, under **Hub release**. If you didn't, `docker compose run --rm elohim-hub restore` lists your backups and the data from before updates, and each name has the version that the hub had then.

Docker stays on the version that it has downloaded until you ask for the newest:

```sh
docker compose pull
docker compose up -d
```

Then go on with [Check that it works](#check-that-it-works).

**`latest` leaves out versions for trials,** such as `v0.2.0-beta.1`. So it's only there once the first version that isn't for trials is out, and until then Docker can't find it. If your hub runs a version for trials, `latest` can be an older one: name the version until a newer one is out that isn't for trials.

**To go back,** follow [Go back to the version before](#go-back-to-the-version-before). In its second step, put the line from the page of the old version's release above the one with `latest`, and `# ` in front of the `image:` of that one.
