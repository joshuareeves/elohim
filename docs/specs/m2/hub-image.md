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
