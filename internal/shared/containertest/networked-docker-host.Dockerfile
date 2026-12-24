# A machine with Docker for integration tests (package containertest) whose
# containers have networks of their own and forwarded ports.
FROM docker:29.10.2-dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c

# As in docker-host.Dockerfile, but with Docker's own network.
#
# Docker would turn IPv6 off for a container whose network has none, and gives
# up since the kernel's settings are read-only here. It goes on where it finds
# no settings for IPv6, as on a machine without it, so of those for networks
# only the ones for IPv4 are left, still read-only.
ENTRYPOINT ["sh", "-c", "mount --bind /proc/sys/net/ipv4 /mnt && mount -t tmpfs none /proc/sys/net && mkdir /proc/sys/net/ipv4 && mount --bind /mnt /proc/sys/net/ipv4 && umount /mnt && mount -o remount,bind,rw cgroup /sys/fs/cgroup && exec dind dockerd \"$@\"", "sh"]
