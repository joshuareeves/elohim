# The hub's container image. The build context is the folder with the hub's
# programs (docs/process/release.md). They are copied, not compiled here, and
# the image has nothing else to run: no shell, and nothing to keep up to date
# but the program and the certificates.

# Only for the public authorities' certificates, with which the hub checks the
# server that it fetches releases from. They are the same for every platform,
# so the image of the machine that builds does.
FROM --platform=$BUILDPLATFORM buildpack-deps:trixie-curl@sha256:0ef1f7985094f84de459839374fcab108f9d03dd4b324b68bdc6daf7a7905f4c AS certificates

# The empty folders, to copy: an image from scratch has no mkdir.
FROM scratch AS folders
WORKDIR /lib/elohim-hub
WORKDIR /lib/elohim-hub-key

FROM scratch
ARG TARGETARCH
COPY --from=certificates /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --chmod=0755 elohim-hub-linux-$TARGETARCH /usr/local/bin/elohim-hub
# A new named volume takes over the owner and the mode of the folder it's
# mounted on. Copied with their parent, as in agent.Dockerfile. They aren't
# declared as volumes: Docker would make one without a name for a missing line
# in the compose file, and the next update would lose what is in it.
COPY --from=folders --chown=10443:10443 --chmod=0700 /lib /var/lib
# The hub refuses to start in its container unless what it stores outlives it.
ENV ELOHIM_PACKAGING=container
ENV ELOHIM_DATA_DIR=/var/lib/elohim-hub
ENV ELOHIM_MASTER_KEY_FILE=/var/lib/elohim-hub-key/master.key
ENV ELOHIM_LISTEN=:443
# Where the hub looks for its backups, if the compose file mounts something at the
# folder above. The image has neither of the two.
ENV ELOHIM_BACKUP_DIR=/var/lib/elohim-hub-backup/backups
# Every release has the same label, two folders and user, which users' compose
# files and folders depend on: never change them.
LABEL elohim.component=hub
USER 10443:10443
ENTRYPOINT ["/usr/local/bin/elohim-hub"]
