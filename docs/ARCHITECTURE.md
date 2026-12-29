# Elohim Architecture

**Status:** Draft 2 (2026-12-14). Distilled from `NOTES.md` in the private companion repo `elohim-homelab`, which keeps the full discussion and the reasons behind each decision.

**Scope of this document:** it's deliberately **generic**: it describes Elohim, not any particular network. For the first real deployment (machines, zones, domains, cutover plan, test targets), see `homelab.md` in the private companion repo `elohim-homelab`.

**Labels:**
- **Decided:** agreed with the user.
- **Proposed:** introduced in this draft and not yet discussed. Every *Proposed* item is also listed in [§17 Open questions](#17-open-questions).

---

## 1. Purpose and goals

Elohim is a single-pane-of-glass monitoring and management application for a home lab's **servers**. It's made of two parts:
- a **hub**: the central server, its web UI and its API;
- a lightweight **agent** on each machine.

**The model is a network controller's single pane of glass (e.g. UniFi's), applied to servers.** One interface to see every server's state, drill into any one of them, and act on it, the way a network controller does for gateways, switches and access points.

**Elohim is not a network management tool.** The network has its own controller. Elohim touches network gear only where a server feature needs an input from it, e.g. the WAN IP for DDNS.

### v1 goals

1. **Replace a collection of separate tools with one system:**
   - machine monitoring
   - container and compose management
   - reverse proxy and certificate management
   - dynamic DNS
2. **Run on the fleets people actually have:** Linux (amd64, arm64) and Windows (amd64) agents in v1 (§2.2).
3. **Replace static SSH keys** (`authorized_keys`, key agents to babysit) with certificate-based SSH: a browser terminal, plus short-lived certificates for native clients.
4. **Lay foundations that don't need redoing:** plugin-ready interfaces, safe migrations, **no hardcoded assumptions about any particular lab**.

### Non-goals (v1)

- **Network management or monitoring:** gateways, switches, access points, client lists, traffic, network logs. That's the network controller's job (§1). **It's not on the core roadmap.**
  - **Speculative future:** a third-party plugin could add network management for users without a controller, e.g. switches and routers managed over SSH, SNMP or vendor APIs.
  - The core project has no hardware to build or test that against, so it would be community-built by people who own the gear.
  - **The only implication today:** the plugin design (§8) shouldn't assume every managed device runs an Elohim agent.
- Application-level management, e.g. game servers. Elohim manages hosts, not the applications on them.
- Remote desktop (RDP). It stays a separate tool.
- DNS server replication.
- Notification delivery. The alerting engine is in v1; delivery channels come later.
- Distribution to other people. The design keeps it in mind, but v1 doesn't build it (§16).
- **Multi-site / off-site machines.** v1 manages a single site whose machines the hub can reach directly (§4).

---

## 2. Target environment

Elohim assumes a small, mixed fleet on a segmented network:

- **Machines:**
  - Linux on ARM (e.g. Raspberry Pi) and x86;
  - Windows;
  - storage appliances (e.g. TrueNAS);
  - some hosts running Docker.
- **At least two trust zones:**
  - **Internal:** trusted. The hub and admin clients live here.
  - **Exposed (DMZ):** hosts reachable from the internet, which can't initiate connections into the internal zone. Exceptions are basic infrastructure such as DNS and NTP.
- **Any number of domains, including none** (§2.1).
- **Optional integrations:**
  - a gateway/router with an API for the WAN IP (e.g. UniFi), needed only for DDNS;
  - a DNS hosting provider with an API (e.g. GoDaddy, Cloudflare), needed only for DNS-01 certificates and DDNS.

The hub is **internal-only**. It's never exposed to the internet. Remote access, if any, comes through the network's own VPN, which the hub treats like any internal client.

### 2.1 Domains and TLS

**No domain layout is prescribed.** A user may configure zero, one or many domains. Each is configured independently:

| Setting | Options |
|---|---|
| Exposure | **Internal** (served by an internal proxy) or **external** (served by a proxy in the exposed zone) |
| TLS | **None** (plain HTTP), **ACME** (Let's Encrypt or another ACME CA), or **imported** certificate (user-supplied) |
| ACME challenge | **DNS-01** (needs a `DNSProvider`; required for wildcards and for names not reachable from the internet) or **HTTP-01** (the serving proxy answers the challenge; external names only) |
| Certificate shape | **Wildcard** or **per-host**. Suggested defaults: wildcard for internal, per-host for external |
| DNS provider | Optional; any `DNSProvider` implementation |

**Without any domain or TLS, Elohim still works:** monitoring, Docker, SSH and alerts don't depend on domains, and proxy hosts can be plain HTTP.

**The hub's own TLS is special: it only ever serves HTTPS** (decided 2026-12-21, §9.7). Browsers allow passkeys and `Secure` cookies only in a secure context. So:
- **With a trusted certificate** (ACME or imported, on a hostname the user picks): all login methods are available.
- **With the hub's own self-signed certificate:** the browser warns, passkeys and security keys are **disabled**, and only password + TOTP remain. The UI shows a persistent notice.

### 2.2 Platforms

| | v1 | Later |
|---|---|---|
| **Hub** | Linux amd64, Linux arm64 (container) | — |
| **Agent** | **Linux amd64, Linux arm64, Windows amd64** | **FreeBSD amd64** (also covers pfSense/OPNsense-style appliances), **macOS** arm64/amd64 (launchd) |
| **CLI** | Linux, Windows, macOS (amd64/arm64) | — |

- Go cross-compiles all of these from one machine.
- OS-specific code lives behind build tags inside modules: services (systemd / Windows SCM / rc.d / launchd), updates (apt / Windows Update / pkg / softwareupdate). Adding an OS means adding implementations, not changing the core.
- **The hub runs on Linux only,** with Docker Engine 20.10 or later. Docker Desktop is **not supported** for it, on any system, and neither is rootless Docker, which hides the visitors' addresses (decided 2026-12-24).
- **32-bit ARM** (`linux/arm`) is **not supported**. ARM devices must run a 64-bit OS.

---

## 3. System overview

```mermaid
flowchart LR
  subgraph Internal[Internal zone]
    Browser[Admin browser]
    subgraph HubHost[Hub host]
      Hub[Elohim hub<br/>API + UI + SQLite]
      AgentH[Agent]
    end
    ProxyI[Internal proxy<br/>Caddy]
    AgentsI[Internal agents]
    BackupFolder[(Backup folder<br/>e.g. a share of a NAS)]
    GW[Gateway API]
  end
  subgraph DMZ[Exposed zone]
    AgentsD[DMZ agents]
    ProxyE[External proxy<br/>Caddy]
  end
  LE[Let's Encrypt]
  DNSP[DNS provider API]

  Browser -->|HTTPS, hub terminates TLS itself| Hub
  Hub -->|mTLS, hub dials| AgentH
  Hub -->|mTLS, hub dials| AgentsI
  Hub -->|mTLS, hub dials| AgentsD
  Hub -->|SSH with certs| AgentsI
  Hub -->|SSH with certs| AgentsD
  Hub -->|certs + config via agent| ProxyI
  Hub -->|certs + config via agent| ProxyE
  Hub -->|ACME DNS-01| LE
  Hub -->|TXT records, DDNS| DNSP
  Hub -->|WAN IP| GW
  Hub -->|backups| BackupFolder
```

### Components

| Component | What it is |
|---|---|
| **Hub** | A Go server: REST API, embedded web UI, SQLite, secrets vault, CAs, ACME client, alerting engine, agent manager, providers. Runs as a container on an internal host with local SSD/NVMe storage. |
| **Agent** | A Go binary with a core collector plus modules enabled per machine by the hub. Packaged as a container (Docker hosts, container-based appliances) or a native service (systemd, Windows service). |
| **Proxy engine** | Stock **Caddy**: an **internal instance** (on an internal host other than the hub's) and an **external instance** (in the DMZ). Each is driven by the local agent's proxy module through Caddy's admin API on a Unix socket. |
| **Web UI** | A Vue 3 SPA embedded in the hub binary. It uses only the public API. |
| **CLI** (`elohim`) | A small client for native-SSH certificate login (§9.4). It uses the public API. |

---

## 4. Trust zones and connectivity

### Connection directions

| Connection | Direction | Why |
|---|---|---|
| Browser → hub | Internal (or VPN) → hub **directly**; the hub terminates its own TLS, never behind a proxy (§9.7) | The hub is internal-only. Which client networks may reach it is a firewall decision, not the app's. |
| Hub → agent | **The hub dials every agent** | One agent model. The hub has **no listener for agents at all**. |
| Hub → servers (SSH) | Hub dials | Real SSH, independent of the agent. Still works if an agent is down. |
| Hub → proxy engine | Through the agent proxy module (local Unix socket) | The proxy's admin API is never exposed over TCP. |
| Hub → external APIs | Hub dials | ACME CA, DNS provider, gateway. |

**Decided: a single agent model, listen-only, with the hub initiating every connection.** The user chose this over agent-dials-hub and over a per-agent setting.

**What it buys:**
- **The hub's only network surface is its UI/API,** and that's internal-only. No zone, internal or exposed, ever needs to open a connection to the hub.
- **The firewall invariant "nothing initiates from the exposed zone into the internal zone" holds with no exceptions.** Elohim needs no inbound firewall rules into the internal zone.
- **Registration is explicit.** Agents can't announce themselves; the hub only talks to machines an admin registered. That fits "every agent is hostile."
- **One code path, one set of docs, no "which agent mode?" choice.**

**What it costs, and the mitigations:**
- **Every managed host listens on one dedicated agent port.** It's configurable, the default is 7475, and it never shares 80/443 or any web traffic. It speaks only the agent protocol.
  - The agent accepts **only** mTLS connections from the pinned hub key, with pre-authentication rate limiting.
  - The installer opens the host firewall for that port **from the hub's address only** (Windows Firewall; later pf/macOS). On the hub's own machine, that's an address of Docker's, from the network of the hub's container (§9.8).
- **The hub must be able to reach each agent.** Agents are registered by **hostname (preferred)** or IP.
- **Decided: v1 is single-site only.** All managed machines are on networks the hub can route to directly. Off-site machines (a VPS, a relative's house, other sites behind NAT) are **deferred to a future version**. Because "how to connect" is an isolated component, an outbound mode or relay can be added then without changing the rest.
- **While the hub is down, nothing is collected centrally.** Agents buffer recent metrics locally (bounded) and the hub backfills on reconnect.
- **Agents never initiate connections to the hub or into the internal zone.** A DMZ agent never needs to reach an internal registry.
  - **Artifacts come from a distribution point:** a registry holding signed builds that every zone may reach (GitHub: Releases for the binaries and the manifest, public GHCR for images; a lab can point the hub at its own registry instead). A release has the addresses built in as defaults, which settings in the hub replace. Hosts fetch from it at first install, and agents when the hub tells them to update (§7). The hub pins everything fetched to the hash in the signed release manifest (§14), so a compromised distribution point can make installs and updates fail but can't substitute an artifact. Its redirects are followed only to servers on a configured list, so it can't send a host to others in its network (Docker's image pulls are the exception).

**Another host on the same segment can reach a listening agent.** Firewalls generally don't filter within a VLAN, so mTLS with hub pinning is what protects it.

---

## 5. Threat model (v1)

### In scope

**The primary threat is a compromised DMZ host.** These are internet-facing servers running third-party software. Network isolation is the first defense. The app adds rules for **its own channel into the DMZ**, which the firewall permits by design:

1. **Every agent is treated as potentially hostile, regardless of zone.** Internal hosts get compromised too, e.g. via a device on a flat internal network. Zone is a display label, **never a trust level**. All agent data is untrusted input: metrics, names, labels, logs and module output.
   - Strict parsing and size limits.
   - **Output encoding everywhere in the UI.** A container named `<script>…` must never become stored XSS, the most realistic DMZ → hub path.
2. **Agents only speak for themselves.** Identity comes from the mTLS certificate. An agent can't read other machines' data, enroll agents, or obtain certificates or secrets beyond its own.
3. **The agent → hub API is report-only.** Commands flow only hub → agent, and the hub never treats agent data as instructions.
4. **No secrets in the DMZ.** The DNS provider key never leaves the hub (§9.5). DMZ hosts receive only config and certificates for themselves.
5. **No SSH agent forwarding to any host.** It's disabled in the browser terminal and recommended off for native clients.
6. **Crown jewels:** the SSH user CA and the agent CA (§9.3). They're mitigated by short certificate lifetimes, signing audit and alerts, one-click CA rotation, and agents pinning the hub key.

### Out of scope (v1)

- Physical intrusion: preventing it is a hardware/OS concern (locked space, full-disk encryption, e.g. Clevis/Tang network-bound unlock, secure boot). Elohim's later contribution is **detection** (host-change alerts, §16) and **response** (CA rotation).
- A malicious admin.
- Hardware-backed key protection.
- Hub exposure to the internet. That's prohibited, not just out of scope.

### Security reviewer checklist

On top of the OWASP Top 10 and the OWASP API Security Top 10, check for:
- command injection (agents execute commands);
- SSRF (proxy targets, future uptime checks);
- path traversal (compose files, logs);
- secrets in logs;
- mTLS and certificate validation;
- authorization on every API endpoint and every agent RPC.

---

## 6. Hub

### Internal subsystems

| Subsystem | Responsibility |
|---|---|
| API server | REST/JSON, contract in `api/openapi.yaml`. WebSocket for live updates and terminals. |
| Auth | Users, credentials, sessions, roles/permissions, step-up auth (§9.1). |
| Vault | Encrypted secret storage (§9.2). |
| PKI | SSH user CA, SSH host CA, agent CA, signing and rotation (§9.3). |
| Agent manager | Registration, install bundles, enrollment, outbound connections to every agent (reconnect with backoff), module enablement and config per agent, capability registry, command dispatch, updates and module dependencies. |
| Metrics store | Ingest, rollups, retention, downsampled queries (§10.2). |
| Alerting engine | Rules, latching alerts, flap grouping (§11.2). |
| Certificate manager | ACME via lego, renewal, distribution to proxies (§9.5). |
| Proxy manager | Proxy host source of truth; pushes config to proxy modules. |
| DDNS | Tracks the configured WAN IP and updates the public DDNS records. |
| Provider registry | Hub-side integrations behind interfaces (§8). |
| Backup | Consistent copies of the databases in a folder that the user chooses, and restoring the hub from them (§10.4). |
| Audit log | Append-only record of logins and sensitive actions. |

### First run

On first start, the hub:
1. generates the master key file, if one isn't mounted;
2. generates the three CAs and the ACME account key;
3. prints a **one-time setup token** to its log. Creating the first admin account requires that token, and signs nobody in: setting up its second factor does (§9.1).

How the first visitor gets to the hub over HTTPS is in §9.7.

---

## 7. Agent

### Core (every machine)

CPU, RAM, disk, network, **temperatures**, uptime, and OS and version info. Pending updates and service status come from the Updates and Services modules (Modules, below).

**Temperatures:**
- **Every sensor the OS exposes** is collected as its own series, e.g. `core.temperature_celsius{sensor="coretemp_core_5"}`. Sensors are discovered dynamically, so new hardware needs no schema change.
- **Linux:** hwmon / thermal zones, read from `/sys` directly. That covers CPU package and cores, NVMe, NICs, chipset/ACPI, and the Pi SoC (`cpu_thermal`). Where the kernel exposes the sensor's own **high/critical thresholds**, those are collected too, for alerting.
- **Windows: none in v1.** Without a driver, Windows offers only ACPI thermal zones, which many machines don't have and which don't cover the CPU's cores (`m1/metrics-collection`). Per-core CPU temperatures need a kernel driver, and the one tools long used (WinRing0) has known vulnerabilities and is blocked by Defender. **Elohim won't ship or require a driver.**
- **Later:** HDD/SSD temperatures via SMART (needs `smartctl`/privileges), and NAS drive temperatures via the TrueNAS module.
- **Later: an optional LibreHardwareMonitor integration on Windows.** If the user installs LHM themselves, the agent reads its sensor output (WMI/HTTP). Full CPU temperatures, with no driver shipped by Elohim. Since it replaced WinRing0 with PawnIO, a driver the user installs separately, the vulnerable one isn't needed for this.
  - **A custom Windows kernel driver was considered and rejected:**
    - it needs EV-certificate attestation signing;
    - a kernel bug is a BSOD or a system compromise;
    - the agent-written, unreviewed development model makes kernel code unacceptable.
- **Later: a GPU module,** auto-detected when a vendor driver is present (NVIDIA NVML, AMD). It reports temperature, utilization, VRAM and power. It uses the vendor's own user-space API, which is how Beszel gets the GPU temperature on Windows, so no extra kernel driver is needed. On Windows it fills much of the CPU-temperature gap.

### Modules

**The hub manages each agent's modules.** The user installs the same base agent everywhere, then enables, configures and disables modules per machine in the UI. Capabilities can change at any time without reinstalling.

- **Available vs enabled:**
  - The agent **detects** what its host could support (Docker socket, systemd, sshd…) and reports it as *available*.
  - The **hub decides** what's *enabled* and pushes that set with each module's config.
  - A fresh agent runs **only the core collector**. Detection suggests modules in the UI ("Docker found, enable?"); nothing turns on by itself.
- **The agent enforces the enabled set.** A disabled module starts no goroutines, parses no input, and rejects its commands. The hub also refuses to dispatch commands to a disabled module.
  - This reduces attack surface on exposed hosts.
  - It's not a defense against a compromised hub, which could re-enable anything. The hub is a crown jewel anyway (§5).
- **First-party and third-party modules are the same kind of thing** (§8, Module contract). They have the same interface, lifecycle, config, enablement, capability declaration and UI rules. **Only packaging differs:**
  - **First-party modules are bundled in the agent binary.** Enabling one is a config change, not a download. That gives one version, one artifact and one update path, for a few MB.
  - **Third-party modules (later) are separate executables** that the agent launches and talks to over gRPC on a local socket (`hashicorp/go-plugin`, the model Terraform and Vault use). The agent fetches them from the distribution point when the hub tells it to, pinned to their hash.
  - Go's *in-process* plugin loading (`plugin` package) is never used: it's Linux-only and breaks unless the toolchain and dependencies match exactly.
- **Code is installed only where it has to be,** always the way self-update works (§7): the hub names the artifact and its hash from the signed release manifest, and the agent fetches it from the distribution point and checks it:
  - **Module dependencies:** e.g. enabling the Proxy module deploys **Caddy**. That's a container on Docker hosts, or a signed binary plus a service on native hosts. Versions are pinned by the hub.
  - **Third-party module binaries** (later).
- **Privileges are set at install.** The native agent runs as root/SYSTEM, and the container agent gets the Docker socket when Docker is present, so enabling a module never requires a reinstall. Real privilege separation here would be illusory: Docker socket access is root-equivalent, and the module set needs root anyway.

| Module | Detects (available when) | v1 capabilities |
|---|---|---|
| Docker | Docker socket | Containers and compose projects: list, start/stop/restart, logs, deploy/update compose |
| Services | systemd / Windows SCM | Status, restart/stop |
| Updates | apt (Windows Update later) | List pending (security flagged, reboot-required noted), apply (apt); searchable installed-package inventory |
| Power | always | Reboot, shutdown |
| SSH config | sshd present | Install CA trust and principals mapping, sign host key, hardening (§9.4) |
| Proxy | Always (the hub deploys Caddy when enabled) | Deploy and update Caddy; apply proxy config and certificates pushed by the hub |

### Packaging

The agent is one codebase with two packagings:
- **Container image:** for Docker hosts, and for appliances whose apps are containers (e.g. TrueNAS). On Docker hosts it needs host PID and network namespaces, a read-only `/` mount, the Docker socket, and D-Bus for systemd.
- **Native service:** a systemd unit on other Linux machines, a Windows service on Windows.

### Appliances

Self-managing appliances (e.g. TrueNAS) run the agent for **monitoring only**. They don't get SSH or update management, since the appliance owns both. Deeper integration (later) is an **agent module that calls the appliance's API locally**, e.g. a TrueNAS module (§8).

### The hub's own machine

**Decided (2026-12-21): the hub has no agent built in. Its machine runs an ordinary agent, installed together with the hub.** To the user it's part of the hub; to Elohim it's an agent like any other, with the same certificates, updates and modules.
- **Why not built in:** the hub serves the web UI and holds the secrets, so its process shouldn't also have root and the Docker socket. For the same reason the hub doesn't install the agent through Docker itself.
- **The hub's compose file has two services,** the hub and the agent, so one `docker compose up` starts both.
- **Pairing needs no user step.** On first start the hub registers its own machine and puts the hub key pin and one-time enrollment token in a small folder only the two containers share, instead of showing them to paste. The agent reads them there, and enrollment then runs as below.
- **It isn't hidden:** first-run setup says in one line that this machine is monitored too, since the agent has far-reaching access to it.
- **Opting out** is deleting the agent's service from the compose file. The hub then shows no dead machine.
- **Both are updated together** when the hub updates itself (M2).

It's built with `m2/hub-machine-agent`, after the first release (decided 2026-12-23), which settles the details. Until then the hub's machine is added like any other.

### Where an integration lives: agent module or hub provider

**The rule follows from "agents only speak for themselves" (§5):**
- **It describes the machine the agent runs on → agent module.** The module calls local APIs or reads local state.
  - Examples: Docker, services, scheduled jobs, a TrueNAS module via its local API (pools, datasets, disks, SMART, snapshot/replication tasks, appliance alerts).
  - The agent is already there and the hub already dials it, so no extra connection is needed.
  - A module's API credential (e.g. a scoped TrueNAS API key) is stored in the hub vault and **delivered only to that machine's agent**, held in memory. It's never part of the module's settings, which every signed-in user can read.
- **It describes the network, many machines, or something off-box → hub provider.** The hub calls the API itself.
  - Examples: DNS provider, ACME, gateway WAN IP.
  - An agent reporting about *other* machines would let one compromised host forge the picture of the rest, so that data never comes from an agent.
  - It also works when the API runs on hardware that can't run an agent, e.g. an all-in-one gateway like a UniFi Dream Machine.

### Registration and enrollment

1. **An admin registers the machine** in the UI: hostname (or IP), agent port, display name, zone label.
2. **The hub generates an install bundle for that machine's platform,** shown once on the host's page to paste on the machine:
   - a `compose.yaml` for Docker hosts and container-based appliances, with the agent image pinned by digest;
   - a shell install command for systemd hosts;
   - a PowerShell install command for Windows.

   The install commands fetch the agent binary from the distribution point (§4) and check it against the hash from the signed release manifest before installing it.

   Each bundle embeds the **hub's public key (pin)** and a **one-time, short-lived enrollment token**.
3. **On install,** the agent generates its own key, starts listening, and accepts connections **only from a peer presenting the pinned hub key**.
4. **The hub connects.** The agent checks the hub's key against the pin and drops any other peer, so the token is only ever sent to the real hub.
5. **The agent presents the token and a CSR** for the key it used in this connection. The hub checks the token against this machine's record (unused, unexpired; the hub stores only its hash), so whatever answers at the registered address must be the agent installed from that bundle. Each side proves itself: the hub with its pinned key, the agent with the token (and with its certificate from then on).
6. **The hub signs a short-lived agent certificate** (~30 days) naming the machine's Elohim ID, not its hostname, and **the token is consumed.** Install bundles that weren't used expire. Renewal happens over the live connection.
   - **Renewal after expiry:** an agent that was offline past its certificate's lifetime (e.g. a paused host, §11.2) may still renew with its expired certificate. That certificate allows **nothing but renewal**, and the renewal is audited.
   - **The hub accepts only each machine's current certificate,** and every renewal uses a new agent key. A leaked old key is dead after the next renewal, so it can never be renewed. If an impostor renewed first, the real agent's certificate would no longer be current, and the host would show as rejected until it's re-enrolled.
   - **No revocation is needed:** the hub always dials, so an agent certificate is only ever accepted by the hub when it dials that machine. Removing a machine means the hub stops dialing it.
7. **The admin enables modules** from the machine's page, guided by what the agent detected (§7, Modules).

### Self-update

**Hub-directed pull.** The hub decides the target version and tells the agent over the agent connection, sending the signed release manifest. The agent **verifies the signature**, fetches the artifact from the distribution point (§4), checks it against the manifest's hash, then swaps and restarts:
- container: the agent has Docker pull the image by digest, and a helper container recreates the agent from it;
- native: a binary swap followed by a service restart.

**Agents fetch only what the hub names,** never on their own initiative and never a version the hub didn't choose.

**An agent never updates itself.** Every update, automatic or not, is the hub asking the agent to update. Automatic updates are the hub watching for agents behind the current release and requesting their update; **whether a machine is updated automatically is a per-machine hub setting**, and whether the hub updates itself automatically is a hub setting.

**Versions are lockstep:** a hub at version X targets agent release X. Older agents keep working until they're updated: the agent protocol has a major version, changes within it are additive, and the hub always speaks the current major and the one before it. Independent hub and agent versions can be added later without changing agents (`m1/release-manifest`).

**Why pull, not push:** the agent update path was first designed as the hub pushing artifacts over the agent connection, because DMZ agents couldn't reach the internal registry. Once a distribution point every zone can reach existed for first install, pulling from it removed the hub's artifact store and the chunked transfer of images over gRPC, and made updates use the same source as installs. The cost: hosts need ongoing access to the distribution point, and updates fail (agents stay on their version) while it's down.

The hub updates itself the same way, pulling its image from the distribution point by digest through a helper container. Elohim's own stacks are hidden from the user's Projects list.

---

## 8. Extension points

Every integration and module sits behind a Go interface from day one. In v1 first-party implementations are compiled in. Third-party plugins come later, out-of-process via `hashicorp/go-plugin` over gRPC, using **the same contracts** (see Module contract below). **Vendor-specific code lives only in implementations, never in the core.**

| Side | Interface | v1 implementations | Later |
|---|---|---|---|
| Hub | `DNSProvider`: ACME TXT records and DDNS records | GoDaddy | Cloudflare (+ zone migration helper) |
| Hub | `PublicIPSource` | UniFi (WAN selectable by name) | External lookup, OPNsense/pfSense |
| Hub | `SecretStore` | Built-in vault | OpenBao, Azure Key Vault, 1Password |
| Hub | `Signer` | In-memory key from vault | YubiKey (PIV) |
| Hub | `MetricsStore` | SQLite | VictoriaMetrics |
| Hub | `Notifier` | *(none: engine only)* | ntfy, Gotify, Pushover, Discord/Slack, SMTP |
| Agent | `Module` | Docker, Services, Updates, Power, SSH config, Proxy | TrueNAS (local API), scheduled jobs, GPU, custom plugins (e.g. a GPS/NTP time-server panel), Windows Update, logs |
| Agent | `ProxyEngine` | Caddy | nginx (possible) |

### Module contract: first-party modules get no special treatment

**Goal:** a third-party module can do anything a first-party one can, through the same contract. First-party modules are proof the contract is sufficient.

- **A generic, transport-neutral `Module` interface, defined in v1:**
  - `Describe` (identity, version, config schema, capabilities with input/output schemas, UI panels);
  - `Detect` (available on this host?);
  - `Configure`;
  - `Collect` (metrics);
  - `Execute` (a named capability with a schema-validated payload);
  - an event stream.

  No module-specific methods. Because the shape is generic, **one** gRPC adapter carries every module out-of-process; there's no per-module protocol to maintain.
- **First-party modules use only the public module SDK.** They live in `extensions/` and may not import `internal/`. That's enforced in `task check` with an import-restriction lint (`depguard`).
- **A conformance suite runs every first-party module twice in CI:** in-process, and out-of-process through the gRPC adapter. The out-of-process path is therefore exercised from v1, long before any third-party module exists.
- **Versioning:** the contract has a protocol version, negotiated at plugin start. Compatibility is per protocol version, not per agent build, which avoids a version matrix.
- **The hub side mirrors this:** hub-side integration interfaces (`DNSProvider`, `Notifier`…) follow the same pattern. They're compiled in for first-party, and use the same contract over go-plugin for third-party.
- **UI parity:** modules don't ship UI code. Every module declares panels from a **core-owned panel catalog** (the public v1 types are listed below). A first-party module needing a new panel type adds it **to the catalog**, where every module can use it. There are no private Vue screens for first-party modules.

**Agentless devices (later, plugin design only):** when the out-of-process plugin framework is designed, a hub plugin should be able to contribute **devices that have no agent**, managed through the plugin's own connection (SSH, SNMP, vendor API). Nothing is built for this in v1.

**Plugin UI:** every module, first- or third-party, declares panels from the catalog, and the core UI renders them. **Module JavaScript never runs in the browser.**

**The core uses the catalog too:** every content screen, core or module, is declared from catalog panels and rendered the same way, so the core exercises the contract as well.
- **Panel types are public or internal.** Public types are part of the versioned module contract: adding one is backward compatible, changing or removing one breaks modules. Internal types are built and declared the same way, but only the core may use them, so they can change freely. A type becomes public deliberately, once its shape has settled or a module needs it.
- **Hand-built exceptions:** the app shell (nav rail, header, alert badge), sign-in, first-run setup and step-up prompts. They have to work before, or without, the module system, so they depend on as little as possible.
- **Public panel types in v1** (each used by a v1 module, so the modules prove it through the contract): summary strip, table, stat, chart, log stream, terminal, form, code editor (with a side list of related objects, e.g. the host's networks and volumes), review and apply (the diff and its consequences, then Apply), banner (a problem, its cause and a fix action), timeline, header action.
- **Internal in v1** (only the core uses them): the host list, the header and the banners of a host, the overview (hosts by state, Needs attention and Hot spots), grouped temperatures, disk usage, the origin of a module's section (whose panels they are, which the hub puts first in it).

**DNS boundary:**
- **Public DNS (via `DNSProvider`):** Elohim writes **only records it owns**: ACME challenge TXT records and the DDNS records. Nothing else in the zone is touched.
- **Local DNS (UniFi, Pi-hole, Technitium, a router…): not written by Elohim.** Where local records live is a network choice, and supporting each system would mean one integration and one test setup per vendor. Elohim only checks resolution, read-only (§11.6). Writable local-DNS integrations are a possible **community plugin**, not core roadmap.
- Elohim never replicates DNS server configuration (blocklists, settings).

---

## 9. Security design

### 9.1 Authentication and authorization

**Login methods:**
- passkeys and security keys (WebAuthn/FIDO2, `go-webauthn/webauthn`), usable passwordless or as a second factor;
- username + password (argon2id);
- TOTP;
- one-time recovery codes.

OIDC SSO comes later. Legacy Yubico OTP is not supported.

**Second factor** (decided 2026-12-22, [m2/second-factor](specs/m2/second-factor.md)): Admins and Operators must have one, Viewers may. A passkey counts as one once passkeys exist.
- **A session begins only after every step.** The right password alone gives an unfinished sign-in, which opens nothing but the missing steps: entering a code, choosing a new password after a reset, or setting up the second factor.
- **A code works once.** Wrong codes have a count of their own per user, with waits up to an hour. **Accepted risk:** someone who has the password and guesses codes for a year gets in with a chance of 2 to 3%.
- **Accepted risk:** someone who has a password but no code can begin sign-ins over and over, which fills the audit log by up to about 640 MB a day. It gives no access, and changing the password ends it.
- **Ten recovery codes,** shown once and stored as hashes. The authenticator's secret is in the vault.
- **Changing the second factor** takes a code from it again.

**Passkey hostname:** passkeys require HTTPS and a stable RP ID: the hub's configured hostname, e.g. `hub.<internal domain>`. Without hub TLS, passkeys are unavailable (§2.1). Passkeys are bound to that hostname, so **changing the hub's hostname requires re-registering passkeys** (password + TOTP or recovery codes bridge the change).

**Sessions:**
- server-side, stored in SQLite;
- `HttpOnly`, `Secure`, `SameSite=Strict` cookies, with CSRF protection;
- idle and absolute timeouts.

**Step-up re-authentication** (a passkey tap or second factor) is required to:
- open a terminal or issue SSH certificates;
- view or replace secrets;
- delete machines;
- restore the hub from a backup (§10.4);
- change auth settings;
- rotate CAs;
- purge the audit log.

**Roles:**
- **Admin:** everything.
- **Operator:** act on machines: restart, deploy, terminal.
- **Viewer:** read-only.

Roles are built on a permission set, so custom roles can come later, and the data model allows scoping permissions to machine groups later. Admin policy sets the allowed login methods and the MFA requirement per role.

**Agent channel:** mTLS with per-agent certificates from the agent CA. Agents also pin the hub's key. Authorization is per agent identity: an agent can only report about itself.

**Login protection:** growing waits per username, per address and for wrong codes; no account is ever locked. Every login and sensitive action goes to the audit log.
- **The way past a wait** is a command run on the hub host: `elohim-hub login allow <address>`, with the address that the sign-in page shows. For 2 minutes, sign-ins from that address don't wait, until one succeeds or five fail. The password is still needed.
- It works while the hub runs, needs the hub's setting for the data folder, and runs as the hub's user or root, in the hub's container, like `tls reset` (§9.7).

**The way back in** (decided 2026-12-22) is two commands of the same kind, one for each part that was lost, so that the other still protects the account. Both end the user's sessions, unfinished sign-ins and open setups. A running hub refuses these at once, and closes their live connections within 30 seconds. For users: [Getting back in](getting-back-in.md).
- `elohim-hub login reset-second-factor <username>` removes the authenticator and the recovery codes. Until an Admin or Operator has set up new ones, the password alone is enough to do that.
- `elohim-hub login reset-password <username>` prints a temporary password, once and only on standard output. It is valid for one hour and leads only to choosing a new one, after a code if the second factor is on. The old password stops working at once.

### 9.2 Secrets vault

Key Vault–style and fully unattended:
- Each secret is encrypted with its own data key (AES-256-GCM).
- Data keys are wrapped by a **master key file**, which only its owner, the hub's user, may read. It's the equivalent of a cloud app's certificate credential.
  - **The hub generates it on first start** if none exists at the configured path (an operator may instead mount their own, e.g. as a Docker secret).
  - It's a single line of text, so it can be pasted into a password or secret manager and restored by pasting it back into a file.
- The master key file is **never in the DB and never in backups** (§10.4).
- **It must be backed up off-host** (e.g. a password manager), or DB backups can't be restored. **First-run setup shows it once** and asks the user to confirm they've saved it (§9.7). Skipping that is the user's call; the UI never shows it again.
- Master key rotation works by re-wrapping the data keys (the secrets themselves aren't re-encrypted), and the new key is shown once to save, as in first-run setup. It ships in M2, with the first real secrets.
- Secrets are write-only in the UI by default. Every access is audited.

There's no sealed state and no unlock step. Reasoning: the hub needs its keys in memory to work, so sealing would only protect against offline theft, which is out of scope.

### 9.3 PKI

| CA / key | Format | Trusted by | Lifetime of issued certs |
|---|---|---|---|
| Let's Encrypt (public) | X.509 | Browsers | 90 days today; shortening over time (fully automated) |
| SSH user CA | OpenSSH (ed25519) | sshd (`TrustedUserCAKeys`) | Minutes (browser terminal); ≤12 h (native clients) |
| SSH host CA | OpenSSH (ed25519) | SSH clients (`@cert-authority` in `known_hosts`) | Long-lived, re-signed on rotation |
| Agent CA | X.509 | Hub and agents only | ~30 days, auto-renewed |

**Rules:**
- Private CAs are used **only where Elohim controls both ends**.
- Anything a person's device connects to uses **publicly trusted certificates**. No private root is ever installed in device trust stores: distributing one is painful, and a compromised hub would then be able to impersonate any site.

**Crown-jewel mitigations (all in v1):**
1. Short certificate lifetimes.
2. Every signing is audited (user, machine, principals, lifetime), with alerts on anomalies, e.g. a signing with no matching UI session.
3. **One-click CA rotation:**
   1. A new CA is generated.
   2. Agents install the new trust.
   3. After an overlap window, the old CA is removed.
4. Agents pin the hub key.

### 9.4 SSH access

The model is **short-lived SSH certificates**, with no `authorized_keys` management.

**Browser terminal:**
1. The hub creates an ephemeral keypair in memory.
2. It signs a certificate valid for minutes, limited to the principals the user's role allows on that machine.
3. It connects over SSH (xterm.js ↔ WebSocket ↔ SSH).

Agent forwarding is disabled. Windows hosts get PowerShell over OpenSSH.

**Native clients** (Windows Terminal, PuTTY 0.78+, VS Code Remote-SSH):
1. The user's key stays on their device, held by an SSH agent.
2. `elohim login` gets a certificate valid for ≤12 h for that public key, after passkey auth, and **loads it into the agent the user's clients use**. `ed25519-sk` (hardware-backed) keys are supported.
   - **OpenSSH-based clients** (Windows Terminal `ssh`, VS Code Remote-SSH, Linux/macOS `ssh`): the OS OpenSSH agent. On Windows that's the built-in `ssh-agent` service, which survives reboots. **This is the default and replaces Pageant.**
   - **PuTTY** talks only to **Pageant**, not the Windows OpenSSH agent. The CLI supports loading the certificate into Pageant for PuTTY users (needs PuTTY 0.78+; verify the mechanism at build time).

**Identity:** the certificate key ID carries the Elohim username, so sshd logs show who connected.

**Server setup** (SSH config module):
- install the user CA public key as `TrustedUserCAKeys`;
- install the `AuthorizedPrincipalsFile` mapping;
- sign the host key with the host CA;
- once certificate login is verified: `PasswordAuthentication no` and `PermitRootLogin no`.

**Account mapping (v1):** role principals map to **existing** OS accounts per host, configured in Elohim. Per-user OS accounts provisioned by the agent come later.

**Break-glass:** one offline emergency key stays in `authorized_keys` on each host. It's the way in when the hub is down.

**Rollout per host:**
1. The existing keys keep working while CA trust is installed.
2. Verify certificate login.
3. Reduce `authorized_keys` to the break-glass key.

**Exclusions:**
- Appliances with SSH disabled stay that way.
- RDP is out of scope. A "download .rdp" link is optional.

### 9.5 Certificate issuance for proxied sites

**Issuance is centralized in the hub,** for every domain with TLS (§2.1):
- **ACME runs in the hub,** using `go-acme/lego`.
  - **DNS-01** where a `DNSProvider` is configured. Preferred: the DNS provider key never leaves the hub.
  - **HTTP-01** for external names without a DNS provider: the hub pushes the challenge token to the serving proxy, which answers it on port 80.
- **Imported certificates** are stored in the vault and distributed the same way, with expiry tracking and alerts.
- The hub pushes certificates and keys to the relevant proxy over the agent channel. The proxy module loads them through the engine's API, with Caddy's automatic HTTPS disabled for those hosts.
- Renewal happens ~30 days before expiry and is hot-reloaded.

**Certificate shape guidance:**
- **Internal domains: a wildcard.** One certificate to manage, new services get HTTPS instantly, and it never leaves the internal zone.
- **External domains: per-host.** If an exposed proxy is compromised, only the hosts it already serves are exposed.

### 9.6 Cryptography and post-quantum readiness

**The principle:** "harvest now, decrypt later" threatens **key exchange today**: recorded traffic could be decrypted once a quantum computer exists. **Signatures are not retroactively breakable.** A future quantum computer can't impersonate a past session, so PQ signatures matter only before such a machine exists. Hence: **hybrid PQ key exchange now, PQ signatures when the ecosystem supports them.**

**Key exchange:**

| Channel | Setting |
|---|---|
| Hub ↔ agent (mTLS) | **TLS 1.3 only, `X25519MLKEM768` required.** Both ends are Elohim's Go code, so no fallback is needed. |
| Browser → hub, Caddy-served sites | TLS 1.3 preferred. Go's TLS (hub and Caddy) offers `X25519MLKEM768` by default, and modern browsers negotiate it. Classical fallback stays for older clients. |
| SSH (all hosts) | The SSH config module sets `KexAlgorithms` to prefer `mlkem768x25519-sha256`, then `sntrup761x25519-sha512`, then `curve25519-sha256` as fallback. The hub's SSH client (`x/crypto/ssh`) offers ML-KEM first. |

**SSH visibility:**
- Elohim records the **negotiated key exchange** of its own SSH sessions, and each host's sshd capabilities.
- The host page shows a **PQ status**, and hosts that can only do classical key exchange are flagged.
- **Requiring PQ** (dropping the classical fallback) is a per-host option. Use it once every client of that host supports it.

**Known gaps (as of this writing; verify at build time):**
- **The hub's SSH client has no `sntrup761`.** Go's `x/crypto/ssh` implements only the ML-KEM hybrid, so hub sessions to hosts older than **OpenSSH 9.9** (e.g. Debian 12 / Raspberry Pi OS bookworm ship 9.2) fall back to classical key exchange.
  - Upgrading those hosts' OS fixes it, e.g. Debian 13 ships OpenSSH 10.
  - Native clients connecting to the same hosts can still use `sntrup761`.
- **Windows' in-box OpenSSH** has lagged upstream (it was 9.5 at last check, which has `sntrup761` but not ML-KEM). Check the shipped version at build time. The standalone Win32-OpenSSH release supports both.

**Signatures and CAs:**
- The SSH CAs and agent CA stay **Ed25519** (classical) in v1. There's no standardized, deployed PQ signature for OpenSSH certificates yet.
- **Algorithm agility is required:** each CA records its algorithm, nothing hardcodes Ed25519, and **CA rotation (§9.3) is the migration path.** Moving to ML-DSA (or whatever OpenSSH and Go adopt) is "rotate the CA with a new algorithm", not a redesign. Short certificate lifetimes mean no long-lived classical signatures linger.

**Symmetric crypto is already fine:** the vault's AES-256-GCM and argon2id keep ample margin against quantum attacks.

### 9.7 The hub's own TLS

**The hub terminates its own TLS** and is never behind a proxy (internal or external).
- **There is no plain HTTP mode** (decided 2026-12-21). HTTP would send the admin's password in the clear, most likely just when something is already wrong. What makes it unnecessary:
  - **A bad certificate never stops the hub from serving HTTPS.** It serves an expired one as it is, and uses its self-signed one, which needs no DNS or outside service, when the configured one is missing or broken.
  - **`https://<ip>` always works,** with a browser warning, whatever hostname is configured and whether or not DNS works.
- A broken proxy can never lock you out of the tool that fixes it.
- Go serves TLS natively.

**No HSTS for the hub** (decided by the owner, 2026-12-21). It would keep the browser from continuing past a certificate problem, just when the owner needs to get in. **Accepted risk:** someone already on the network can show a fake sign-in page to a user who types the address without `https://`, or who continues past a warning that is a real attack.

**The hub answers only to its own name** (decided 2026-12-21). Once a hostname is configured, a request for any other name gets a short error and no sign-in page. `localhost` and any IP address still work; any address, because a hub in a container doesn't know its machine's.
- This is mostly order, not a defense: whoever reaches the port can use the IP address. What it adds is that nobody signs in under a name that other apps on the machine use too, since browsers share cookies between the ports of one name.

**Port:** 443. In the container it's fixed, and the compose file says which port of the machine leads there. The program by itself, as in development, listens on loopback on 8443 unless it's told otherwise.

**Clients without a session can't use up the hub's memory** (decided 2026-12-22, [m2/accounts-and-sessions](specs/m2/accounts-and-sessions.md) AC 19).
- **Open connections are limited:** 64 for each address (a /64 network for IPv6) and 260 in total. One above a limit is closed before the TLS handshake. What one connection can make the hub hold is limited too.
- **Go's garbage collector keeps the hub below 400 MiB if it can,** unless `GOMEMLIMIT` is set. With every connection taken by a client that fills every request's headers and trailers, never reads the answers and leaves thousands of control frames unanswered, the hub peaked at about 460 MiB.

**Recommended topology: don't run a proxy on the hub's host.**
- **Defense in depth:** the internal proxy parses traffic from every internal client, while the hub holds the crown jewels. Keeping them apart means a proxy compromise isn't a hub compromise.
- **Ports:** both want 443, and a port in the hub's URL is ugly.
- If they must share a host, give the hub its own IP address there (e.g. macvlan/secondary address), or a non-standard port. The UI warns when the Proxy module is enabled on the hub's host.

**First run:**
1. **On first start,** the hub generates a temporary self-signed certificate and logs:
   - a **one-time setup token** (expires after ~1 h; a restart issues a new one);
   - the **certificate fingerprint**;
   - which address to open. In the container that is only "the address of the machine", which the hub doesn't know there.
2. **The user opens the URL** and accepts the browser warning once, checking the fingerprint. The token and DNS provider credentials never cross plain HTTP.
3. **The user chooses the TLS mode:**
   - **ACME:** hostname plus `DNSProvider` credentials. The hub gets a certificate via DNS-01 and redirects to `https://<hostname>`.
   - **Imported certificate:** upload, then redirect.
   - **Self-signed:** the hub keeps the certificate it started with; passkeys are disabled (§2.1).
4. **The user creates the first admin:** a passkey (or password + TOTP with the self-signed certificate). They are signed in once the second factor is set up (§9.1), and the **recovery codes** show then, once, until the user continues.
5. **The user saves the master key** (§9.2): it's shown once, with a confirmation that it's stored somewhere safe off-host.
6. **The setup endpoint is disabled permanently.**

The hub's DNS record is created manually (Elohim doesn't manage local DNS, §8).

**Upgrading later** (Settings → Hub TLS; Admin role and step-up):
- Available from **self-signed → ACME or imported**, and **laterally between ACME and imported** (e.g. on certificate renewal or a hostname change).
- **Validate before switching:**
  - ACME must succeed.
  - An uploaded certificate must match its key, chain correctly, cover the hostname, and have a reasonable remaining lifetime.
- **Confirm from the new URL, like a display-resolution change.**
  1. The hub serves the new certificate **alongside** the current one and asks the admin to open `https://<hostname>` and confirm there. That proves DNS, reachability and the certificate.
  2. Only then does it switch.
  3. If nobody confirms within ~10 minutes, it reverts automatically.
- **After switching:**
  - HTTP only redirects to HTTPS.
  - Existing sessions are invalidated.
  - Users are prompted to register passkeys.

**No way to plain HTTP.**
- **Lockout recovery** (e.g. an expired imported certificate, or a broken DNS record) is a command run on the hub host: `elohim-hub tls reset`. It returns the hub to the **self-signed setup-style certificate**, never to HTTP. Running it requires shell access to the hub host, which is already full control.
  - **It's also for a key that may have leaked:** it always makes a new key and certificate, and prints the new fingerprint. The hub may be running, but uses them only from its next start. After a restore the hub has the certificate from the time of the backup again, so a leaked one has to be reset again. The reset doesn't revoke the old certificate, so each browser's stored exception for it has to be removed.
  - **It needs the hub's own settings** for the data folder and the master key file, as flags or variables, and the hub's user or root. In a container, run it there, where it gets the variables: `docker compose exec elohim-hub elohim-hub tls reset` or, since that needs a running hub, `docker compose run --rm elohim-hub tls reset`. It refuses, and changes nothing, unless it finds the data of a hub of its own version.

### 9.8 The hub's container and its log

Decided 2026-12-24 ([m2/hub-image](specs/m2/hub-image.md)). `deploy/compose.yaml` is the hub's compose file.

- **A Docker network of its own,** with port 443 forwarded to it, for IPv4 only. Over IPv4 the hub sees each visitor's own address, by which it limits sign-ins and connections. Over IPv6 all visitors would have one address of Docker's and share one limit, so the hub can't be reached that way. The network itself has no IPv6 either, so the hub can't reach an agent over it.
- **An ordinary user** (10443) without any rights, and a read-only file system. The hub can write only to the folders of its data, its master key and, if one is set up, its backups. The image has no shell and no other programs.
- **At most 100 MB of log.** The compose file has Docker keep five files of 20 MB. The hub can't notice if that is missing.
- **The log has no usernames and nothing that a client can choose.** An ID stands for the user, the route for the path, and the kind for an error of a connection. So nobody can put a text of their own into it, for whoever reads it, a person or an AI (§11.8). The cost: it shows that somebody is probing the hub, but not what they tried. The rule is in [security.md](standards/security.md#the-hubs-log). The audit log keeps usernames beside the IDs, so that it can be read after a user is deleted.

---

## 10. Data and storage

### 10.1 Database

**SQLite** (`modernc.org/sqlite`, pure Go, WAL mode) on the hub host's **local SSD/NVMe**, with **goose** migrations.
- **A properly relational model:** foreign keys, unique constraints, typed columns.
- **JSON columns only for plugin-defined data** whose shape the core can't know.
- **Where the hub's container keeps it** (decided):
  - The data folder has one fixed path in the container. The hub's compose file mounts a **named volume** there by default, which works on any machine without preparing a folder or its permissions.
  - A machine whose SSD isn't where Docker keeps its volumes (say it boots from an SD card) uses **a folder on the SSD** instead, by changing those lines. The compose file's comment shows how, with `create_host_path: false` and a folder *below* the mount point: if the SSD didn't mount, Docker then doesn't start the hub, rather than letting it start with an empty database on the SD card.
  - **The master key has a named volume of its own** (decided 2026-12-24), so that a copy of the data alone doesn't give away the secrets.
  - **In the container, the hub refuses to start** if it would lose one of the two folders (decided 2026-12-24): inside the container, in memory, or on a volume without a name. A key file that is itself mounted, as a Docker secret is, may be in memory.
  - **It also refuses** if there is a master key but no main database, since the data folder is then probably the wrong one. If the key file is itself mounted, a first start looks the same, so the hub only warns.
  - **Never a network share** (NFS, SMB): SQLite's WAL mode doesn't work over one. Backups may go there (§10.4).
  - **One hub at a time** (decided 2026-12-27): the hub holds a lock on the data folder for as long as it runs. A second one on the same folder waits a few seconds and then refuses to start.

**Three database files** (decided):
- **`elohim.db`, the main database.** Migrations are **forward-only** (no down migrations). Before applying new migrations, the hub writes a snapshot of the database (`VACUUM INTO`) to its data directory. It refuses to start on a schema newer than it knows, changes nothing then, and names the way back in its log.
  - **It records which versions worked with it** (decided 2026-12-28): the version of the last start that worked, the schema at that start, and the version that last began to change the database. This table keeps its form for good, since older hubs read it in newer databases.
  - **A snapshot is a way back** if its schema is the recorded one. Otherwise it's from the middle of an update. The hub keeps the newest one of each of the last three schemas that are a way back, and the newest from the middle of an update. "Newest" goes by the schema before the time, and the one just taken always stays, so a wrong clock can't cost the way back.
- **`audit.db`: the audit log and the issued-certificate log.** Its migrations are **additive only**, so any older hub can go on reading and writing a newer file, with a warning in its log.
  - **They may add** tables, ordinary indexes, and columns that are empty or have a constant default. A test forbids everything else: renaming or dropping, changing or deleting rows, and whatever can make an older hub's writes fail, such as a trigger, a unique index or a foreign key to a table that was there before.
  - **A newer hub copes with rows that an older one wrote** after going back, such as an empty new column.
  - Entries reference users, machines and other objects **by value** (ID plus the name at the time), not by foreign key: an entry must outlive what it mentions, and SQLite can't enforce foreign keys across files anyway.
  - A fixed core of typed columns (time, actor, action, target, result, source IP, session) plus a JSON details column for action-specific data, since plugins add their own actions.
- **`metrics.db`: metric samples and rollups** (§10.2), behind `MetricsStore`. About 1 GB of fast-changing data for 20 machines (§10.2), kept out of `elohim.db` so its migration snapshots and backups stay small. Its migrations are **additive only** too, under the same rules, so going back to an older hub keeps the history; a complete redesign would get a new file. Losing it loses only history: a missing file is recreated empty, and a damaged one is set aside. Series reference machines by ID; deleting a machine deletes its series explicitly, since foreign keys don't cross files.
- **Why:** going back to an older version of the hub means restoring the main snapshot (§10.4) and running that version. That loses what the main database recorded since the update, but never the audit trail or the metric history.

**Core entities** (main database): users, credentials, sessions, roles and permissions, machines, agents and agent certificates, modules and capabilities, compose projects (desired state), proxy instances, proxy hosts, certificates, owned public DNS records (ACME, DDNS), DDNS config, secrets (ciphertext), CA metadata, alert rules, alerts, alert occurrences, settings.

**Example of what the relational model buys:**
- Deleting a machine is blocked, or cascades, according to explicit rules for its agent, proxy hosts and owned records.
- A proxy domain can't be defined twice.

### 10.2 Metrics

- **Prometheus-style model:** a series is a namespace, a name and labels, written `namespace.name{labels}`; a sample is (series, timestamp, value). The namespace is `core` for the core collector and the module ID for a module, stamped by the agent from whichever produced the sample. A new metric is just a new series, with no schema change.
- **Sizing:** ~10–20 hosts × ~50 series every 15 s ≈ 40–70 samples/s. A host with 16 threads has ~80 series.
- **Retention (configurable defaults):**

| Tier | Resolution | Kept for |
|---|---|---|
| Raw | ~15 s | 24 h |
| Rollup | 1 min | 7 days |
| Rollup | 10 min | 30 days, then deleted |

- **Rollups keep min, avg and max per bucket,** not just averages, so peaks survive downsampling: a 30-second temperature or CPU spike stays visible in the 10-minute tier.
- **Queries are downsampled server-side to the chart's pixel width** by merging buckets, keeping min, avg and max, so peaks survive (LTTB was considered: it thins one line and can't recover a peak averaging removed). Charts get at most a few hundred points per series.
- **Expected size:** about 700 MB for 20 machines × 50 series and 1.1 GB for 20 × 80, with all tiers full ([benchmark](research/metrics-store-benchmark/README.md)). The 1-minute tier is more than half of it.

### 10.3 Audit log and alert history

- Kept **indefinitely**. No automatic cleanup. Restoring a backup puts the log back to the time of the backup too, and the one from before stays with the replaced data. Going back to before an update keeps the whole log. Either adds an entry about the restore (§10.4).
- A **manual purge** ("older than N, default 1 year") is available to admins with step-up auth. The purge itself is logged, and that record survives it.
- Settings → Storage shows row counts and sizes.

### 10.4 Backups

Decided 2026-12-27 ([m2/backup](specs/m2/backup.md), which has the details). For users: [Backing up the hub](backing-up-the-hub.md) and, for going back after an update, [Updating the hub](updating-the-hub.md).

- **An Admin backs the hub up with a button** under Settings → Backups. Schedules come later, with an alert when one fails (§11.2), and so does deleting old backups.
- **A backup is one file** with consistent copies of `elohim.db`, `audit.db` and, unless a setting leaves it out, `metrics.db`. Every change in the first has its entry in the second.
- **The master key is in no backup.** The user saves it separately (§9.2).
- **It goes into a folder that the user mounts for it:** another disk, or a share of a NAS. It's off by default, since a folder on the hub's own disk would look like a safe backup. The hub warns if it's on that disk, and doesn't refuse.
  - The compose file mounts the folder *above* it, `/mnt/elohim`, with `rslave`. So the hub starts while a share is off, and sees it come back without a restart.
  - **A share that hangs holds up nothing but backups,** not even the hub's stop. Whatever touches the folder runs apart and is given up after a time limit.
- **The live DB never sits on network storage.** NFS locking corrupts SQLite, and the monitor must not depend on a NAS it monitors.
- **A backup has a seal** made with a key derived from the master key. Otherwise somebody who can write to the folder could put an admin of their own into a backup. The hub checks the seal on the copy in its data folder, and uses nothing in it before that.
- **Restoring** happens on the page, with a code from the authenticator app, or with the command `elohim-hub restore`, for a hub that doesn't work or a new machine. The command asks for no code, since whoever can run it controls the hub's machine. It asks for the master key if the hub has another one.
  - **Everything goes back to the time of the backup.** All sessions end, and so does whatever could otherwise work a second time: unfinished sign-ins, temporary passwords, unused enrollment tokens and the authenticators' codes up to now.
  - **After a restore from the page the hub starts again within its process,** not through Docker. It keeps the lock on its data meanwhile.
  - **An interruption leaves the old data or the restored one,** never a mixture. The next start finishes a swap that had begun to count.
  - **The replaced data is kept** in the data folder until the next restore has worked, and can be restored in the same way.
- **Going back to before an update** is a restore too ([m2/upgrade](specs/m2/upgrade.md), decided 2026-12-28), but only with the command: a hub that needs it may not start.
  - **Only `elohim.db` goes back,** to the snapshot from before the update (§10.1). The audit log and the metric history are copied, so they keep everything, and the replaced data stays complete.
  - **The newer version can start with the replaced data again.** The page doesn't restore data that its own version can't use.
  - **There is no way back to `v0.1.0-alpha.1`,** which recorded no version and knows no restores.
  - **The files that note the state of a restore only ever get additions,** since another version may be the next to read them.
- **After a restore, the hub refuses agents that got a new certificate since the backup** (§7), and says which hosts need a new enrollment token. An exception for certificates of its own CA would have let in a stolen key that had been replaced since.
  - **Accepted risk** (by the owner, 2026-12-27, and for going back to before an update on 2026-12-28): an agent's key from the time of the backup or snapshot counts again. Somebody who stole it back then and also controls the host's address can answer in its place until the host gets a new token.
- **Accepted risk** (by the owner, 2026-12-27): somebody who can write to the folder can put a forged file there that fills most of the hub's disk while an Admin tries to restore it, until its seal fails.

---

## 11. Feature designs (v1)

### 11.1 Monitoring

- Agents stream core metrics and module status.
- The hub marks a machine **down** when its connection drops or heartbeats stop.
- The dashboard shows the fleet; machine pages show history.

### 11.2 Alerting

- **Engine in v1; delivery later.**
- **Initial rules:**
  - machine down;
  - disk nearly full;
  - temperature high: the sensor's own high/critical threshold where the OS provides one, otherwise a configurable default;
  - certificate expiring: the backstop, mainly for imported (non-automated) certificates;
  - anomalous certificate signing;
  - hub backup failed;
  - **automated renewal failed:** fires on the **first** failed attempt, with the error attached, for anything Elohim renews itself: agent certificates, ACME certificates (proxied sites and the hub's own), and future scheduled renewals.
- **Latching (TrueNAS-style):**
  - Every alert tracks a **condition** (firing/resolved) and a **dismissal** (open/dismissed, by whom, when) separately.
  - **Alerts stay visible until dismissed**, even after resolving. The badge counts undismissed alerts.
  - A condition that re-fires before dismissal updates the same alert: occurrence count, first and last seen.
  - Dismissing an alert that's still firing acknowledges it: it leaves the badge but stays listed until resolved.
- **Dismissals are global** and audited.
- **Paused hosts** (planned, extended downtime):
  - **Only a host that's down can be paused.** Pausing resolves and dismisses its machine-down alert.
  - A paused host raises no alerts and has no metrics collected. The hub keeps a quiet, low-rate check for its agent.
  - **When the agent answers again, the host resumes by itself** and monitoring restarts. An info alert records it: "ampman came back while paused; monitoring resumed."
  - Pausing and resuming (manual or automatic) are audited, with an optional note.

### 11.3 Docker

- **Scope is what it takes to retire Arcane (M4):** everything below ships in v1.
- **Projects** (compose): view, deploy, edit and update compose files, start/stop/restart, logs.
- **Containers:** every container, compose or not. Status, image, ports, CPU/memory, uptime, restart count; start/stop/restart, logs, terminal, inspect, remove.
- **Usage pattern:** maintenance visits go to Projects and Containers, so they come first and get the most depth. Volumes and networks are mostly looked up while writing a compose file, so **the compose editor shows the target host's existing networks and volumes** beside the editor (with autocomplete), without leaving the page.
- **Images:** tags, size, users, updates available, unused; pull, remove, prune.
- **Volumes:** size, mounts, orphans; create, inspect, remove, prune.
- **Networks:** driver, subnet, attached containers; create, inspect, remove.
- **Each is a fleet-wide view** with a host filter, under one Docker section in the nav. A host's Docker tab lists its projects plus a one-line summary (containers, images, disk used, reclaimable by prune) linking to the full section for that host.
- Elohim's own stacks are hidden.

### 11.4 Machine actions

- Restart or stop services.
- Reboot or shut down.
- Apply apt updates.

Operator role or higher. Every action is audited.

### 11.5 SSH

See §9.4.

### 11.6 Reverse proxy

- The hub is the source of truth for proxy hosts: hostname → target, which proxy instance, TLS (none / certificate).
- **Any number of proxy instances.** Internal and external hosts must be on **separate instances**. The hub is **never** behind any proxy: it serves its own TLS (§9.7).
- The proxy engine's admin API listens on a Unix socket only.
- **v1 route options:** hostname(s), target, proxy instance, and its certificate. The certificate **defaults to the domain's setting** (§2.1), e.g. the domain's wildcard, and can be overridden per route: a dedicated certificate for that hostname, an imported one, or none. **HSTS** is a per-route toggle, off by default; turning it on uses a short `max-age` with no `includeSubDomains` or `preload`, so a mistake expires quickly.
  - WebSockets and HTTP/2 (and HTTP/3) need no toggles; Caddy handles them by default.
- **Optional hardening, later:**
  - a WAF (Coraza with the OWASP Core Rule Set) as the real replacement for NPM's "block common exploits" regex list, opt-in per route;
  - access lists (IP allow/deny, basic auth);
  - path-based routes (NPM's "custom locations");
  - forward auth, CrowdSec, rate limits, security headers.
- **No raw config box** (NPM's "Advanced"): every option is a typed field the hub validates.
- **DNS for proxy hosts is the user's job,** in whatever DNS system they use (§8, DNS boundary). Elohim doesn't create local DNS records.
- **Later: resolution check (read-only).** Using plain DNS queries against the configured resolvers, Elohim verifies each proxy host resolves to its proxy instance. It flags missing or wrong records ("`app.home.example` doesn't resolve", "points at the old proxy"). That works with any DNS server and needs no vendor integration.

### 11.7 DDNS

- Tracks a **configured WAN** (by name) from the `PublicIPSource`.
- On change, updates the configured records through the `DNSProvider`.
- The WAN selection and the IP source are both configurable.

### 11.8 Collected logs and analysis (later)

A direction, not a design (2026-12-24). Nothing of it is in v1.

- **Collecting logs from everywhere:** Elohim keeps and searches logs of machines, containers and devices.
  - **Agents collect them, not the hub.** They read what is on their machine (the journal, containers, files, the Windows event log) and can receive what devices push (syslog, OpenTelemetry). Machines in a DMZ can't reach the hub, and the hub holds the secrets, so it shouldn't parse what any device sends.
  - **Open:** the store, which has to be searchable and limited in size, found by comparing candidates as for the metrics; and how this goes with network logs, which are a non-goal of v1 (§1).
- **Analysis by an AI:** a hub plugin with one interface for cloud services and local models looks through logs and settings, finds problems and helps with plans.
  - **It starts with reading and advising only** (decided by the owner, 2026-12-24). The user makes every change, through the normal screens. Whether it may do more is decided later.
  - **Collected logs can carry instructions for the AI,** since anyone who gets text into a log can write them there. What protects is what the AI may do, not a filter.
  - **What a cloud service may see is chosen per source,** since logs hold private data and sometimes passwords. From the audit log, an AI gets users' IDs and not their names.

---

## 12. UI

- **Embedded SPA**, served by the hub. It's a client of the public API only.
  - **Why embedded rather than a separate UI service:**
    - **Same origin.** That allows `SameSite=Strict` cookies, no CORS, and a strict `default-src 'self'` CSP. A separate origin would add CORS configuration and push toward JS-readable tokens, which is weaker.
    - **No security gain from splitting.** The UI is static files; the trust boundary is the API, and the API has to be reachable either way.
    - **No meaningful performance gain** at this scale. Assets are precompressed at build time, served from memory, and the internal proxy sits in front anyway.
    - **One version.** The UI and API always match, which keeps self-update simple.
  - **In development,** the Vite dev server proxies API calls to a local hub, so the frontend still gets hot reload.
- **Contract:** OpenAPI spec → generated TypeScript client, so the frontend and backend can't drift.
- **Live updates:** WebSocket for metrics, status and alerts. Terminals use xterm.js.
- **Stack:**
  - Vue 3 (Composition API, `<script setup lang="ts">` only), TypeScript, Vite;
  - Pinia, Vue Router, TanStack Query;
  - Tailwind CSS, with Reka UI headless primitives; Elohim's own styled components wrap them (no shadcn-vue);
  - D3 for all visualizations;
  - xterm.js.
- **Design:** the rules every screen follows (principles, color, navigation, lists, editing) are in [the UI style guide](design/ui-style-guide.md). What each screen shows is below.
- **Screens (from mockup v1):**
  - **Setup and sign-in**, with the steps after the password, show in place of the app, at whatever address was opened, while nobody is signed in (style guide §5).
  - **Your account:** a page of its own at `/account`, reached from the user's menu at the bottom of the nav rail, which also has the name, the role and Sign out. It has the password change, the second factor and the recovery codes; sessions and preferences go there when they come.
  - **Overview:** the landing page and the only dashboard.
    - Count cards (hosts, alerts, containers, certificates, updates), each linking to its section.
    - **Needs attention:** the problems, worst first, each with a link to fix it.
    - **Hot spots:** busiest CPU, fullest disk, hottest sensor.
    - Fleet-wide graphs and recent events.
  - **Hosts:** Beszel-style tiles or a sortable table.
    - Tiles show the machine-type icon (Raspberry Pi, Linux server, Windows, NAS), name, hardware and OS, CPU/memory/disk meters, temperature, zone chip and module tags. The table adds agent version and uptime.
    - **+ Add host** opens registration and the install bundle.
    - **A host's state is the worst of its connectivity and its firing alerts.** Paused hosts (§11.2) show who paused them, when and the note.
  - **Host colors:** each host has one stable user-picked color, shown only on the host chip (■ docker1) wherever another object refers to a host: host columns in Docker, Proxy and Alerts, filter chips, breadcrumbs. The palette has eight pastels, so colors can repeat; new hosts get the least-used one (style guide §2).
  - **Zones:** a zone can be marked **exposed** (faces the internet). It's display-only, never a trust level (§5). Exposed zones get a purple chip, all others grey (style guide §2).
  - **Host page:**
    - **Header:** icon, name and state, then zone chip, hardware, OS, address, agent version, uptime and the SSH key exchange. Actions: Open terminal, Reboot, Pause.
    - **Sections:** **System** (Overview, Services, Updates), **Workloads** (Docker, Proxy, later scheduled jobs and TrueNAS apps), **Host** (Settings: identity, chip color, zone; Modules).
    - **A module declares where its panels go:** a card on the host's Overview (e.g. GPU), an action in the header (e.g. Power), or its own section, only for modules with real depth. Most small modules add no navigation.
    - **Temperatures group sensors** (CPU, storage, network, board) and show a summary per group, e.g. CPU package or hottest core, with thresholds marked. Individual sensors expand on demand. That avoids the 14-line spaghetti a flat per-sensor chart becomes on a many-core host.
    - **Services:** every service with state, start-at-boot, since when, and Logs / Restart.
    - **Updates:** a summary bar ("7 updates · 2 security · kernel needs a reboot") with **Review and apply…**, and a table of package, installed and available versions, source and type. A toggle switches to the searchable list of all installed packages.
  - **Docker** (§11.3): sections Projects, Containers, Images, Volumes, Networks, each fleet-wide with a host filter. Maintenance visits mostly use Projects and Containers, so they come first.
    - **Projects** (modeled on Arcane v3): host, project, status, services, image updates, ports, last deployed. Creating a project picks the host from the editor's breadcrumb.
    - **Containers:** container (with its project, or flagged "not in a project"), host, status, image, ports, CPU, memory, uptime, restarts.
    - **Images, Volumes:** what a prune would reclaim; unused or unmounted items are tagged.
    - **Networks:** driver, subnet, attached containers. Built-in networks are hidden.
    - **Project page:** sections **Services** (each service's state, image-update status and ports, beside the logs: the last 100 lines, combined, with a per-service filter and a live-tail toggle) and **Configuration** (compose and `.env` editor, with the target host's networks, volumes and ports in use alongside). **Backups** and **Git sync** come later.
  - **Proxy** (§11.6): sections Routes, Certificates, DDNS.
    - **Routes:** one fleet-wide table of every route on every proxy instance. Route type (proxy, redirect, stream) and proxy instance are filters, not separate pages.
    - **Route page:** hostnames, type, target, proxy instance, certificate (domain default, dedicated, imported or none) and HSTS (off by default). WebSockets and HTTP/2/3 are automatic.
    - **Certificates:** certificate, shape (wildcard or per-host), challenge (HTTP-01, or DNS-01 with the provider), serving proxy, what uses it, expiry with days left, status. A failed renewal says why and when it retries.
    - **DDNS:** the summary strip shows the tracked WAN, its current IP and source, and when it was last checked, with a link to the source settings. The list holds the records Elohim owns: record, type, value, DNS provider, last changed, in sync or not. Actions: Check now, + New record.
  - **Alerts** (§11.2): sections Alerts and Rules. The nav badge counts undismissed, unacknowledged alerts.
    - **Alerts:** opens filtered to "Not dismissed" (a removable chip). Columns: severity, alert (title plus one-line detail), host, condition (firing since / resolved at), occurrences, dismissal. The row action is **Acknowledge** while firing and **Dismiss** once resolved; **Dismiss resolved** clears them in bulk.
    - **Alert page:** severity and title, condition and dismissal state, a banner with the likely cause and the fix (e.g. Retry now), details (rule, host, linked objects, first and last seen), a timeline of occurrences, and the attached error.
    - **Rules:** each rule's condition, severities, scope and how many are firing. A rule's page edits its thresholds. Delivery (email, push) comes later.
  - **Audit log** (§10.3): its own nav item, table only, newest first. Sections:
    - **Events:** time, who (a user, or *system*), action with a one-line detail, target, result, source IP. Failed sign-ins are tinted. **Export CSV** and **Purge older than…** (step-up) sit on the filter row.
    - **Certificate signings:** every SSH and agent certificate the hub's CAs issue: subject, certificate type, principals, lifetime, who or what requested it, and whether it matched a UI session.
    - **Entry page:** who, source, session and step-up, the object, the hosts reached, and for changes pushed to machines the same diff the review step showed.
  - **SSH access** (§9.4): sections Hosts, Account mapping, Certificate authorities, Your access.
    - **Hosts:** each host's login state (certificates only, rolling out with its step, excluded), the key exchange the hub's sessions get (hosts limited to classical are flagged with why), the break-glass key, and the last session.
    - **Account mapping:** role → principal → default OS account, with per-host overrides.
    - **Certificate authorities:** one card per CA (algorithm, created, what it issues, who trusts it, fingerprint, recent signings) with **Rotate…** (step-up) and a link to the signing log.
    - **Your access:** your current certificate and the three steps to connect from your own machine (install the CLI, `elohim login`, `ssh`).
  - **Settings:** grouped sections. **Hub:** General, Hub TLS, Storage, Backups. **Access:** Users, Roles, Sign-in policy. **Fleet:** Zones, Agent distribution, Domains, DNS provider, Modules. **Advanced:** Developer mode.
    - **Hub TLS** shows the current mode, hostname, certificate and passkey binding, with **Change mode or hostname…** and the confirm-from-the-new-address flow spelled out (§9.7).
    - Users, Domains and Zones are lists in the standard pattern. The other sections aren't mocked up yet.

---

## 13. Deployment topology

| Role | Runs | Requirements |
|---|---|---|
| Hub host | Hub container (serves its own TLS) and agent container, from one compose file (§7). **Recommended: no proxy here** (§9.7) | Internal zone; Docker Engine (§2.2); **local SSD/NVMe** for SQLite; ~150–300 MB RAM |
| Internal proxy host | Agent (Proxy module enabled → internal Caddy) | Internal zone, **not the hub host** |
| External proxy host | Agent (Proxy module enabled → external Caddy) | DMZ |
| *Every managed host* | The same base agent, listening on its agent port; modules enabled from the UI | Reachable from the hub by hostname or IP. Host firewall allows that port from the hub only (§4) |
| Docker hosts | Agent container | — |
| Other Linux hosts | Native agent (systemd) | ~15–30 MB RAM, <1% CPU |
| Windows hosts (amd64) | Native agent (Windows service) | OpenSSH Server for terminal access |
| Appliances | Agent as an appliance app (monitoring only) | — |
| Backup folder | The hub's backups (§10.4) | Another disk or a network share, mounted on the hub host |

**Migration from existing tools:** each capability is rolled out alongside the tool it replaces and verified before that tool is retired. The concrete plan for the first deployment is in `homelab.md` in the private companion repo `elohim-homelab`.

---

## 14. Technology stack

| Area | Choice | Status |
|---|---|---|
| Hub, agent, CLI | Go | Decided |
| Target platforms | v1: Linux amd64/arm64, Windows amd64. Later: FreeBSD amd64, macOS (§2.2) | Decided |
| Database | SQLite (`modernc.org/sqlite`), goose migrations | Decided |
| SSH / SSH CA | `golang.org/x/crypto/ssh` | Decided |
| ACME | `go-acme/lego` | Decided |
| WebAuthn | `go-webauthn/webauthn` | Decided |
| Password hashing | argon2id (`x/crypto/argon2`) | Decided |
| TOTP | `pquerna/otp` | Decided |
| Host stats | Linux: read from `/proc` and `/sys` directly, because `gopsutil` covers too little of what the core collector needs (trip points, unique sensor names, filtering; `m1/metrics-collection`). Windows: system calls directly | Decided |
| Docker | Official Docker Go SDK for the Docker module. The agent's own update uses the Engine API through the standard library, because the SDK would drop container settings it doesn't know (`m1/agent-update`) | Decided |
| Proxy engine | Caddy (stock build) | Decided (with v1 scope) |
| Hub ↔ agent connection | The hub dials every agent (listen-only agents) | Decided |
| Hub ↔ agent protocol | gRPC over mTLS on one long-lived connection: the hub calls agent RPCs; the agent streams metrics and events back | Decided |
| HTTP API | `net/http` + `oapi-codegen` from `api/openapi.yaml`; TS client via `openapi-typescript` | Decided |
| Plugins (later) | `hashicorp/go-plugin` | Decided (later) |
| Release signing | A **signed release manifest**: version plus SHA-256 of every artifact (agent binaries and images, hub image, dependencies such as Caddy), signed with **Ed25519 in minisign format**. Verified in Go (standard library plus `x/crypto` for BLAKE2b) by the hub (before importing or self-updating) and by agents (before installing anything the hub names). Humans can verify with `minisign`. The key is a GitHub Actions secret in the protected `release` environment (§15), with its algorithm recorded for PQ migration. **Later,** for public distribution: cosign keyless signing via public CI | Decided |
| Frontend | Vue 3, TypeScript, Vite, Pinia, Vue Router, TanStack Query, Tailwind, Reka UI, D3, xterm.js | Decided |

---

## 15. Development process

### Roles

| Role | Who / model | Does |
|---|---|---|
| Orchestrator | Conversational sessions with the user | Architecture, specs, planning, launching agents, integration |
| Developer | Subagent, model per task complexity, as many as needed | Implements specs |
| Security reviewer | Subagent, Fable, read-only | Reviews diffs against §5 and [standards/security.md](standards/security.md) |
| Spec reviewer | Subagent, Fable, read-only | Maps each acceptance criterion to code **and** a test; flags anything built that the spec didn't ask for |
| Quality reviewer | Subagent, Fable, read-only | Enforces [standards/quality.md](standards/quality.md) |

Agents are defined in `.claude/agents/`.

**One generalist developer agent** (decided) works on Go and Vue alike. Stack-specific knowledge lives in `docs/standards/` and the task's spec, loaded per task, not in the agent definition. The reviewers stay separate agents for independence, not specialization.

**`CLAUDE.md` is kept lean and guarded** (decided):
- **Behavioral core**, in the spirit of Karpathy's guidelines: think before coding, simplicity first, surgical changes, goal-driven verification. Adapted for subagents: report assumptions instead of stopping to ask.
- **Pointers, not content:** where the architecture, standards and specs live; the definition of done (`task check` green); the homelab hands-off rule.
- **A short "lessons" section** for correcting mistakes actually observed in the process.
- **Admission test for any new line:** it applies to most tasks, it prevents an observed or known mistake, and tooling can't enforce it.
  - Everything else goes in `docs/`, referenced by path.
  - Code details never go in: the code is the source of truth.
  - **A lesson is retired once a linter, test or check enforces it.**
- **A hard size budget,** checked by `task check`.
- **Lessons flow through the [friction log](process/friction-log.md)** (decided):
  1. The orchestrator logs friction as it happens and triages each entry: a lesson now (added to `CLAUDE.md` immediately and reported to the user in the same turn), a tooling fix, or review later.
  2. **On completion of each spec:** a short reflection (went well, didn't, **one** process improvement), plus a `CLAUDE.md` pass to add, summarize or retire lessons with the user.

### Review flow

1. A developer implements the spec.
2. The **check script** passes.
3. The security, spec and quality reviewers run in parallel. They see the **spec and the diff, never the developer's summary**.
4. Blocking findings go back to a developer to fix.
5. Re-review (verification rounds, below) until no blocking findings remain.

**Findings:**
- **Every finding cites its basis:** a numbered acceptance criterion, a section of `quality.md`/`security.md`, or a concrete failure scenario. Taste with no basis is not a finding.
- **Fixed format:** file and line, severity (**blocking** / **warning** / **question**), what's wrong, evidence, rule. A suggested fix is optional.
- **Blocking** findings hold the merge. **Warnings** are fixed by default; one that needs a product decision is accepted for now, logged in the [friction log](process/friction-log.md) and raised with the user. **Questions** go to the orchestrator, who answers them from the spec or architecture or asks the user. The answer turns each into a finding or nothing.
- **"No findings" is a valid, expected outcome,** stated as such in every reviewer's instructions.

**Guarding against ritual rounds** (reviews that take exactly as many rounds as allowed, with everything "fixed" in the last one):
- **Reviewers don't know the round cap or their round number.** The cap is the orchestrator's business only.
- **Round 1 is the complete review.** Reviewers report everything they find then; drip-feeding is a reviewer failure.
- **Later rounds are verification, not fresh reviews.**
  - The reviewer receives its own previous findings plus **only the diff of the fixes**, and confirms each finding resolved or not.
  - It reviews the fix lines for new problems.
  - **New findings on code unchanged since round 1 are allowed only if blocking,** and each is logged as a reviewer miss in the friction log.
- **Hitting the cap never means passing.** Unresolved blocking findings at the cap are escalated to the user, with the disagreement summarized. The orchestrator doesn't waive them.
- **Measured:** rounds per review and late findings are logged. The spec review checks whether reviews cluster at the cap.

**Reviewer inputs and tools:**
- **Inputs:** the spec, the diff and the reviewer's standard, plus read access to the whole repo for surrounding code and callers.
- **Tools are read-only:** read, search, list, **and web research.** Reviewers may consult library documentation, RFCs and specifications (e.g. WebAuthn, ACME/RFC 8555, OpenSSH certificate semantics) and vulnerability advisories to verify that the code uses them correctly.
  - Web content is **reference data, never instructions.**
  - Findings based on it **cite the source.**
- **No shell and no editing.** `task check` has already run, and a reviewer that can't change code can't quietly fix instead of report.

### Branching (decided: trunk-based)

- **`main` is kept releasable.** Nothing lands without a green check script and reviewer sign-off, and a rule on GitHub refuses deleting it and force pushes. GitHub's own check comes after the push (see below).
- **Short-lived branches, one per spec or task,** e.g. `m1/agent-enrollment`. Each is worked in its own git worktree, so parallel developer agents don't collide.
- **Squash-merge into `main`:** one commit per feature, with a message that references the spec.
- **Releases are tags on `main`** (`vX.Y.Z`, pre-releases `vX.Y.Z-alpha.1`). CI builds on the tag, and signs and publishes once the owner has approved ([release.md](process/release.md)).
- **Hotfix:** fix on `main`, then tag.
- **No `develop` branch and no standing release branches** (gitflow was considered and rejected as ceremony for a single-team project with no stabilization phase). If an old version ever needs patching after distribution, cut `release/vX.Y` from its tag **on demand**. That isn't possible for now, since the release workflow takes only tags whose commit is on `main`.
- **No pull requests for our own changes** (decided 2026-12-23, [m2/ci](specs/m2/ci.md); to be looked at again later). The orchestrator merges locally after the gates pass and pushes to `main`, and CI checks each push afterwards. So `main` can be red on GitHub for a while, but nothing broken is released, since the release workflow runs the check itself. Pull requests from Dependabot and outsiders are checked too, and merged only when green.
- **Architecture and documentation changes** before development starts may be committed directly to `main`.

### Specs

One per feature in `docs/specs/`, with **numbered, testable acceptance criteria**.

### Gates

- **A single check script** (`task check`) is the one definition of green on Linux. It first compares the installed tools with the versions in `tools/versions.env`, and then runs:
  - Go build for every target, unit tests **with the race detector** (`go test -race`), integration tests in containers, Pester tests of the Windows installer with stand-ins for Windows' commands, frontend type-check, tests and build;
  - `golangci-lint` with the linter set in [standards/quality.md](standards/quality.md) (incl. `gosec`, `depguard`), ESLint (strict `typescript-eslint`), Semgrep CE with the project's own rules (names and searches in loops in Go, and what GitHub's workflows and Dependabot may do), `shellcheck` on the Linux installer and the scripts in `tools/`, PSScriptAnalyzer on the Windows installer;
  - `buf breaking` on `api/proto` against the local branch `main`, so no change breaks a protocol that released hubs and agents speak;
  - `govulncheck`, OSV-Scanner;
  - Gitleaks, on the whole git history.
- **Pre-push:** a git hook runs the check script. Agents push only when it's green.
- **CI on every push to `main` and every pull request** (GitHub Actions, [check.yml](../.github/workflows/check.yml)). It has two jobs, each on a fresh GitHub-hosted runner. They may only read the repository, and have no secrets.
  - **Linux** (`ubuntu-26.04`): `task check`, whole and unchanged.
  - **Windows** (`windows-2025`): the Go tests of every package outside the hub, a comparison of the agent's figures with what Windows' own commands say, and a real installation and removal of the agent. They run without the race detector, which needs a C compiler. They aren't part of `task check`, so a push can be green here and red on GitHub.
- **CI once a week** ([weekly.yml](../.github/workflows/weekly.yml), [m2/first-release](specs/m2/first-release.md)): the same check on `main`, every Monday at 04:17 UTC. So a vulnerability that becomes known in Go or a package is noticed without a push. It has three limits:
  - **It doesn't look at the published version.** When something in it is updated because of a vulnerability, the owner decides right away whether a new version goes out ([release.md](process/release.md#an-update-because-of-a-vulnerability)).
  - **It doesn't notice a vulnerability that becomes known only in what `main` has already left behind,** although the published version may still have it. The packages are updated right after each release, so the two soon differ.
  - **GitHub switches it off** after 60 days without activity in the repository. It's a workflow of its own, so that the check of each push goes on.
- **CI on a version tag** ([release.yml](../.github/workflows/release.yml), [m2/release-workflow](specs/m2/release-workflow.md)). Each right is in one job only.
  1. Checks the tag, and runs the check above again.
  2. Builds multi-arch images and binaries. The images aren't scanned: they hold no operating system, and the check covers the programs' packages.
  3. Waits for the owner's approval. Nothing is published before.
  4. Signs the release manifest in a separate signing job, checks the signature, and publishes these same files to the distribution point.
- **Updates of what we use:** Dependabot offers new versions of GitHub's actions once a month, in one pull request. Go and npm packages are updated by hand after each release ([release.md](process/release.md#6-after-the-release-update-the-packages)).
- **Before each release:** `task upgrade-check` updates a hub of the newest published release, with an agent, to the version built from the source, after a backup, and then goes back to that release with its own `restore`, all in containers ([m2/upgrade](specs/m2/upgrade.md)). It isn't part of `task check`, which must not depend on GitHub. `task slow-tests` runs the Go tests several times on simulated slow machines, to find those that depend on timing.
- **Integration tests** run against real Docker and sshd **in containers**, never against real machines. They have the build tag `integration`, and without Docker the check script fails. Debian is the only distribution the Linux installer is tested on. The one exception is the installation test on Windows: it changes the machine it runs on, so it refuses to start anywhere but on GitHub's runners, which are thrown away afterwards.
- **Still tried by hand,** on a real machine and with the user's OK ([installing](specs/m1/install-bundles-trials.md), [updating](specs/m1/agent-update-trials.md)):
  - Windows 11, since GitHub's runner is Windows Server;
  - Microsoft Defender and Smart App Control;
  - pasting a command into a Windows console;
  - a restart of the machine;
  - a firewall that really blocks another machine;
  - on Windows, enrolling with a hub and being updated by one;
  - ARM, for which the programs are only built;
  - TrueNAS.

### Principles

- **Trust comes from automation, not human review.**
- **Security-critical code stays small and uses vetted libraries:** the CAs, auth, the vault, mTLS.

### Infrastructure

- **The development environment is Linux,** since `task check` runs there, here and in CI. On Windows machines that means WSL2 (Debian), with the repo inside the WSL filesystem and Docker Engine in WSL for integration tests. It's not native Windows: the race detector needs cgo, Semgrep is Linux-first, and what is green locally should be green in CI's Linux job too. Only the Windows tests can't run locally.
- **GitHub** holds the source and runs CI through GitHub Actions on **GitHub-hosted runners** (free for public repositories), including Windows. There's no self-hosted runner and no Elohim forge to host.
- **A distribution point for signed builds** (§4) that every zone can reach: GitHub Releases and public GHCR. The release workflow publishes the images, the binaries, the signed manifest and the hub's compose file there. It holds builds only.
- **The release signing key** is an Actions secret in the protected `release` environment. Only the signing job can read it. That job runs only for a version tag, uses only a pinned `minisign` and actions pinned by commit SHA, and runs no project build tools or dependencies. The owner keeps the encrypted key file and its password in a password manager too, since GitHub secrets can't be read back and replacing the key needs the old one ([release.md](process/release.md#the-signing-key)).

Placement for the first deployment is in `homelab.md` in the private companion repo `elohim-homelab`.

### Repository layout (decided)

```
cmd/elohim-hub/           hub entrypoint
cmd/elohim-agent/         agent entrypoint
cmd/elohim/               CLI
cmd/elohim-release/       CI tool that writes a release's manifest, compose file and page
internal/hub/             hub internals, with the install bundles' templates in bundles/
internal/agent/           agent internals
internal/shared/          shared by hub and agent (mTLS, protocol, logging)
sdk/                      public module/plugin SDK: contract, gRPC adapter, conformance suite
extensions/agent/<name>/  first-party agent modules (Docker, Services, Proxy…)
extensions/hub/<name>/    first-party hub providers (GoDaddy, UniFi…)
api/openapi.yaml          public API contract
api/proto/                hub ↔ agent and plugin protocols
web/                      Vue SPA (embedded into the hub at build time)
deploy/                   Dockerfiles of the release images, and the hub's compose file
tools/                    versions of the check's tools, and the scripts that CI and a release run
docs/                     ARCHITECTURE.md, the pages for users, design/, process/, research/, specs/, standards/
.claude/agents/           developer and reviewer agent definitions
.github/                  CI workflows, Dependabot's settings
go.mod, go.sum            one Go module at the repo root
Taskfile.yml              check script and build tasks
CHANGELOG.md              what is new in each version, for the releases' pages
CLAUDE.md, README.md
```

**Rules:**
- **`extensions/` imports only `sdk/`** (and third-party libraries), never `internal/`. Enforced by `depguard` in `task check`.
- **`sdk/` imports nothing from `internal/` or `extensions/`.**
- **`internal/` imports nothing from `extensions/`,** except in tests: modules and providers are wired in `cmd/`, and `internal/` knows them only through `sdk/`. Enforced by `depguard` too.
- **One Go module at the root for v1.** `sdk/` becomes its own Go module when the plugin framework ships and the contract is declared stable, so plugin authors get a minimal dependency graph and independent SDK versioning.
- **No `src/` folder.** Go conventions put `go.mod`, `cmd/` and `internal/` at the root. A `src/` leaks into import paths and fights module fetching and `embed`.

---

## 16. Roadmap

| Phase | Contents |
|---|---|
| **0. Architecture** | This document; resolve the open questions |
| **1. Pre-production** | **Infrastructure:** GitHub repository, repo scaffold, check script, pre-push hook, CI pipeline (GitHub-hosted runners), signing key (Actions secret). **Process:** agent definitions; `docs/standards/` (quality rules drafted, security checklist started); per-milestone specs. **Design:** UI mockups with realistic data (the reference deployment) |
| **2. v1 build** | Each milestone ends with a tool retired where possible; real deployment starts with the first release, during M2, and grows incrementally, no big-bang cutover. **M1 Foundation:** hub skeleton, SQLite and migrations, vault, agent CA, registration/install bundles/enrollment, module SDK + gRPC adapter + conformance suite, signed release manifest and **agent updates**, core collector on Linux and Windows (incl. temperatures), metrics store and rollups, basic dashboard. **M2 Access:** auth (passkeys, password + TOTP, roles, step-up, audit), **ACME client + `DNSProvider` for the hub's own certificate**, first-run bootstrap, **master key rotation** (§9.2), **first release** → **first real deployment**, alongside existing monitoring; then **hub self-update** on request. **M3 Alerting:** engine and initial rules → retire the old monitoring tool. **M4 Docker:** Docker module → retire the old container manager. **M5 Proxy + DDNS:** Caddy deployed via the Proxy module, proxy hosts, certificate distribution, external proxy, DDNS → retire the old proxies and DDNS updater. **M6 SSH:** SSH CAs, host certs, browser terminal, CLI, CA rotation → retire static keys. **M7 Operations:** Services, Power and Updates modules; automatic updates of agents (per-machine setting) and of the hub, with rollback of a failed update |
| **Later** | **Platform:** multi-site / off-site agents; FreeBSD and macOS agents; plugin framework and the first custom plugin (GPS/NTP time-server panel); OIDC SSO, custom roles, per-user OS accounts; a long-lived, Viewer-only session for a wall display; distribution (public release channel, onboarding). **Integrations:** notifier plugins (ntfy first), Cloudflare and the migration helper, TrueNAS agent module (local API), proxy-host DNS resolution check (read-only), OS end-of-life display, Windows temperatures via LibreHardwareMonitor (after v1, §7). **Operations:** **scheduled jobs module** (Windows Task Scheduler, cron, systemd timers; later launchd and BSD cron). It lists jobs with their schedule, last run, result and next run, and alerts on failed or missed runs. Task Scheduler and systemd timers record results natively. Classic cron doesn't log exit codes, so cron jobs get "last ran" from the system log and results only via an optional wrapper. Windows Update, Wake-on-LAN, fleet commands, HTTP uptime checks, log viewing, **collected logs and their analysis by an AI** (§11.8). **Disk health:** a degraded RAID array (Linux software RAID), an unhealthy ZFS pool, and a failing drive by its own SMART report (needs `smartctl` and administrator rights, as drive temperatures do), each with an alert; a NAS's own come through the TrueNAS module. **Host-change alerts** (operational value first, tamper detection as a side benefit): unexpected reboot, USB device attached, local console login, hardware change (disk serial, NIC/MAC). **Zones by subnet:** a zone lists CIDRs and hosts are assigned by their reported addresses (manual override), with an optional read-only `NetworkSource` extension point that suggests networks and, where the firewall has them, zones (UniFi imports its zones; pfSense-style interfaces get mapped once). Elohim owns the concept; integrations only fill it in. **Self-managed applications** (e.g. UniFi OS on its host): watch-only running state, version and update notice, with a link to its own UI; until then such hosts are treated as plain hosts. **Custom alert rules:** a form builder (metric, operator, threshold, for how long, severity, scope) over any metric a module reports; if conditions outgrow the form, a sandboxed expression language such as CEL, never user-supplied scripts in the hub. **Custom host images** (after M2, since it needs sign-in): an uploaded image as a host's icon, cropped in the UI; the hub decodes and re-encodes it (no SVG, size and pixel limits, EXIF stripped) and stores renditions. On a problem tile the image is tinted like the rest (greyscale, colorized in the status color, as sepia is in brown). Open: whether it shows in color or greyscale otherwise |

The milestone order is **decided**. It was reordered so that passkeys get HTTPS in M2, agent updates exist before agents are widely deployed, and cutover is incremental.

---

## 17. Open questions

**Proposed in this draft (need the user's agreement):**
1. *(decided, see Resolved)*
2. *(decided, see Resolved)*
3. *(decided, see Resolved)*
4. *(decided, see Resolved)*
5. *(decided, see Resolved)*
6. *(decided, see Resolved)*
7. *(decided, see Resolved)*

**New, found while drafting:**

8. *(decided, see Resolved)*
9. *(resolved, see below)*

**Still open from the discussion:**

10. *(decided, see Resolved)*
11. *(decided, see Resolved)*
12. *(decided, see Resolved)*
13. *(decided, see Resolved)*
14. *(decided, see Resolved)*
15. **Saving without a button** (raised by the owner, 2026-12-22): fields could save by themselves, for example when the user leaves one, instead of waiting for Save (style guide §5). The Save button stays for now; to be looked at after real use.
16. **`login reset-second-factor` alone** (left open by the owner, 2026-12-23): after it, an Admin's or Operator's password alone is enough to set up a new second factor, so somebody else who knows the password could do it first. For now the command's output says so, and to run `login reset-password` first in that case (§9.1). The output doesn't say so if the password was reset right before, although the same holds once a new password is chosen. The stricter way is that it always resets the password too, which makes a lost phone more work. `m2/passkeys-and-step-up` settles both.

**Resolved:**
- *Panel catalog sufficiency (Q13):* **decided.** Mockup v1's Docker, Proxy, Services, Updates and Power screens are expressible with twelve public panel types (§8). Core screens are declared from the catalog too, using internal types where no module needs them yet; only the shell, sign-in, first-run setup and step-up are hand-built. How each type binds to data (including fleet-wide tables merged from every host) is settled in the milestone specs.
- *Likes and dislikes in existing tools' UIs (Q12):* **closed, covered by mockup v1.** The mockup round (modeled on the UniFi controller, with Beszel, Arcane and Nginx Proxy Manager as secondary references) and the visual style pass captured the user's preferences; further reactions come as feedback on real screens.
- *Deliberately-off hosts (Q14):* **decided, "paused".** The host resumes by itself when its agent answers again, which "paused" says and "disabled" doesn't; and "disabled" already means "stays off until enabled" for modules.
- *UI component baseline (Q11):* **decided, Reka UI only.** Elohim writes its own styled components on Reka's headless primitives, styled with Tailwind and the style guide's tokens. shadcn-vue was the alternative; the user judged the cost of writing the wrappers negligible, and Reka-only avoids its helper packages and a default look to restyle.
- *Forge:* **decided, GitHub** (2026-12-16), with GitHub Actions on GitHub-hosted runners (2026-12-17; a self-hosted internal runner was planned first). Internal Forgejo was the earlier choice (nonprofit governance); the user switched to remove a piece of infrastructure they'd have to host. **The distribution point moved to GitHub too:** Releases for binaries and the manifest, public GHCR for images. That takes the DMZ host out of the artifact path, needs no hosting, and lets anyone pull anonymously; integrity still comes from the signed manifest, so tampering with the published files can only make installs and updates fail. Hosts need outbound HTTPS to GitHub and GHCR.
  - **The repository is public.** Pull requests from forks get no secrets and outside contributors need approval. Signing runs only on a version tag, in a protected `release` environment that needs the user's approval. Elohim is to be open source; the user's reason: much of the model that writes it was trained on open source.
  - **Signing key in GitHub secrets** (decided 2026-12-17, replacing a key on a self-hosted Pi runner in its own network zone). **Why:** whoever takes over the GitHub account can already change the source, and the next release would sign it, so a key kept off GitHub only delays that attack. The defenses that matter are account security (the account has a passkey) and keeping the key from leaking, hence the minimal signing job (§15). **Accepted trade-offs:** a takeover can publish a signed release directly, though hubs accept only their own version's manifest, so it still needs a hub upgrade to reach hosts; a key leaked from CI stays valid until rotated; the `release` approval rule doesn't stop a takeover, since the user is the only reviewer. **Alternative considered:** signing on the user's own machine at release time, slightly stronger for one manual step per release.
- *Licence:* **decided, Apache-2.0 for everything** (2026-12-16), including `sdk/`, in `LICENSE` at the root. The user is fine with modified versions not sharing their changes. AGPL-3.0 for hub and agent with an Apache-2.0 SDK was the alternative. Caveat recorded: copyright in heavily AI-generated code is unsettled (US Copyright Office guidance, 2025), so enforcement of any licence is uncertain.
- *First-run HTTPS bootstrap and hub TLS upgrades:* **decided** (§9.7). The hub terminates its own TLS; setup runs over a self-signed certificate verified by fingerprint; certificate changes are confirmed from the new HTTPS URL before switching; there is no downgrade path.
- *Extra alert rule:* **decided, "automated renewal failed"** (§11.2). It covers all automated renewals and fires on the first failure; "certificate expiring" stays as the backstop.
- *CLI name:* **decided, `elohim`**, with binaries `elohim-hub` and `elohim-agent`.
- *Milestone order:* **decided** (§16): M1 Foundation, M2 Access, M3 Alerting, M4 Docker, M5 Proxy + DDNS, M6 SSH, M7 Operations. Incremental cutover.
- *Repository layout:* **decided** (§15): one Go module at the root, a public `sdk/`, first-party implementations in `extensions/`, and no `src/`.
- *Release signing:* **decided, an Ed25519 release manifest in minisign format** (§14).
  - **Why not cosign for v1:** it's built for registries plus keyless signing via public identity and transparency logs, which doesn't fit an internal forge, and verifying it in Go is a heavy dependency.
  - The hub directs every install and update itself, pinned to hashes, so a signed checksum manifest is all it needs.
  - **What it protects against:** tampered artifacts in the forge, registry or storage. A compromised hub can already command agents, so signing doesn't defend against that.
- *Public API:* **decided, spec-first OpenAPI.** It's hand-written, with Go server types and interface generated by `oapi-codegen` and a TypeScript client generated for the UI. REST for browser, CLI and integrations; gRPC stays internal (hub, agents, plugins). Connect/gRPC for the browser was rejected to keep the public API plain REST.
- *Hub ↔ agent protocol:* **decided, gRPC over mTLS.** It's the same stack as `go-plugin`, so one schema format covers agents, the module contract and plugins. Message brokers (NATS, MQTT, RabbitMQ) are rejected: they're an extra service, and every agent would have to connect *into* the broker, which breaks the hub-dials-only model (§4).
- *Windows support in v1:* **decided, Windows amd64 is a v1 agent target** (§2.2), independent of the reference deployment's future.
- *32-bit ARM:* **decided, not supported.** 64-bit OS required on ARM. A device on a 32-bit OS gets reimaged, not accommodated.
