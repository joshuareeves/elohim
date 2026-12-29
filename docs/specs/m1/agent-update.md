# Spec m1/agent-update

**Status:** Done · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md), [m1/release-manifest](release-manifest.md) · [M1 index](README.md)

Updating agents to the hub's current verified release: the hub tells an agent to update, and the agent pulls the artifact from the distribution point, checks it, and swaps and restarts.

## Decisions

- **Hub-directed pull** ([ARCHITECTURE §7](../../ARCHITECTURE.md#self-update)), replacing the earlier push over the agent connection: the hub picks the target version and sends the agent the signed manifest; the agent verifies it, fetches the artifact from the distribution point (the same one installs use) and checks its hash. Native agents swap the binary and restart the service; container agents are recreated by a helper container that pulls the image by digest. Agents fetch only what the hub names.
  - **Why:** the distribution point already has to be reachable from every zone for first install. Pulling from it removes the hub's artifact store and chunked image transfer over gRPC. The cost: hosts need ongoing access to it, and updates fail (agents stay on their version) while it's down.
  - **The hub updates itself the same way** (M2): it pulls its own image from the distribution point by digest, through a helper container.

- **The agent's target is the hub's current release** (lockstep, [m1/release-manifest](release-manifest.md)), but **an agent never compares against the hub's version.** It checks the signature and the hash, so a later move to independent versions needs no agent change.
- **Agents accept any signed release the hub names, older ones included.** In M1, rolling back a bad release means redeploying the previous hub and updating its agents to that version; a downgrade check would block that. It would only guard against a compromised hub, which can command agents anyway; rollback through the distribution point is already blocked by the hub accepting only its own version's manifest.
- **Older agents keep working until they're updated** (e.g. a host whose maintenance window is days away):
  - **The agent protocol has a major version,** the proto package's (`elohim.agent.v1`). Within a major version changes are additive only; a field or RPC an older agent lacks means that feature is unavailable on it. A breaking change is a new package.
  - **The hub always speaks the current protocol major and the one before it (N−1).** A small version-neutral handshake at connect tells the hub which one the agent speaks. An agent outside that range shows as **incompatible** and needs a reinstall.
  - This is separate from the module ↔ agent protocol version in `m1/module-sdk`.

- **An agent never updates itself.** Every update is the hub asking for it: on request, or automatically when the hub sees an agent behind the current release and that machine's auto-update setting is on. Whether the hub updates itself automatically is a hub setting too (M7).
- **M1 updates only on request:** the API asks for one machine's update. The per-machine auto-update setting comes in M7, together with the hub's own auto-update, so both kinds of automatic arrive together.
  - **Why:** while Elohim is alpha and releases come often, each release is tried on one machine first, by hand.
- **No rollback in M1.** A failure before the swap (download, hash, signature, disk) changes nothing: the agent stays as it is and reports the error. After the swap, a new version that crashes or never reaches the hub leaves the host down until a fresh install bundle is pasted. Updating by hand, one machine first, keeps that to the machine being tried.
  - **Native updates need no helper:** the agent puts the new binary in place and exits, and the service manager restarts it.
  - **Rollback comes with auto-update in M7.** Rollback logic runs in the old agent, so the first update after the release that adds it is still unprotected.
- **Updating the agent doesn't touch the host's workloads:** a native update restarts only the agent's service, a container update recreates only the agent container.

- **Container update:** the agent has Docker pull `<agent image repository>@<digest>` with the digest from the verified manifest, so Docker enforces it. A short-lived helper container started from the agent's **current** image (code already proven on that host) reads the agent container's configuration, renames the old container, creates the new one with the same configuration and labels (so Compose still treats it as its own) on the new image, stops the old one, starts the new one, and removes the old one.
- **Removal has to know what an update leaves** (`m1/install-bundles` ACs 13–15, added 2026-12-19): new files get the installers' names (`elohim-agent.exe.new`, `elohim-agent.new.XXXXXX`), and a container update removes the image it replaced or the docs for removal change, since `docker compose down --rmi all` removes only the image that `compose.yaml` names. Before building, settle what happens when `down` runs during an update. The Windows removal ends only a process that runs from `elohim-agent.exe`: check what Windows reports for one whose file was renamed to `.old`.
- **The compose file stays pinned to the install-time digest.** Re-running `docker compose up` in that folder later puts the agent back on the old version. That's harmless and visible: the agent keeps working, the machine list shows it behind the current release, and it's updated again. The docs say so.
  - **Why not tags, as Watchtower, Beszel and others use:** their images live on Docker Hub or GHCR. Ours live on the distribution point, a DMZ host (ARCHITECTURE §5's primary threat). Trusting a tag there would let whoever compromises it run code as root on every host that installs or updates. Digests from the signed manifest keep it to failed installs and updates.
  - **Not done:** a local tag that updates move, which keeps re-runs current but makes the Docker bundle a command instead of a file, so it wouldn't install as a TrueNAS custom app; and the helper editing `compose.yaml` on the host.
- **Build order** *(2026-12-19)*: task a (ACs 1–2), then b (ACs 3, 4 and 11: the request, the protocol, the agent's checks of the manifest, and the status), then c (ACs 5–7, native) and d (ACs 8–10, container), which can run in parallel. AC 12's docs, and what the removal has to know, go with the task that makes them necessary: c for Linux and Windows, d for Docker. Until c and d, an agent refuses an update its packaging can't do yet, with a reason.
- **Settled before building task a (ACs 1–2)** *(pre-build question pass, 2026-12-19)*:
  - **The handshake is the first call on every kind of connection:** enrollment pending, current certificate, and expired certificate (renewal only), because only the major tells which package's calls to make. This amends `m1/agent-enrollment` AC 20: on an expired certificate the hub calls the handshake and the two renewal RPCs, and nothing else. Both allowlists list it for every kind, and the tests that count calls change with it.
  - **It comes after the certificate bookkeeping** (a renewed certificate becomes the current one, a first presentation is recorded), which records what TLS proved, whatever the protocol.
  - **What it holds:** the protocol major and the agent's build version, as in the connection report. Task a checks both and uses them for the state, the log and the audit entry; storing and returning them is AC 11 (task b).
  - **How an answer is judged:**

    | The call ends with | Result |
    |---|---|
    | a major the hub speaks (in M1 only 1) | the connection goes on |
    | any other major, 0 included | incompatible |
    | `Unimplemented` (an agent built before the handshake; none was released) | incompatible |
    | a timeout (10 s), a drop, any other code | a failed attempt with backoff, shown as down: the code is logged, nothing is audited, and no other call is made |

    A malformed version doesn't change the result: it's left out of the audit entry.
  - **Incompatible:** the hub closes the connection and dials again with the usual backoff, so an agent that was replaced is noticed within a minute. The state stays until a later attempt says otherwise, as `certificateRejected` does. It's shown in place of `certificateExpired`; for a machine that isn't enrolled, an expired or rejected token is shown first.
  - **Audited once per answer,** as rejected certificates are: again only when the answer changes or after a compatible one. Written before the state is set.
  - **The generated code gets a Go package of its own,** outside the v1 package, since a later v2 can't share that one. `generate-check` then covers every generated protocol file.
  - **The breaking check** (AC 2):
    - It compares everything under `api/proto`, so a package is frozen from the commit that adds it: "released" isn't told apart, which would need a list to maintain. An exception is a commented entry in `buf.yaml`.
    - buf's default category `FILE`, the strictest, which also refuses a removed RPC.
    - It compares with the local branch `main`, and fails, never skips, when there is none. It works in a git worktree and in the pre-push hook.
    - On `main` itself it compares `main` with itself and can't fail: it counts on the branch before the merge. `docs/process/release.md` notes that the CI workflow has to fetch `main`.
    - A test task in `task check` proves that the check fails on a breaking edit and passes without one.
  - *Settled while building task a:*
    - "Once per answer" counts the major and the checked version, so another version of the same wrong major is audited too. But there is at most one such entry per machine in 24 hours, by the hub's clock (from the security review): the agent chooses its answers, and a hostile one, or whatever answers at the address of a machine that isn't enrolled, could otherwise fill the audit log, which is kept for good. An answer that came too early for an entry is logged, and audited at the first attempt after the 24 hours if it's still the answer then. The limit is in the hub's memory and starts over when the hub does, which an agent can't cause.
    - A version that isn't valid UTF-8 makes the whole answer unreadable to protobuf: that's a failed attempt, like any other code.
    - The names in the handshake are fixed from the merge on. The gate also fails on a branch that is behind a protocol change on `main`, until `main` is in it.
- **Settled before building task b (ACs 3, 4 and 11)** *(pre-build question pass, 2026-12-19)*:
  - **Starting an update and reporting it are two things.** `StartUpdate` answers within 10 s, accepted or refused. The agent then works in the background, and every heartbeat's answer carries the state of its update. So a dropped connection, or the hub closing one after a renewal, costs nothing.
    - The hub gives each update an ID, which the agent's state repeats, so an old result can't be taken for a new one.
    - The state is: not reported (an older agent), none, running, or failed with a code. It may describe an update that ended before this process started: the container update needs that.
    - The call is allowed only to an enrolled agent on its current certificate. It's sent beside the heartbeats, so a renewal doesn't hold it up, and sent once: an agent that doesn't know it (`PermissionDenied` or `Unimplemented`) is `unsupported`, any other failure or a connection that went away is `notDelivered`. The user asks again.
    - A second update while one runs is refused by the agent, too.
    - The stop of the agent's server ends the background work and waits for it. A lost connection to the hub doesn't end it.
  - **Reasons are fixed codes, never text.** No text from the agent reaches the API, the audit log or the UI: the distribution point's answers would be in it. This is how `m1/release-manifest` does it, and it's AC 11's "validated": a code the hub doesn't know is shown as `other`. Details are in the agent's own log.
  - **202 means recorded,** not accepted by the agent: the agent's refusal shows as `failed`. Of two requests at once, one wins, decided by one conditional write. "Up" is the state `up`, so every other state gives 409. An unknown machine gives 404.
  - **One more 409:** the machine is up but has no stored report, so its version isn't known.
  - **A version that isn't a release** (`dev`) differs from every release: `available`, and it can be updated.
  - **Audited:** each 202, and each 409 as a failure with its cause; then one outcome per update. A 404 has no target and isn't audited.
  - **A missing setting:** the hub doesn't know the packaging, so it sends what it has, and the agent refuses with a code for the one it needs. The agent checks the syntax of both addresses itself, by the hub's rules, which move to `internal/shared`.
  - **Packaging:** the image sets `ELOHIM_AGENT_PACKAGING=container`. Unset is native; anything else is a configuration error.
  - **Size:** the messages stay at 64 KiB. A manifest is under 2 KiB; one that doesn't fit fails with a code before anything is sent.
  - **Stored, not in memory:** update ID, target version, start, end and code are on the machine's row, so a restarted hub knows what it was waiting for. The state in the list is worked out from them and the clock. The dialer's goroutine of the machine writes the outcome with its audit entry.
  - **How an update ends:**

    | What the hub sees | Result |
    |---|---|
    | a report with the recorded target version | succeeded, however the agent got there |
    | the agent reports this update as failed | failed at once, with its code |
    | the agent has no update, and another version than the target | failed at once, `interrupted`: it was restarted or replaced. Not judged while `StartUpdate` is still in flight |
    | running, or not reported | goes on |
    | 10 minutes since the request, by the hub's clock | failed, `timeout` |

  - **The agent gives up before the hub does:** whatever hasn't reached the swap 5 minutes after `StartUpdate` fails.
  - **What the list shows,** whether or not the machine is up: `updating`, else `failed`, else `available`, else nothing. `failed` goes away with a new request, when the agent runs the target version after all, or when the hub's release is no longer the recorded target. Without a verified release or a report there is no update state.
  - **Protocol major:** stored at the handshake, and listed beside the agent's report. The version that counts here is the report's.
  - **Nothing is published on the live channel,** and there is no progress beyond `updating` since when: that's for `m1/host-screens`.
  - *Settled while building task b:*
    - **A lost answer:** if the agent accepts and its answer doesn't arrive, the hub records `notDelivered` although the agent may go on. `failed` then goes away when it arrives on the target version.
    - **`StartUpdate` may go out on the connection after the one that dropped,** if that's made at once, as after a renewal. Once the hub waits to redial, it's `notDelivered`.
    - **Being on the target version comes before the 10 minutes,** and those before `interrupted` and the agent's codes. While the hub has no report, "no update" isn't judged.
    - **A failed update whose agent reaches the target after all** is cleared for good; its audited outcome stays.
    - **The agent checks its packaging first, then the signature,** and both addresses whenever they're set.
    - **The codes** are one list, in `api/proto`. The hub adds its own: `unsupported`, `notDelivered`, `manifestTooLarge`, `interrupted`, `timeout` and `other`.
    - **The codes of tasks c and d are in the list from the start,** so both can be built on one protocol at the same time.
    - **A new request may record the timeout of the one before it:** past the 10 minutes, if the machine's goroutine hasn't yet, the request does it, in its own transaction and with the same audit entry.
    - **For task d:** the hub records `interrupted` at the first heartbeat that says "no update" on the old version. An old agent started again by the helper must have its result, or say "running" with the update's ID, before it serves.
- **Settled before building task c (ACs 5–7, native)** *(pre-build question pass, 2026-12-19)*:
  - **Download:** at most 200 MiB, as in the installers; 30 s until the answer begins; 5 minutes for everything. The hub's redirect policy (HTTPS only, at most 10) moves to `internal/shared` and serves both. AC 5 is about native updates; task d has its own list.
  - **Temporary file,** beside the binary: `<binary>.new.update` on Linux, which the removal's pattern covers, and `<binary>.new` on Windows. A fixed name, removed first and created exclusively, so an agent that dies leaves one file at most. The agent deletes no other file of that kind: an installer may be writing one.
  - **Before the swap** the file is synced and gets mode `0755` on Linux, and the folder is synced after the rename there. Without that, a power loss could leave an empty program.
  - **Each with a test** that the binary is untouched, the file is gone and the code is right: a status other than 200, a redirect to HTTP, over the cap with and without a declared length, the time limit, a wrong hash, a write that fails, a file that can't be created, the agent being stopped.
  - **The binary is the one that runs** (`os.Executable`), wherever it is.
  - **An agent that nothing would start again refuses:** on Windows unless it runs as the service; on Linux unless systemd started it (`INVOCATION_ID`, and `SYSTEMD_EXEC_PID`, where it's set, naming this process).
  - **Exit code 10.** systemd gives names to 2–7, which would mislead. A stop requested at the same moment wins: then it's a stop.
  - **Accepted:** an update looks like a failed service in the journal and the System log, and counts as a failure for Windows' restart delays. The agent logs that it restarts for an update, and the docs say so.
  - **Not done:** trying the new program before the swap. A new version that Windows blocks or that crashes leaves the machine down, as "No rollback in M1" says.
  - **The Windows swap,** settled on what Windows Sandbox showed ([trials](agent-update-trials.md#results)):
    - Windows can't replace a running program in one step, so there are two renames, with no program at the service's path for about a millisecond. If the machine loses power right then, the agent stays down until a new bundle is pasted. Accepted by the owner (2026-12-19): such a moment is fine if it's small and there's a way to recover. It's in the docs.
    - If the second rename fails, it's tried again for 5 seconds, since scanners hold new files briefly; then the old program is renamed back and the update fails. The agent never ends while the path is empty: if renaming back fails too, it goes on trying for as long as it runs, and logs it.
    - `.old` is deleted when the service starts; a failure is a warning. An update deletes it first if it's still there, and refuses if it can't.
  - **The Windows removal needs no change:** a process whose file was renamed still counts as running from `elohim-agent.exe`. It gets a test for the state with `.old`, `.new` and no `.exe`.
  - *Settled while building task c:*
    - **An agent that nothing would start again** accepts the request and then fails with `notRestartable`, through its heartbeat. The list and the audit entry are the same either way.
    - **"Never ends while the path is empty" also holds against a stop:** the Windows service then stays in "stopping" until there's a program again or Windows ends it. A program that someone else puts there meanwhile, such as an installer's, stays.
    - **`.old` is deleted at the start only by the service,** not by an agent that was started by hand.
    - **If syncing the folder fails after the Linux rename,** the update goes on with a warning: the new program is already in place.
- **Settled before building task d (ACs 8–10, container)** *(pre-build question pass, 2026-12-19, checked against the sources of Docker, Compose and TrueNAS)*:
  - **One label changes:** `com.docker.compose.image` gets the new image's ID. Compose itself writes that or, with Docker's containerd image store, another digest; what counts is that it isn't the old one. With every label copied, `docker compose up -d` would see no difference and leave the new version, against AC 10. All other labels are copied.
  - **TrueNAS** recreates the container on every start of the app, so stopping and starting it there always goes back to the install-time version. The docs say so.
  - **Order** (amends AC 9): rename the old container, create the new one under its name, stop the old one, start the new one, remove the old one. So a container that can't be created never stops the agent.
  - **Between stopping the old one and starting the new one nothing brings the agent back** if the helper, Docker or the machine dies. It's seconds, part of "No rollback in M1"; the docs name the way out: `docker compose down`, then `docker compose up -d`. After such a death `up -d` alone may only remove the new container and leave the old one stopped (found while building).
  - **"Running" means that Docker started it.** A version that starts and then crashes isn't rolled back (M7).
  - **The helper:** a command of the agent's own binary that isn't in its usage text; the image by ID; no network, no environment, no state volume; only the Docker socket, taken from where the agent's own mount has it; a fixed name, so there can't be two; no restart policy; no Compose labels; labels of its own, fixed from now on, with the update's ID.
  - **The result is the helper's exit code.** It isn't removed automatically: the next agent to start, old or new, waits for it to end, reports its result if it's the old one, and removes it and then its image, without force. So the replaced image doesn't stay. What a helper that died left behind is cleaned up when the next update starts.
  - **`docker compose down` during an update:** the helper looks again for the old container before each step. If it's gone, the helper removes what it made and ends. `down` may leave an image because the helper still uses it; the docs say to remove the helper's container if it's still there, since no agent is left that would, and to run the removal again.
  - **The documented removal gets a second command.** `down --rmi all` removes only the image that `compose.yaml` names, never the one an updated agent runs. The image gets a label, and `docker image prune --all --force` with that label as its filter removes what's left, the same on every machine. Amends `m1/install-bundles` AC 13, with its test and the advice in both removal blocks.
  - **What goes into the new container:** everything that inspecting the old one shows, unknown fields included, minus what came from the old image (its environment, command, entrypoint, labels, folder, user), which the new image has its own of, and minus the host name, which Docker fills in. An agent whose container isn't on the host's network refuses: the bundle always is.
  - **Docker's API through the standard library,** not Docker's Go SDK: the SDK would drop the fields it doesn't know. ARCHITECTURE §14's SDK is for the Docker module (M4). The version is the daemon's, at most the highest one tested and at least 1.41 (Docker 20.10); below that the agent refuses.
  - **Pull:** without credentials; 60 s of silence or the 5 minutes end it; every line of the answer is read, because Docker reports failures inside a 200. Then the image `repository@digest` has to list that digest. No size limit: Docker offers none.
  - **An agent that can't find its own container refuses.** It has to be exactly one.
  - **Tests:** the real update, in a test of its own, on both of Docker's image stores; a signed release whose image can't start, so the old agent comes back and the hub shows the reason; and a stand-in for Docker's API for a container that can't be created, containers that vanish at each step, and each way a pull fails.
  - *Settled while building task d:*
    - **The refusals** (Docker too old, no container of its own, not on the host's network) come as a failed update with their code, as task c's do.
    - **Once the helper runs, the 5 minutes no longer end the update:** the agent waits up to 3 more for it, 8 in all, which is within the hub's 10. A stop in those last 3 goes unnoticed, and Docker ends the agent after its 10 seconds.
    - **The helper ignores a request to stop,** so it finishes what it began.
    - **A stop during the helper's own start leaves the helper alone** (decided by the owner, 2026-12-29): the stop may come from a helper so fast that Docker hasn't yet answered the request to start it. Once Docker is asked, only the update's time limit ends that request, and the helper is then removed. Before that, a stop means that none is started. Until then such a stop removed the helper, which left the machine without an agent. Seen only with the tests' stand-in for Docker. A user's `docker stop` in that moment doesn't end the update either, as it already didn't a moment later.
    - **Its log,** at most 64 KiB, goes into the agent's log before the helper is removed, when it failed.
    - **The image of a version that couldn't start** stays until the removal.
    - **A container that has the helper's name but not its label** isn't ours: it stays, and the update fails.
    - **The new agent reports success even if its helper failed afterwards,** because it runs.
    - **An agent looks for a helper for at most 10 seconds at its start.** If Docker doesn't answer by then it serves without a result, and the hub records `interrupted`: an agent that never serves would be worse. The next update cleans up.
- **Redirects only to known servers** *(2026-12-19, decided with the owner; changes tasks a–c's "any HTTPS URL")*: a redirect is followed only to the server of the release files URL or to one on a configured list. Anything else is refused.
  - **Why:** whoever took over a lab's own download server could otherwise send agents to any HTTPS server inside its network, where names are easy to guess and certificates valid. Nothing could be installed that way, but an agent reaches what an outsider can't. Refusing private addresses instead would have left every public server open and needed a check of each connection's address.
  - **The setting** `releaseRedirectServers`: at most 10 servers, each a host with an optional port, under the host rules of the release files URL; stored in lower case, without port 443 and without duplicates. No wildcards, no paths: GitHub's path differs for every file. Default: `release-assets.githubusercontent.com`, where GitHub keeps release files. `null` brings the default back, `[]` allows none. Audited like the others, and a change makes the hub try its fetch again at once.
  - **A setting, not a constant,** because GitHub has changed that server before. Agents with a built-in name couldn't even download the update that fixes it.
  - **The rule is one function in `internal/shared/distribution`** for the hub's fetch and the agents' download: HTTPS, at most 10 redirects, and host and port (443 if none is given) equal to an allowed server's, whatever the case. It compares names, not addresses: a name that is pointed elsewhere fails at the certificate.
  - **The hub sends the list with each update** (a new field). An agent that gets none follows redirects only to the server of the release files URL.
  - **A refusal has its own code,** `redirectRefused`, also for a redirect that isn't HTTPS, so it's clear that the list is what to look at. The log names the refused server, never the rest of the URL.
  - **The hub's own fetch gets the same code** as the reason of a failed release, instead of `unreachable`. After a change at GitHub that's where the problem shows first.
  - **A redirect to a host with a non-ASCII letter is refused** (from the security review): lowering `İ` gives a plain `i`, while the connection goes to another name. Allowed servers are always ASCII.
  - **A port is stored in plain decimal form,** so one with leading zeros is refused.
  - **The agent takes the list as it's sent:** an entry that isn't a server matches nothing and doesn't fail the update.
  - **No failed download logs a redirect's URL,** whatever the reason: GitHub's has a short-lived token in it.
  - *Settled while building it:* an eleventh redirect stays `downloadFailed` (or `unreachable`), since the list isn't what to look at then. A list equal to the default is stored as the default, so it follows a later version's.
  - **Docker isn't covered:** it fetches images itself, and an agent can't tell it which redirects to follow. Accepted by the owner (2026-12-19): whoever takes over the server that the images come from could make Docker open an address in the network, without credentials or an answer, when an agent is installed or updated. The digest keeps any other image out. Every image pulled with Docker carries the same risk, and avoiding it would mean that the agent downloads images itself.
  - **The install commands get the same rule** in a task of their own, e, after c: it amends `m1/install-bundles`, whose `curl`, `wget` and PowerShell downloads follow any redirect today.
- **Settled before building task e (AC 14, the install commands)** *(pre-build question pass, 2026-12-19; `curl` and `wget` tried in a Debian container)*:
  - **The script follows redirects itself:** one request per step with following turned off, then the check, then a request for exactly the text that was checked. No tool can limit redirects to a list. Codes 301, 302, 303, 307 and 308; at most 10; an eleventh, or a redirect without a place to go, is an ordinary failed download. Windows keeps its one time limit for all steps together.
  - **The check compares the beginning of the URL, character by character:** it has to start with `https://<server>/` for one of the allowed servers, and the rest has to be printable ASCII without spaces. So no script takes a URL apart, changes its case or has locale rules to get wrong. It's stricter than the hub and the agent: a redirect that writes an allowed server in upper case, with `:443` or with a user name is refused. GitHub's doesn't.
  - **A `Location` that begins with a single `/`** stays on the server that sent it. Any other that isn't an `https://` URL is refused.
  - **The hub puts the finished list into the bundle,** the release files URL's own server included, in the form that the hub's and agents' rule compares, from one function in `internal/shared/distribution`. One quoted literal at the top, like the other values, checked again by the generator with its own pattern; an entry that fails is left out, as agents do.
  - **`curl`:** `--no-location`, which also beats a `location` in root's `.curlrc`, and `--write-out` with the code and `redirect_url`, which is already absolute.
  - **`wget`:** `--max-redirect=0 --server-response` under `LC_ALL=C`; the last status line, and exactly one `Location` header in any case, from its error output. Output without a status line (another `wget`) stops the install with the advice to install `curl`. Its own error messages are still shown for a failure that isn't a redirect.
  - **Windows:** `AllowAutoRedirect` off; exactly one `Location` header; the answer of each step is closed, since .NET allows two connections per server; `StartsWith` with an ordinal comparison.
  - **With `curl` the resolved URL is checked,** not the header as the server sent it, so it takes a few redirects that the other two refuse: `//host/` and a path without a slash, the first of two `Location` headers. What is requested is always exactly what was checked.
  - **The message** names the refused server only if it's made of letters, digits, `.`, `_`, `-`, `:` and brackets, since it goes to a root terminal, and never the rest of the URL. It says where to allow it: the hub's setting `releaseRedirectServers`, and then a new bundle. *(Superseded by [m2/accounts-and-sessions](../m2/accounts-and-sessions.md), AC 18: it names the field in Settings.)*
  - **Tests** for `curl`, `wget` and PowerShell: AC 13's cases, a redirect to HTTP, to `//host/`, with a user name, to a `file:` URL (Windows), two `Location` headers, control characters, a relative one that works, a listed server that works, an empty list, and the eleventh. The refused server gets no request.
  - **On real Windows** before the merge: a bundle whose download is redirected, once to a server on the list and once to another, in the owner's Windows Sandbox.
- **Docs** (AC 12): `docs/updating-agents.md`, made by whichever of c and d comes first, and extended by the other.

## Acceptance criteria

### Protocol versions

1. A version-neutral handshake service, in its own proto package outside `elohim.agent.v1` and never changed incompatibly, reports the agent's protocol major and version. The hub calls it first on every connection and speaks majors N and N−1 (in M1 only v1 exists). An agent reporting any other major shows as **incompatible** and writes an audit entry, and the hub calls nothing else on that connection. Tested with a fake agent reporting an unsupported major.
2. `task check` fails on a breaking change to a released agent protocol package compared with `main`, using a proto breaking-change checker such as `buf breaking`.

### Update request

3. `POST /api/v1/machines/{id}/update` asks the machine's agent to update to the hub's current verified release and returns 202. It returns 409 as problem details if the hub has no verified release, the machine isn't up, its version isn't known, the agent already runs that version, or an update is in progress. Each request writes an audit entry.
4. The hub sends the agent the manifest, its signature, the release files URL and the agent image repository. The agent verifies the signature with its compiled-in keys and parses the manifest (`m1/release-manifest` ACs 3–4), and picks the artifact for its packaging, OS and architecture. It accepts any signed release, older ones included, and never compares against the hub's version. A bad signature, a manifest that doesn't parse, or no matching artifact is refused with a reason, each with a test.
5. Native downloads use HTTPS only, follow redirects only to known servers (see Decisions), with a size cap and timeouts, into a temporary file next to the current binary. The SHA-256 is checked before anything changes. Any failure before the swap (download, hash, disk) leaves the agent unchanged, deletes the temporary file and reports the reason, tested for each case.

### Native

6. **Linux:** the agent renames the verified file over its binary (atomic, same filesystem) and exits with a distinct exit code. The systemd unit from `m1/install-bundles` restarts it on failure. Tested in the Debian systemd container: the agent comes back on the new version and reconnects.
7. **Windows:** the agent renames its running executable to `.old`, moves the new one into place and exits, so the service's restart-on-failure starts the new version. The next start deletes `.old`. Tested with the file operations faked (the Windows known gap in `m1/install-bundles`). *(Amended by [m2/ci](../m2/ci.md), 2026-12-24: these tests now also run on GitHub's Windows machine, where Windows itself renames the files. That it holds on to a program is still faked. The restart by the real service is still tried by hand, since there is no hub there.)*

### Container

8. The agent finds its own container through the Docker socket (the container whose process ID matches its own, which the host PID namespace makes visible), pulls `<agent image repository>@<digest>`, and checks that the pulled image has that digest.
9. A helper container started from the agent's current image recreates the agent: same configuration, mounts, network and PID mode, restart policy and labels (except the one that names the image, see Decisions), on the new image. The old container is renamed, and removed once the new one is running. If the new container can't be created or started, the helper removes it and starts the old one again under its original name.
10. An integration test brings up the compose bundle from `m1/install-bundles` against a test hub and a test registry holding two releases, updates the agent, and sees it reconnect on the new version with its Compose labels intact. Re-running `docker compose up -d` afterwards returns it to the old version, and the hub shows an update available.

### Status

11. `GET /api/v1/machines` shows each agent's version and protocol major, and an update state: `available` (its version differs from the current release, older or newer), `updating`, or `failed` with the reason. `updating` becomes `failed` if the agent hasn't reconnected on the target version within 10 minutes. Each outcome writes an audit entry. Reasons are fixed codes; one from the agent that the hub doesn't know is shown as `other`.
12. `docs/` describes updating an agent, and that re-running an old compose file puts the agent back on its install-time version.

### Redirects

13. The hub's fetch and native downloads follow a redirect only over HTTPS and only to the server of the release files URL or one in `releaseRedirectServers`; any other is refused before a request is sent there, and an update then fails with `redirectRefused`. Tested for another host, another port, a name that only begins or ends like an allowed one, and a second redirect that leaves the list. `GET` and `PATCH /api/v1/settings` read and change the list.
14. The install commands for Linux (`curl` and `wget`) and Windows follow the same rule with the list as it was when the bundle was made, and say which server they refused.

## Out of scope

- Automatic updates, the per-machine auto-update setting, and rollback after a new version has started (M7).
- Hub self-update (M2).
- Module dependencies such as Caddy, and third-party module binaries (M5 and later).
- Independent hub and agent versions.
- Any UI for updates (`m1/host-screens`).
