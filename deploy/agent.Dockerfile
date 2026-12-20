# The agent's container image. The build context is the folder with the
# release's binaries (docs/process/release.md, step 2). They are copied, not
# compiled here, so the image holds the very files whose hashes the release
# manifest lists.

# The empty state folder, to copy: an image from scratch has no mkdir.
FROM scratch AS folders
WORKDIR /lib/elohim-agent

FROM scratch
ARG TARGETARCH
COPY --chmod=0755 elohim-agent-linux-$TARGETARCH /elohim-agent
# A new named volume takes over the mode of the folder it's mounted on. Copied
# with its parent, because older versions of Docker's builder don't set the mode
# of the copied folder itself, only of what's in it.
COPY --from=folders --chmod=0700 /lib /var/lib
ENV ELOHIM_AGENT_STATE_DIR=/var/lib/elohim-agent
# How the agent updates itself: as a container, not as a program file.
ENV ELOHIM_AGENT_PACKAGING=container
# What docs/removing-the-agent.md finds the images by that updates leave. Every
# release has the same: never change it.
LABEL elohim.component=agent
ENTRYPOINT ["/elohim-agent"]
CMD ["run"]
