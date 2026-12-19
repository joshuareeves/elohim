# A Debian host for integration tests (package containertest): systemd, both
# programs the Linux installer can download with, and the shells it can be
# pasted into. Debian moves; the packages are the release's current ones.
FROM debian:trixie-slim@sha256:353279db7fe205451ab3aaf24621c31ce51c344b72fc8a1e9e8003dc03833747

RUN apt-get --option Acquire::Retries=3 update \
 && apt-get --option Acquire::Retries=3 install --yes --no-install-recommends \
      systemd ca-certificates curl wget zsh ksh93u+m \
 && rm -rf /var/lib/apt/lists/*

# Debian's timers (apt's daily update, say) could change a machine under a test.
RUN systemctl mask timers.target

# Starts systemd (StartDebianHost says with which privileges). Docker mounts
# the container's own cgroups read-only, and systemd needs to write them.
# Making the mount writable takes CAP_SYS_ADMIN, which systemd and all it
# starts then run without, as under Podman.
CMD ["sh", "-c", "mount -o remount,bind,rw /sys/fs/cgroup && exec setpriv --bounding-set -sys_admin /lib/systemd/systemd"]
