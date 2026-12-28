# Installing the hub

> **Not released yet.** This page describes the first release, `v0.1.0`. Hubs before that version are for trials only.

The hub is the part of Elohim that you open in the browser. It runs in Docker on one Linux machine and connects to the agents on your other machines. This page leads from a machine without the hub to your first sign-in, and then to adding that machine as the first one.

## What you need

- **A 64-bit Linux machine that is always on,** with an Intel or AMD processor (amd64) or an ARM one (arm64), such as a Raspberry Pi with a 64-bit system.
- **Docker Engine 20.10 or later, with Docker Compose v2.** [Docker's own page](https://docs.docker.com/engine/install/) says how to install both. The hub doesn't support Docker Desktop or Docker's [rootless mode](https://docs.docker.com/engine/security/rootless/).
- **A fixed IPv4 address** for the machine, under which you find the hub.
- **The right time** on the machine. The codes that you sign in with depend on it.
- **Port 443 free** on the machine. If another program uses it, choose [another port](#another-port).
- **A local disk.** The hub's data can't be on a network share. If Docker's own disk isn't the right one, for example an SD card, use [a folder on another disk](#the-data-on-another-disk).
- **An authenticator app** on your phone, one that shows codes of 6 digits. You can't sign in without one.

**The hub doesn't belong on the internet.** Don't forward a port to it in your router. A firewall on the machine itself isn't enough: the ports that Docker opens go past `ufw`, and `firewalld` lets them in. To reach the hub from elsewhere, connect to your network with a VPN.

## Start the hub

Open a root shell on the machine (`su -`, or `sudo -i`). All commands on this page are for that shell.

1. Make a folder for the hub and go there:

   ```sh
   mkdir -p /opt/elohim-hub
   cd /opt/elohim-hub
   ```

2. Get the file `compose.yaml` from the page of the [newest release](https://github.com/joshuareeves/elohim/releases/latest), where it's among the files at the end, and save it in that folder. If the machine has no browser, open the file on your computer and paste its text into an editor on the machine. Don't take the one from the source code: it doesn't name a version.

   If you want the data on another disk, or the master key outside of Docker's volumes, [change the file now](#choices-before-the-first-start). Later, that takes [more steps](backing-up-the-hub.md#move-the-data-to-another-folder).

3. Start the hub:

   ```sh
   docker compose up -d
   ```

4. Look at its log:

   ```sh
   docker compose logs
   ```

   Look for two lines in it, which don't have to be the last ones: the one with `"setup_token"`, with which you create the first user, and the one with `"certificate_fingerprint"`, which you compare in the browser. If they aren't there yet, wait a few seconds and look again. If they don't come, see [If the hub doesn't start](#if-the-hub-doesnt-start).

The token is valid for an hour. For a new one, restart the hub and look at the log again:

```sh
docker compose restart
```

The lines of earlier starts stay in the log, so always take the last token and the last fingerprint. `docker compose up -d` doesn't give a new token while the hub runs.

**The hub contacts GitHub by itself** after its first start and after each update. It fetches the signed list of its version's files there, which it needs to add and update machines. GitHub then sees your public IP address, as it does when Docker fetches the image.

## Open it in the browser

Open `https://` and the machine's address, for example `https://192.0.2.10`. The `https://` is needed.

**The browser warns you, which is right.** The hub made its certificate itself, so the browser can't know if it's really your hub that answers. You can: compare the certificate's fingerprint with the one in the log **before you go on**.

1. Open the certificate:
   - in Chrome or Edge, click "Not secure" in the address bar and then "Certificate details";
   - in Firefox, click "Advanced" and then "View the site's certificate".
2. Compare its SHA-256 fingerprint with `"certificate_fingerprint"` in the log. Take the certificate's, not the public key's, if the browser shows both. Colons, spaces and capital letters don't matter.
3. If the two are the same, go back to the warning, click "Advanced", and proceed to the address. If they aren't, don't go on: check that you opened the right address and took the last fingerprint in the log.

Do this once in each browser that you use. Chrome forgets it after a week and warns again, so keep the fingerprint where you find it, for example in your password manager.

## Create the first user

The first user is an admin.

1. "Set up this hub" asks for the token from the log, and for a username and a password of your choice. Press **Create admin**.
2. Scan the QR code with your authenticator app, enter the code that the app shows, and press **Turn on and sign in**.
3. Save the recovery codes, which show only once. Each one works once in place of the app's code, for when you don't have your phone. Then press **Continue**.

You're signed in.

## Save the master key

At its first start the hub made a key that encrypts its secrets, the master key. Save it somewhere else than on this machine, best in your password manager. Without it, no backup of the hub can be used.

(If you made the key yourself, [as a secret](#the-master-key-as-a-secret), you have saved it already.)

1. Copy the key out of its volume, and show it:

   ```sh
   docker compose cp elohim-hub:/var/lib/elohim-hub-key/master.key elohim-master-key.txt
   cat elohim-master-key.txt
   ```

   The copy is in the hub's folder. Only root can read it.

2. Save the whole line, which begins with `elohim-master-key-v1:`, in your password manager. Don't send it by mail or chat: together with the hub's data, it gives away all the hub's secrets.

3. Delete the copy:

   ```sh
   rm elohim-master-key.txt
   ```

   Then close this window, which still shows the key, and open a new root shell in `/opt/elohim-hub`.

## Add the hub's own machine

The hub doesn't watch the machine that it runs on by itself. Like any other, that machine needs an agent.

1. In the hub, open **Hosts**, press **Add host**, and fill in:
   - **Display name:** any name you like.
   - **Address:** the machine's IPv4 address in your network, for example `192.0.2.10`. Don't use `localhost`: for the hub, that is its own container.
   - **Platform:** "Docker or TrueNAS app".

   Leave the rest as it is, and press **Save**.

2. The page then shows another `compose.yaml`, the agent's. It needs a folder of its own, since it would replace the hub's file:

   ```sh
   install -d -m 0700 /opt/elohim-agent
   cd /opt/elohim-agent
   ```

   Only root can open this folder, since the agent's file has a secret token in it. Save the file there, and start the agent as the page says. The machine is up in the hub shortly after.

**If the machine has a firewall,** it has to let the hub in on TCP port 7475. The hub doesn't come from the machine's address, but from the network of its container, which this shows:

```sh
docker network inspect --format '{{range .IPAM.Config}}{{.Subnet}}{{end}}' elohim_default
```

If you ever run `docker compose down` for the hub, look again after its next start: the network can be another one then.

Your other machines are added in the same way. Their firewalls have to let in the address of the hub's machine, on the same port. For Windows machines, first enter that address in **Hub address**, under **Settings → Agent distribution**. The hub reaches all machines over IPv4 only.

## Choices before the first start

These are changes to the hub's `compose.yaml`. Keep the spaces at the beginning of the lines as they are. If the hub has run already, [move its data](backing-up-the-hub.md#move-the-data-to-another-folder) or [its key](backing-up-the-hub.md#move-the-master-key-to-a-docker-secret) instead.

### The data on another disk

The disk needs a file system of Linux's, such as ext4, and has to be mounted at each start of the machine.

1. **Mount the disk first.** Then create the folder on it, for the user that the hub runs as:

   ```sh
   install -d -o 10443 -g 10443 -m 0700 /mnt/disk/elohim-hub
   ```

   In this order, the folder is only there while the disk is, and without its folder the hub doesn't start. Otherwise it could start without its data.

2. In `compose.yaml`, find these three lines:

   ```yaml
         - type: "volume"
           source: "elohim-hub-data"
           target: "/var/lib/elohim-hub"
   ```

   Put these in their place, with your folder:

   ```yaml
         - type: "bind"
           source: "/mnt/disk/elohim-hub"
           target: "/var/lib/elohim-hub"
           bind:
             create_host_path: false
   ```

### The master key as a secret

The master key is in a Docker volume of its own. A tool that backs up all of Docker's volumes copies the data and the key. To keep the key out of such a backup, make it yourself, in a file that the hub gets as a Docker secret. That helps only as long as your backups leave out the file's folder, `/etc/elohim-hub`: the key isn't encrypted there either.

1. Make the key. The commands don't show it, and don't replace one that is there already:

   ```sh
   install -d -m 0700 /etc/elohim-hub
   (umask 377; set -C; printf 'elohim-master-key-v1:%s\n' "$(head -c 32 /dev/urandom | base64)" >/etc/elohim-hub/master.key)
   chown 10443:10443 /etc/elohim-hub/master.key
   ```

2. Show it, and save the whole line in your password manager. Without it, no backup of the hub can be used.

   ```sh
   cat /etc/elohim-hub/master.key
   ```

   Don't send it by mail or chat: together with the hub's data, it gives away all the hub's secrets. Then close this window, which still shows the key, and open a new root shell in `/opt/elohim-hub`.

3. In `compose.yaml`, find these three lines:

   ```yaml
         - type: "volume"
           source: "elohim-hub-key"
           target: "/var/lib/elohim-hub-key"
   ```

   If the line for [the backups](backing-up-the-hub.md#the-line-in-composeyaml) is below them, move it above them first. Then put these in their place:

   ```yaml
       secrets:
         - source: "elohim-hub-key"
           target: "/var/lib/elohim-hub-key/master.key"
   ```

   And add these at the end of the file:

   ```yaml
   secrets:
     elohim-hub-key:
       file: "/etc/elohim-hub/master.key"
   ```

The log of the first start then warns once that there is a master key but no main database. That is right for a new hub.

**With the data on another disk too,** mounting the disk before you create the folder matters even more. If the folder was made without the disk and the disk is missing one day, the hub starts empty. Its log warns about that only the first time. Nothing is lost: mount the disk, and restart the hub with `docker compose restart`.

### Another port

In `compose.yaml`, change only the first 443 of the line under `ports:`, for example:

```yaml
      - "0.0.0.0:8443:443"
```

The address to open then has the port too: `https://192.0.2.10:8443`. You can also change this later: run `docker compose up -d` again afterwards.

### What the hub can't notice

- **Keep the `0.0.0.0:` in front of the port.** Without it, the port is open over IPv6 too. All visitors from there look like one to the hub, and share its limits on sign-ins.
- **Keep the lines under `logging:`.** Without them, the hub's log can fill the disk.

## Change to another version

**To a newer one:**

1. Copy the line that begins with `image:` from the new release's page over the one in your `compose.yaml`. You can skip versions.
2. In the hub's folder, start that version, and look at its log:

   ```sh
   docker compose up -d
   docker compose logs
   ```

3. [Update the agents](updating-agents.md).

**Back to an older one:** do the same with that release's line. This works only as long as the older hub accepts the data. If it doesn't, it changes nothing, doesn't start, and says in its log that the database is newer: put the newer line back. `v0.1.0-alpha.1` can also start with an empty history in its charts. A tested way back comes with a later version.

**If you don't want to name a version,** the line can also be this:

```yaml
    image: "ghcr.io/joshuareeves/elohim-hub:latest"
```

Docker then stays on the version that it has downloaded until you ask for the newest:

```sh
docker compose pull
docker compose up -d
```

The old versions stay on the disk. If you like, remove those that nothing uses:

```sh
docker image prune --all --force --filter label=elohim.component=hub
```

## The hub's certificate

**It changes about every two years, by itself.** The browser then warns you again, as it did at first. Compare the fingerprint again, with the last one in the log. If the log doesn't have it any more, restart the hub: it logs the fingerprint at each start.

**Make a new one yourself** if somebody else may have the key of the old one, for example with a lost backup:

1. In the hub's folder, run this:

   ```sh
   docker compose exec elohim-hub elohim-hub tls reset
   ```

   If the hub isn't running, run this instead:

   ```sh
   docker compose run --rm elohim-hub tls reset
   ```

2. It shows the new fingerprint. The hub uses the new certificate from its next start:

   ```sh
   docker compose restart
   ```

3. Compare the fingerprint again in each browser. Also remove the exception for the old certificate from the browsers that saved one: they go on trusting it otherwise.

If you haven't created the first user yet, this restart gives you a new token too.

## If the hub doesn't start

`docker compose up -d` says that the hub has started even if it ends right away. So look at it, in the hub's folder:

```sh
docker compose ps
docker compose logs
```

- **It says "Restarting":** the last lines of the log say what is wrong and what to do. Docker tries again by itself, at the latest after a minute. After a change to `compose.yaml`, run `docker compose up -d`.
- **The log says that the data folder is probably the wrong one:** the hub found its master key, but no data. First check the lines for the data in `compose.yaml`. The log also says how to start over with an empty hub, by removing the key's volume. Without that key, the secrets in your old data are lost. If you have a backup, [restore it](backing-up-the-hub.md#restore-on-the-same-machine) instead.
- **The hub isn't in the list:** Docker didn't start it, for example because its disk was missing when the machine started. Docker doesn't try that again. Mount the disk and run `docker compose up -d`, which also says what is missing.

## Backups

[Backing up the hub](backing-up-the-hub.md) says how to back up the hub into a folder on another disk or on a network share, and how to restore it. Set that up soon after your first sign-in.

A tool that backs up all of Docker's volumes doesn't replace that: a copy made while the hub runs may not work. If you use one, know what its backup has:

| Where you keep the hub's things | What the backup has |
|---|---|
| As `compose.yaml` comes | The data **and the master key**. Keep the backup as safe as the hub itself. |
| [The data on another disk](#the-data-on-another-disk) | The master key, but not the data. |
| [The master key as a secret](#the-master-key-as-a-secret) | The data, but not the master key. A backup that includes `/etc/elohim-hub` has the key too. |
