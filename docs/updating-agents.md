# Updating agents

An agent is updated when you ask Elohim for it, one machine at a time. It never updates itself. Open the machine's page under **Hosts** and press **Update agent**.

The target is always the version that Elohim itself runs: [update Elohim](installing-the-hub.md#change-to-another-version) first, then its agents. Agents that are behind go on working until you get to them.

**Try a new version on one machine first.** There is no automatic way back: a new version that doesn't work, or doesn't reach Elohim, leaves the agent down until you [bring it back](#if-the-agent-doesnt-come-back). Only the agent is affected, never the other programs on the machine.

## Update a machine

1. Open the machine's page. "Update available" stands beside its name if Elohim has another version for its agent. That can also be an older version than the agent's, after you went back to an earlier Elohim.
2. Press **Update agent**. Elohim names both versions and asks before it starts.
3. "Updating to" and the version stand beside the name while it goes on, usually for less than two minutes. Then the page shows the agent's new version, or says why the update failed, with **Retry**.

If the button is disabled, point at it or move to it with Tab: it says why. The machine has to be up, for example.

The agent downloads the new version from the same place as the first install did, so the machine has to go on reaching that address. It checks that what it got is what Elohim's signed release names, and only then puts it in place and restarts. If anything goes wrong before that, the old agent simply goes on. For an agent in Docker, Docker downloads the new version, as an image, and the agent's container is replaced.

## If it fails

The machine's page says what went wrong and what to do, and **Retry** there asks again. This table has more about it, by a few words of what the page says. The agent's own log has the details, see below for [Linux](#linux), [Windows](#windows) and [Docker](#docker). After a failure you can ask again at any time.

| What the page says | What to do |
|---|---|
| "couldn't download the new version" | The machine couldn't get the file. Check that it reaches the address in Elohim's setting for the release files, then ask again. |
| "a server that Elohim doesn't allow" | The release files address sent the agent on to a server that Elohim doesn't allow, or to one without HTTPS. The agent's log names the server, and nothing was sent to it. If it's the right one, [allow it](#if-you-have-a-download-server-of-your-own) and ask again. If you don't know it, find out why the release files address leads there. |
| "took longer than 5 minutes" | The download took longer than 5 minutes. Ask again when the connection is better. |
| "isn't what the release names", "larger than an agent can be" | What was downloaded isn't what the release names. Nothing was installed. Find out what is at the release files address or, for an agent in Docker, at the address of the agent's image. |
| "couldn't be written to the disk", "couldn't be put in place" | The new file couldn't be written or put in place. Look for a full disk or, on Windows, for security software that blocks the file. |
| "an earlier update left behind" | Windows only: `elohim-agent.exe.old`, from an earlier update, couldn't be deleted. Restart the service or the machine, then ask again. |
| "started by hand and not as a service" | The agent was started by hand, not by systemd or as a Windows service, so nothing would start it again. Start the service instead. |
| "stopped during the download" | The agent was stopped during the download. Ask again once it's up. |
| "no answer from Docker" | Docker only: the agent got no answer from Docker. Check that Docker works, for example with `docker ps`, then ask again. |
| "older than 20.10" | Docker only: Docker is older than 20.10. Update Docker, then ask again. |
| "couldn't tell which container is its own", "isn't on the host's network" | Docker only: the agent's container isn't set up as Elohim wrote it. Check that `compose.yaml` still has `pid: "host"` and `network_mode: "host"`, run `docker compose up -d`, then ask again. |
| "the address of the agent's image is empty" | Docker only: Elohim's setting for the address of the agent's image is empty. Set it, then ask again. |
| "couldn't download the agent's image" | Docker only: Docker couldn't download the image. Check that the machine reaches the address in Elohim's setting for the agent's image and that its disk isn't full, then ask again. |
| "replaces the agent's own didn't work", "new container couldn't be created", "new container couldn't be started" | Docker only: the agent's container couldn't be replaced. The agent's log has Docker's reason. Once you have dealt with it, ask again. |
| "doesn't trust the key" | The agent doesn't trust the key that the release is signed with. [Install the agent again](#if-the-agent-doesnt-come-back). |
| "connection to the agent was lost" | The connection to the agent was lost while Elohim asked. Ask again. |
| "restarted before it was done" | The agent was restarted before it was done, or you installed another version meanwhile. Ask again. |
| "wasn't back on the new version" | The agent wasn't back on the new version after 10 minutes. If the machine is down in Elohim, see the next section. |

For a reason that isn't in the table, do what the page says.

## If you have a download server of your own

This is about the release files, not about the image of an agent in Docker: Docker fetches that itself and follows redirects by its own rules, so this list doesn't apply to it. If the image comes from a server of your own, whoever takes over that server could make Docker open addresses in your network, as with any other image, but can't get another image installed: the agent takes only the one that Elohim's signed release names.

Enter the address of the download server for the release's files in **Release files URL**, under **Settings → Agent distribution**; to get back to the address that your version of Elohim comes with, empty the field and press **Save**.

A download may be redirected only to the server of the release files address itself, or to one on the list **Redirect servers** in Elohim, under **Settings → Agent distribution**. At first that list has only `release-assets.githubusercontent.com`, where GitHub keeps its files. So there is nothing to do for GitHub, or if your server hands out the files itself.

If your server redirects to another one, put that one on the list: write it on a line of its own in **Redirect servers**, with its port unless that's 443, such as `files.example.com:8443`, and press **Save**. The list can have at most 10. Add only servers that you know, since Elohim and your machines connect to them.

If you empty the field and save it, no other server is allowed. **Use the default** under the field fills in the first list again, for you to save. Redirects to anything but HTTPS are always refused.

The commands that install an agent on Linux and Windows follow the same rule, with the list as it was when Elohim made the command. If one of them refuses a redirect, it names the server: put that one on the list if it's right, and get a new command. Even for a server on the list, they refuse a redirect that writes it with capital letters, with `:443` or with a user name.

## If the agent doesn't come back

In Elohim, use **Issue new token** in the host's Settings and paste the new bundle on the machine, as for the first install. It installs the version that Elohim runs, over whatever is there. For an agent in Docker, save the new bundle over its `compose.yaml` and run [these two commands](#if-an-update-fails); with the old `compose.yaml`, they bring back the version that you installed first. On TrueNAS, edit the custom app instead, put the new bundle in place of its configuration, and save it.

If that version is the problem, [go back to the previous version of Elohim](installing-the-hub.md#change-to-another-version) first. Its bundles install the agent of that version, and the agents that you updated already can be updated back to it in the same way as above.

## Linux

- **The update looks like a failure in the journal.** The agent ends with exit code 10 so that systemd starts the new version, which it does after 5 seconds. Just before that the agent logs that it is restarting for an update. To see it:

  ```sh
  journalctl --unit elohim-agent.service
  ```

- **If the machine loses power** during the download, a file `elohim-agent.new.update` can stay in `/usr/local/bin`. The next update deletes it, and so does [removing the agent](removing-the-agent.md#linux).
- **An old bundle brings its old version back.** Pasting again the bundle that you last installed the agent with puts that version in place of the updated one. The agent then works as before, and Elohim offers the update again.

## Windows

- **The update looks like a failure in the System log.** The agent ends with exit code 10 so that Windows starts the new version, after 5 seconds. Windows counts that as a failure of the service: from the third one within a day on, it waits 60 seconds. Just before it ends, the agent writes to the Application log that it is restarting for an update. To see it, in Windows PowerShell:

  ```powershell
  Get-WinEvent -FilterHashtable @{ LogName = 'Application'; ProviderName = 'elohim-agent' } -MaxEvents 20
  ```

- **The old program stays for a moment** as `elohim-agent.exe.old`, because Windows doesn't delete a program that runs. The new version deletes it when it starts.
- **If the machine loses power at the moment of the swap,** the agent can stay down. Windows can't exchange a running program in one step, so for about a thousandth of a second there is no `elohim-agent.exe`. If that happens, [install the agent again](#if-the-agent-doesnt-come-back).
- **Security software can block a new version,** such as Microsoft Defender or Smart App Control, since the agent isn't signed for Windows yet. Then the agent stays down after the update. Allow the program, and start the service `elohim-agent` or install the agent again.
- **An old bundle brings its old version back,** as on Linux.

## Docker

When you ask Elohim to update an agent that runs in Docker, the agent has Docker download the new version, and a small helper container replaces the agent's container with one of the new version. Its settings, its name and its key stay the same. Your other containers aren't touched. The machine is shown as down for a few seconds while the new version starts.

You need Docker 20.10 or later, and the machine has to reach the place that your agent's image came from when you installed it.

### Elohim doesn't change your `compose.yaml`

The file goes on naming the version that you installed first. So **running `docker compose up -d` in its folder puts the agent back on that old version.** That does no harm: the agent keeps working, Elohim shows that an update is available, and you can update it again.

**On TrueNAS this happens every time the app starts.** TrueNAS makes the container anew from the app's settings then, so stopping and starting the app, or restarting TrueNAS, puts the agent back on the version you installed first. Update it again in Elohim afterwards.

### If an update fails

Elohim shows [the reason](#if-it-fails), and the details are in the agent's log: run `docker compose logs` in the folder with `compose.yaml`.

- **If the new version can't be downloaded, or Docker can't start it,** the old agent goes on, or is started again. Once you have dealt with the reason, ask for the update again.
- **If the new version starts and then crashes, or never connects to Elohim,** nothing brings the old one back by itself.
- **If the machine or Docker stops in the middle of an update,** there may be no agent running afterwards.

In both of the last cases, run this in the folder with `compose.yaml`. It brings back the version that you installed first, and keeps the agent's key:

```sh
docker compose down
docker compose up -d
```

Run both: after an interrupted update, the second one alone may tidy up without starting the agent. On TrueNAS, stop and start the app instead.

An interrupted update can also leave a stopped container behind, named `elohim-agent-update` or ending in `-replaced`. The next update removes it.

### What stays on the disk

The image of the replaced version is removed. The image of a version that couldn't start stays, in case you try again. [Removing the agent](removing-the-agent.md#docker) removes that too.

Don't run `docker compose down` while an update is running. If it happened, see [Removing the agent](removing-the-agent.md#docker).
