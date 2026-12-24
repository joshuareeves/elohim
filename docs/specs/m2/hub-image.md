# Spec m2/hub-image

**Status:** Drafting · **Milestone:** M2 · **Depends on:** [m2/ci](ci.md) · [M2 index](README.md)

The hub as a Docker image with a compose file, and a user page on installing it.

## Decisions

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
- **The hub's log takes up 100 MB at most** *(proposed, not yet confirmed by the owner)*: the compose file has Docker keep five files of 20 MB. Sign-ins and changes are in the audit log, so they aren't lost with old log lines. The certificate's fingerprint is only logged at a start or a replacement, and the user page says that restarting the hub shows it again.
- **No usernames and no passwords in the hub's own log** (decided by the owner, 2026-12-24); the user's ID stands for the username. Passwords are kept out already, with a test ([m2/accounts-and-sessions](accounts-and-sessions.md) AC 16). One line still has a username: the refusal of a request for which the user's role isn't enough.
- **No text that a visitor can choose either** *(proposed, not yet confirmed by the owner)*. Today anyone on the network can write into the log without signing in, with the path of a request, for example. The hub would log the route that it knows (`/api/v1/machines/{machineId}`) with the IDs in it that are valid, and "unknown path" otherwise. Errors of the HTTPS server and of the live channel, which can quote what a client sent, would be logged by their kind.
