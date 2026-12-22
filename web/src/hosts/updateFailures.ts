import type { components } from "../api/openapi.gen";

type UpdateFailureReason = components["schemas"]["UpdateFailureReason"];

const ReinstallAgent = "Install the agent again, with a new token from Settings.";
const AgentLogHasDetails = "The agent's log has the details.";

/**
 * Why an update failed and what to do about it, for every reason the API has.
 * In step with the table in docs/updating-agents.md.
 */
export const UpdateFailureTexts: Record<UpdateFailureReason, string> = {
  unsupported: `The agent is too old to be updated from here. ${ReinstallAgent}`,
  notDelivered: "The connection to the agent was lost while the hub asked. Try again.",
  manifestTooLarge:
    "The release's manifest doesn't fit into a message to the agent. That is a fault of the release, so trying again won't help.",
  interrupted:
    "The agent was restarted before it was done, or another version was installed meanwhile. Try again.",
  timeout: "The agent wasn't back on the new version after 10 minutes.",
  other: `The agent gave a reason that Elohim doesn't know. ${AgentLogHasDetails}`,
  alreadyUpdating: "The agent was still working on another update. Try again in a few minutes.",
  packagingUnsupported: `The agent was installed in a way that it can't update itself. ${ReinstallAgent}`,
  signatureInvalid: `The agent doesn't trust the key that the release is signed with. ${ReinstallAgent}`,
  manifestInvalid: `The agent can't read the release's manifest. ${ReinstallAgent}`,
  noMatchingArtifact:
    "The release has no agent for this host's operating system, processor and kind of installation.",
  releaseFilesUrlMissing:
    "Elohim's setting for the address of the release files is empty. Set it, then try again.",
  agentImageRepositoryMissing:
    "Elohim's setting for the address of the agent's image is empty. Set it, then try again.",
  releaseFilesUrlInvalid:
    "The agent refused the address in Elohim's setting for the release files. Correct it, then try again.",
  agentImageRepositoryInvalid:
    "The agent refused the address in Elohim's setting for the agent's image. Correct it, then try again.",
  timeLimit: "The download took longer than 5 minutes. Try again when the connection is better.",
  agentStopped: "The agent was stopped during the download. Try again.",
  internalError: `Something failed in the agent. ${AgentLogHasDetails}`,
  hashMismatch:
    "What was downloaded isn't what the release names, so nothing was installed. Find out what is at the address of the release files or, for an agent in Docker, of the agent's image.",
  notRestartable:
    "The agent was started by hand and not as a service, so nothing would start it again. Start the service instead.",
  downloadFailed:
    "The host couldn't download the new version. Check that it reaches the address in Elohim's setting for the release files, then try again.",
  redirectRefused:
    "The release files address sent the agent on to a server that Elohim doesn't allow, or to one without HTTPS. The agent's log names the server. If it's the right one and uses HTTPS, add it to Redirect servers in Settings → Agent distribution, then try again.",
  downloadTooLarge:
    "What was downloaded is larger than an agent can be, so nothing was installed. Find out what is at the address of the release files.",
  fileWriteFailed:
    "The new version couldn't be written to the disk. Look for a full disk or, on Windows, for security software that blocks the file, then try again.",
  swapFailed:
    "The new version couldn't be put in place. Look for a full disk or, on Windows, for security software that blocks the file, then try again.",
  oldProgramNotRemoved:
    "A program that an earlier update left behind couldn't be deleted. Restart the agent's service or the host, then try again.",
  dockerUnreachable:
    "The agent got no answer from Docker. Check that Docker works on the host, then try again.",
  dockerUnsupported: "Docker on this host is older than 20.10. Update Docker, then try again.",
  ownContainerNotFound:
    'The agent couldn\'t tell which container is its own. Check that its compose.yaml still has pid: "host" and network_mode: "host", run docker compose up -d, then try again.',
  notOnHostNetwork:
    "The agent's container isn't on the host's network. Check that its compose.yaml still has network_mode: \"host\", run docker compose up -d, then try again.",
  pullFailed:
    "Docker couldn't download the agent's image. Check that the host reaches the address in Elohim's setting for it and that its disk isn't full, then try again.",
  helperFailed: `The container that replaces the agent's own didn't work. ${AgentLogHasDetails}`,
  containerCreateFailed: `The agent's new container couldn't be created. ${AgentLogHasDetails}`,
  containerStartFailed: `The agent's new container couldn't be started. ${AgentLogHasDetails}`,
};

/**
 * The text for a reason from the API; undefined where the hub gives none. One
 * that this page doesn't know, from a newer hub, reads as "other".
 */
export function updateFailureText(reason: unknown): string | undefined {
  if (typeof reason !== "string") return undefined;
  return Object.hasOwn(UpdateFailureTexts, reason)
    ? UpdateFailureTexts[reason as UpdateFailureReason]
    : UpdateFailureTexts.other;
}
