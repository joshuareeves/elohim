# Spec m2/hub-image

**Status:** Done · **Milestone:** M2 · **Depends on:** [m2/ci](ci.md) · [M2 index](README.md)

The hub as a Docker image with a compose file, and a user page on installing it. It ends in a hub that starts with `docker compose up -d` on a Linux machine, and that a new user can set up with the page alone. Publishing it comes with [`m2/release-workflow`](README.md).

## Decisions

- **Agreed by the owner on 2026-12-24,** with everything below.
- **The hub's container has a Docker network of its own,** with port 443 forwarded to it, as Docker normally does it (decided by the owner, 2026-12-24). The machine's own network (`network_mode: host`) was the alternative. A trial on Docker 29.10, with a second container as the visitor, showed what this means:
  - **Visitors over IPv4 keep their own address,** which the limits on sign-ins and connections count by. Exceptions are visitors on the hub's own machine, who can appear under Docker's address.
  - **Visitors over IPv6 would all appear under one address of Docker's,** and so share one limit. The compose file therefore forwards the port for IPv4 only: over IPv6 the hub can't be reached, instead of being reachable with limits that don't work.
  - **The hub sees the container's ID as its host name.** The address that it logs at the start would be `https://<container ID>`, which nobody can open, so the log has to say something else in a container.
  - **The hub reaches an agent on its own machine from an address of Docker's,** not from the machine's. A firewall on that machine has to let it in.
- **The hub is supported on Linux only,** with Docker Engine (decided by the owner, 2026-12-24). Docker Desktop isn't supported, and the user page says so. Nothing in the hub checks for it.
- **The hub runs as an ordinary user without special rights** (decided by the owner, 2026-12-24), and can write only to its two volumes. Port 443 inside the container needs no right of its own: Docker opens low ports there, which the trial confirmed. Whoever uses a folder instead of a volume creates it for the hub's user first, with a command in the compose file's comment.
- **The master key has a volume of its own,** apart from the data folder (decided by the owner, 2026-12-24), so that a copy of the data alone doesn't give away the hub's secrets.
  - **It doesn't help against** a copy of all volumes, or somebody with access to the disk. The user page says that a tool which backs up all of Docker's volumes copies the key too, and that such a backup has to be kept as safe as the hub.
  - **If the key's volume is missing or empty** while the database holds secrets, the hub already refuses to start and says so, instead of making a new key.
  - **A volume is the default, not a Docker secret** (decided by the owner, 2026-12-24). Without Swarm, a secret in Compose is an unencrypted file on the machine too, and the user would have to make the key before the first start. Its one advantage is that a backup of all volumes doesn't copy it. For those who want that, the user page has a short section on using a secret, and a test shows that it works. The key can never be given as an environment variable.
- **The hub's log takes up 100 MB at most** (decided by the owner, 2026-12-24): the compose file has Docker keep five files of 20 MB. Sign-ins and changes are in the audit log, so they aren't lost with old log lines. The certificate's fingerprint is only logged at a start or a replacement, and the user page says that restarting the hub shows it again.
- **No usernames and no passwords in the hub's own log** (decided by the owner, 2026-12-24); the user's ID stands for the username. Passwords are kept out already, with a test ([m2/accounts-and-sessions](accounts-and-sessions.md) AC 16), except one that somebody puts into the address of a request, which the next point covers. One line still has a username: the refusal of a request for which the user's role isn't enough.
- **No text that a visitor can choose either** (decided by the owner, 2026-12-24). Today anyone on the network can write into the log without signing in, with the path of a request, for example. The hub would log the route that it knows (`/api/v1/machines/{id}`), and "unknown path" otherwise. Errors of the HTTPS server and of the live channel, which can quote what a client sent, would be logged by their kind. The cost: the log shows that somebody is probing the hub, but not what they tried.
- **The audit log keeps usernames beside the IDs** (decided by the owner, 2026-12-24), so that it can still be read after a user is deleted. It only names users that exist, and never holds what was typed for an unknown one. If an AI ever reads it, it gets the IDs only ([ARCHITECTURE §11.8](../../ARCHITECTURE.md#118-collected-logs-and-analysis-later)).
- **Our compose file names an exact version with the image's digest,** and `latest` works too (decided by the owner, 2026-12-24). The file is among each release's files, and the line for the image is on the release's page, to copy for an update. But users write in their compose files what they like, so the hub has to cope with a version that changes unasked, as with `latest` or a tool like Watchtower:
  - **Forward:** it already takes a snapshot of the main database before it migrates it, and keeps the last three. Versions may be skipped.
  - **Back:** an older hub already refuses a newer main database, changes nothing, and says what to do. One case isn't covered: if only the metrics' database is newer, the older hub sets it aside and begins an empty history ([m1/metrics-store](../m1/metrics-store.md)). `m2/backup-and-upgrade` looks at that again. *(Changed 2026-12-28 by [m2/upgrade](upgrade.md): the older hub goes on using it, except `v0.1.0-alpha.1`.)*
  - `m2/release-workflow` publishes the tag `latest`, for releases but not for pre-releases.
  - `m2/hub-update` has to deal with compose files that still name another version, or `latest`, after the hub has updated itself: the next `docker compose up` must not bring the old version back unnoticed.
- **In its container, the hub refuses to start without its volumes** (decided by the owner, 2026-12-24). If the data folder or the master key's folder lies inside the container, everything seems to work until the next update throws it away. The message names the folder and what is missing in the compose file. The cost: a bare `docker run` without volumes doesn't work, not even to try the hub out.
  - **What the hub can't notice** is a missing log limit, and a port that is forwarded for IPv6 too. The compose file's comments and the user page cover those.
- **Proposed by the orchestrator and agreed with the whole spec:**
  - **The demo goes for good,** as [m1/ui-shell](../m1/ui-shell.md) had planned: the fake live source, its screen, its operation in the API and the setting `ELOHIM_DEMO`. The browser tests that use it, among them the one for a dropped and restored connection, move to the real screens.
  - **The fixture pages stay for development and tests only.** A normal build of the UI doesn't have them. The browser tests make a second build that does, use it only for these pages, and test everything else with the build that ships.
  - **The hub is built outside the image and copied in,** as for the agent's image. The image then holds nothing but the program, the certificates of the public authorities, which the hub needs to fetch releases from GitHub, and its empty folders. No shell and no other programs means less to update and less for an attacker to use.
  - **Docker gives the hub 30 seconds to stop** instead of 10. The hub lets requests finish for up to 10 seconds and then closes the live connections for up to 10 more. Docker would cut it off before it has closed its databases.
  - **The container starts again by itself** after a crash and after a restart of the machine, unless the user stopped it.
  - **The user page** is `docs/installing-the-hub.md`, in the style of [updating-agents.md](../../updating-agents.md).
- **Tasks,** in sequence: **a** the demo and the fixture pages (ACs 1, 2); **b** what the hub logs (ACs 3, 4); **c** the hub's behavior in its container (AC 7, the log lines of AC 12, and the rulings on the key, the snapshots and temporary files); **d** the image and the compose file (ACs 5, 6, 8–12); **e** the user page and the other docs (ACs 13–15).

- **Settled before building task a (ACs 1, 2)** *(pre-build question pass, 2026-12-24)*:
  - **The fixture screens' declarations leave the hub too** (`fixture`, `panel-gallery`, `chart-cases`). The fixture pages bring them along themselves, so they also work with the development server. The check of their form against the schema stays. The hub gets no opening for tests.
  - **The second UI build** goes into a folder of its own and never into `web/dist`, which the hub embeds. A start mode of the hub's test program serves it (`TestHubForBrowserTests`), so that these pages still come with the hub's own headers. One such hub is shared by all tests of fixture pages, with a session of its own.
  - **The dropped connection** is tested on a host's Diagnostics section, with a real hub and agent and an event sent while the connection is down. Its table isn't fetched again at intervals, so only the reconnect can bring the event in. On most other pages the test would pass even if that were broken. The accessibility check while "Live updates paused" shows stays.
  - **Panel types that no real screen has** (banner and code, and stat and header action, which only a made-up module's screen has) stay covered by the gallery of panels in the fixture build. For these, AC 1's "on the real screens" doesn't apply. The gallery doesn't show them changing live *(ruled in review)*: all panels share the code for that, which has a test of its own and is shown in the browser with other panels.
  - **Tests of the app's frame that only borrow a fixture page** (fonts, breadcrumbs, the Save bar, native controls) move to real pages. The font test in particular has to show something about the build that ships.
  - **The check for fixture pages in a normal build** searches the built files for the text `/fixtures/`. A companion shows that it fails on the fixture build. The browser test of `/fixtures/list` comes on top.
- **Settled before building task b (ACs 3, 4)** *(pre-build question pass, 2026-12-24)*:
  - **All clients count,** also those with a session: a signed-in user can put a username into a path or a query too. AC 4 said "without a session" before.
  - **IDs:** the route's pattern is always logged. The IDs of machines and zones get fields of their own, only for a request with a session and only in the form that the hub's IDs have. Whether a machine or zone has the ID isn't checked *(confirmed in review)*: that would take a look into the database for each line. The names of modules, screens and capabilities stay out, since a client can choose words there.
  - **The UI:** a file that is built in is logged by its name. Any other path outside `/api` with a dot in it is an "unknown path", since the app's own addresses have none and most probing asks for files such as `/wp-login.php` or `/.env`. Everything else there is logged as a page of the UI, which the hub can't tell from an address that doesn't exist.
  - **Errors of the HTTPS server** are logged by their kind (TLS handshake, HTTP/2, a panic, accepting a connection, other), and a failed handshake with one of a short list of known reasons, or "other". Go's text isn't logged and no quoted part is cut out of it, since that would fail when Go changes a text. An error on accepting a connection stays whole: nothing in it comes from a client. A panic that Go's server reports keeps its text and stack too, like the others below *(ruled after building)*. The client's address stays, in a field of its own.
  - **The method** is logged if it's a standard one, and as "other" if not.
  - **A known path with the wrong method** is an unknown path, with the status 405. Requests that are refused before the routing are logged with their route all the same, if one matches.
  - **Internal errors and panics** stay in the log with their text and stack, as [m1/hub-skeleton](../m1/hub-skeleton.md) AC 11 wants. The hub's own errors must not quote what a client sent, and those that do so today are changed. The reviewers check it.
  - **Settings don't count as something a client sends** *(ruled after building)*. An admin stores them, and an error about the release server that doesn't name it is of little use.
  - **The hub's log** is what the running hub writes, on both of its output streams. The commands on the host go on printing usernames, since that is their purpose.
  - **The test** is a new one that runs the real program at the level `debug`, with usernames that appear nowhere else. The search for secrets ends its exception for a password in a URL, as far as the log is concerned.
- **Settled before building tasks c and d (ACs 5–12)** *(pre-build question pass, 2026-12-24)*:
  - **A master key without a main database stops the hub** (decided by the owner, 2026-12-24), in its container. The usual cause is a data line in the compose file that names the wrong volume or folder, and an empty hub would look as if everything were lost. The message says so, and how to start over on purpose: by removing the key's volume too. The hub has created nothing by then. The one exception is a key file that is itself the mount, as a Docker secret is: a first start looks the same there, so the hub starts, with a warning.
  - **What counts as a volume or a folder of the machine** (AC 7): for the key, the file itself may also be the mount, as a Docker secret is. Memory (`tmpfs`) doesn't count, except for a key file that is itself the mount *(ruled after building)*: whoever mounts it brings it along at each start, as Swarm does with its secrets and as tools do that decrypt a key into `/run`. Neither does a volume without a name, which `down` and `up` replace with an empty one, if the hub can recognize it reliably. If data and key lie on one volume, or the key inside the data folder, the hub starts with a warning. One message names both folders if both are wrong. The image declares no volumes itself.
  - **The hub knows that it's in its container** by a variable that the image sets, as for the agent. It has no flag, and any other value is an error.
  - **Check first, then change:** the hub checks that the master key can be read and fits, or that its folder can be written to, before it migrates a database, logs that it made a key or writes that to the audit log. Otherwise a new version could migrate and then refuse, and the old version would refuse the newer database.
  - **Snapshots:** the hub keeps the newest one of each of the last three versions of the database, instead of the last three. A migration that fails again and again, while Docker starts the hub again and again, could otherwise push out the snapshot from before the update within seconds.
  - **SQLite's temporary files** go into the data folder, since nothing else can be written to. A test makes SQLite really need one.
  - **Refusing to start means a loop:** Docker tries again, at most once a minute, and `docker compose up -d` reports success. That is accepted, and the user page says to look at the log after each `up`. The commands need `docker compose run --rm` while the hub isn't running.
  - **A missing disk** keeps Docker itself from starting the container. If the disk comes late after a restart of the machine, the hub stays down until the next `docker compose up -d`. The user page says so.
  - **The address in the log:** in the container, the three lines that have it (the setup token, the start, a new certificate) leave the field out, and their message says to open the machine's address.
  - **Not supported, and on the user page:** Docker before 20.10; rootless Docker, which hides the visitors' addresses; agents that can only be reached over IPv6, since the hub's network has only IPv4.
  - **Fixed for good,** since users' files depend on them: the user and group 10443, which no system gives to a person by itself; the folders `/var/lib/elohim-hub` and `/var/lib/elohim-hub-key`; the project `elohim`, the service `elohim-hub`, and the volumes `elohim-hub-data` and `elohim-hub-key`; the label `elohim.component=hub`. The program lies in `/usr/local/bin`, so that commands work by name. Messages about owners and permissions name the user's number.
  - **The compose file** is `deploy/compose.yaml`, with placeholders for the version, the digest and, as in release.md, the owner of the image registry's account *(ruled after building)*, which the test fills in as the release workflow will. It names the log driver `json-file`.
  - **The programs for the image** go into a folder of their own, `dist/hub`, since the manifest's tool refuses anything else beside the agents'. The authorities' certificates come from a Debian image pinned by digest, which release.md lists among the things that nothing reports a new version of.
  - **The tests** need a Docker host with a network and forwarded ports, which the one that we have doesn't do. It gets no more rights than that one, except `CAP_SYS_PTRACE` (allowed by the owner, 2026-12-24, for this one test container): without it, Docker 28 and 29 can't start a container that has a network of its own and an ordinary user, and `docker compose exec` fails. If more than that is needed, the developer stops and asks.
- **Settled before building task e (ACs 13–15)** *(pre-build question pass, 2026-12-24)*:
  - **When the page is true:** it's written as for a published release, with one notice at the top until `v0.1.0`: not released yet, and hubs before that version are for trials only. `m2/first-release` removes it.
  - **The compose file comes from the release's page,** where it's called `compose.yaml`. The page links there, gives no download command, and says not to take the file from the source code, which has placeholders.
  - **What is needed, besides AC 13's list:** Docker Engine 20.10 or later with Compose v2, not rootless (with a link to Docker's own page and no commands for it); a 64-bit system, amd64 or arm64; a machine with the right time and a fixed address; an app for the second factor, without which nobody gets signed in; and a Linux file system for a folder on another disk.
  - **The internet:** the page says that Docker's forwarded ports go past ufw and that firewalld lets them in, so a firewall on the machine doesn't keep the hub off the internet. The router has to.
  - **The log:** without following it, and with the advice to take the last token and the last fingerprint, since the lines of earlier starts stay. `docker compose restart` gives a new token, `docker compose up -d` doesn't.
  - **The fingerprint** to compare is the certificate's, by SHA-256, not the public key's. Colons, spaces and capitals don't matter. It's compared before continuing past the warning, once in each browser. With another port, the address to open has it too.
  - **The hub's own machine** is added with its IPv4 address in the network, not as `localhost`, which would be the hub's container. A firewall has to let in TCP 7475 from the present network of the hub's container, which the page shows how to look up; `docker compose down` can change it. No firewall commands, since no test can run them.
  - **Hub and agent get a folder each,** since both have a `compose.yaml`. The page on removing the agent warns that its command with `--volumes`, run in the hub's folder, deletes the hub's data and master key. No step on the new page uses `down`.
  - **"Add host" needs two settings first:** the address of the release's files and the agent's image. The page gives both values. Whether a release has them as defaults is decided in `m2/release-workflow`.
  - **A folder or a secret is chosen before the first start.** Moving a hub that has run comes with `m2/backup-and-upgrade`. The page shows how to make the key for the secret, and that the first start warns about it once.
  - **A secret and a folder on another disk together** have a corner: if the folder was made while the disk was missing, an empty hub starts with only a warning when the disk is missing again. Nothing is lost, and the page says it in both places: mount the disk first, then create the folder.
  - **A hub that doesn't start** has a short section: how it shows, that the log says what to do, and to check the data's line before removing the key's volume. No list of all refusals.
  - **Versions:** forward, also skipping some; back only as long as the hub doesn't refuse. With `latest`, `docker compose pull` comes first. One optional command removes old images by their label. The page on updating agents links here where it speaks of going back.
  - **Saving the master key** (decided by the owner, 2026-12-24): the page shows it, since the hub's log asks for it at the first start. One command copies the key file out of its volume; then the user puts it into a password manager and deletes the copy. Backing up and restoring the hub stay with `m2/backup-and-upgrade`.
  - **Backups:** the page says what a backup of all volumes holds in the default case, with a folder and with a secret, and that a tested way to back up comes later.
  - **`tls reset`** in both forms (hub running or not), then a restart, then comparing the fingerprint again.
  - **Style:** a root shell at the top and no `sudo` in the commands, "the hub", and no mention of the API, as on the page on updating agents.
  - **The tests of AC 14** read the commands from the page, in its order, and fail on a block that they don't know. Commands stand only in such blocks. The snippets for the compose file are put into the real one as they stand on the page. release.md's commands for the hub's image are run from the document too.
  - **The rule for the log in security.md** covers clients, not agents: what agents send stays an untrusted value, in fields of its own.

## Acceptance criteria

### What ships

1. The demo is gone from the hub, the API and the UI. What its browser tests covered is covered on the real screens.
2. The UI that is built into the hub has no fixture pages: `/fixtures/list` shows the "not found" page, and the check fails if a fixture page is in a normal build. The browser tests of the real pages run against that build.

### The hub's log

3. The hub's log never holds a username. The user's ID stands for it.
4. Nothing that a client sends is in the hub's log as text, whether it has a session or not: not the method, the path, the query, a header, the body, or an error that quotes one of them. A request is logged with its route, or as an unknown path. The one exception is the ID of a machine or a zone in a request with a session. A test sends a marked text in each of these places, also in a failed TLS handshake, in a refused live channel with and without a session, and as the reason for closing one, and finds it nowhere in the log.

### The image

5. The image is built for `linux/amd64` and `linux/arm64`, from the same program for each that the build made outside. It holds the program, the public authorities' certificates and empty folders, and no shell.
6. The hub runs as an ordinary user, without any special rights and with a read-only file system, and serves on port 443 in the container. Everything works that way, including a migration with its snapshot, `tls reset` and the `login` commands. A test checks the running container's user, rights and mounts.
7. In the container, the hub refuses to start if its data folder or the master key's folder isn't on a volume or a folder of the machine. The message names the folder and what to add to the compose file. It also refuses if there is a master key but no main database, unless the key file is itself the mount, and says that the data folder is probably the wrong one. It has created nothing by then.

### The compose file

8. `docker compose up -d` with the compose file starts a hub that answers over HTTPS on port 443 of the machine's IPv4 addresses. Over IPv6 the port is closed.
9. The hub sees a visitor's own address and not Docker's: a failed sign-in through the forwarded port is in the audit log with the address it came from.
10. The data and the master key have a volume each, and both survive `docker compose down` and `up`, and a new image. The file's comments show how to use a folder on another disk instead of the data's volume, with the command that creates it, and the hub doesn't start when that disk isn't there. A Docker secret as the master key works too.
11. The file limits the hub's log to five files of 20 MB, names the image by version and digest, and lets the container start again by itself. A hub started with the tag `latest` works the same.
12. `docker compose stop` ends the hub cleanly, with its databases closed, also while a request is running and live connections are open. In the container, the start's log line has the certificate's fingerprint, and tells the user to open the machine's address instead of naming the container's ID.

### Docs

13. A user page leads from an empty Linux machine to the first signed-in admin. It says:
    - what is needed: Linux with Docker Engine, not Docker Desktop; a disk that isn't a network share; port 443 free; and that the hub doesn't belong on the internet;
    - where to find the setup token and the fingerprint, why the browser warns, and how to compare the two fingerprints before continuing;
    - that the certificate, and so the fingerprint, changes about every two years, and what `tls reset` is for, with its command in Docker;
    - how to save the master key off the machine;
    - how to add the hub's own machine, and what a firewall on it has to let in;
    - how to use a folder, a secret or another port, and how to change to another version;
    - that a backup of all Docker volumes has the master key too, and that a missing log limit or a port forwarded for IPv6 isn't noticed by the hub.
14. Tests run the page's commands as they are written, as far as they can run in a container.
15. [release.md](../../process/release.md) builds the hub's image with commands that work. [ARCHITECTURE](../../ARCHITECTURE.md) and [security.md](../../standards/security.md) are current, the latter with the rule of ACs 3 and 4.

## Out of scope

- Publishing the image, the tag `latest`, scanning the image, and filling in the version and digest of a release (`m2/release-workflow`).
- Backups, restoring with a saved master key, and the way back to an older version (`m2/backup-and-upgrade`).
- The agent in the hub's compose file (`m2/hub-machine-agent`), and the hub updating itself (`m2/hub-update`).
- A visitor from another machine: the trial showed it in containers, and `m2/first-release` tries it for real. Tests here use the machine's own network address.
- Collecting logs and their analysis ([ARCHITECTURE §11.8](../../ARCHITECTURE.md#118-collected-logs-and-analysis-later)).
