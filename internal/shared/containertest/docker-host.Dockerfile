# A machine with Docker for integration tests (package containertest): its own
# daemon, with the docker command and Compose.
FROM docker:29.10.2-dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c

# The hub's tests upload images with skopeo, as the release workflow does. The
# others are what else that workflow's steps use, for the tests that run them, with
# GNU's tools as on GitHub's machine.
RUN apk add --no-cache bash coreutils github-cli grep jq minisign skopeo tar

# Docker mounts the container's own cgroups read-only, and a daemon needs to
# write them. The image's script dind then makes / a shared mount, as systemd
# does on a real machine, and prepares the cgroups. The daemon gets no network
# of its own for containers, which would take writing the kernel's settings:
# they can only use the machine's. Arguments of the container are more options
# of the daemon.
ENTRYPOINT ["sh", "-c", "mount -o remount,bind,rw cgroup /sys/fs/cgroup && exec dind dockerd --bridge=none --iptables=false --ip6tables=false --ip-forward=false \"$@\"", "sh"]
