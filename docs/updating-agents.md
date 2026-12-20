# Updating agents

An agent is updated when you ask Elohim for it, one machine at a time. It never updates itself. There is no button for it yet, so this page uses Elohim's API.

The target is always the version that Elohim itself runs: update Elohim first, then its agents. Agents that are behind go on working until you get to them.

**Try a new version on one machine first.** There is no automatic way back: a new version that doesn't start, or doesn't reach Elohim, leaves the agent down until you [install it again](#if-the-agent-doesnt-come-back). Only the agent is affected, never the other programs on the machine.

## Update a machine

Run these on the machine that Elohim runs on, where `http://127.0.0.1:8080` is its address unless you changed that.

1. List the machines and find the one to update:

   ```sh
   curl http://127.0.0.1:8080/api/v1/machines
   ```

   An agent that can be updated has `"update":{"state":"available"}` in it, with the version it would get. That can also be an older version than the agent's, after you went back to an earlier Elohim.

2. Ask for the update, with the machine's `id` in place of `<id>`:

   ```sh
   curl --request POST http://127.0.0.1:8080/api/v1/machines/<id>/update
   ```

   It prints nothing if Elohim took the request, and otherwise why not: the machine has to be up, for example.

3. List the machines again. The state is `updating`, usually for less than two minutes. Then `update` is gone and `version` is the new one, or the state is `failed` with a `failureReason`.

The agent downloads the new version from the same place as the first install did, so the machine has to go on reaching that address. It checks that the file is the one that Elohim's signed release names, and only then puts it in place and restarts. If anything goes wrong before that, the old agent simply goes on.

## If it fails

The agent's own log has the details, see below for [Linux](#linux) and [Windows](#windows). After a failure you can ask again at any time.

| `failureReason` | What to do |
|---|---|
| `downloadFailed` | The machine couldn't get the file. Check that it reaches the address in Elohim's setting for the release files, then ask again. |
| `redirectRefused` | The release files address sent the agent on to a server that Elohim doesn't allow, or to one without HTTPS. The agent's log names the server, and nothing was sent to it. If it's the right one, [allow it](#if-you-have-a-download-server-of-your-own) and ask again. If you don't know it, find out why the release files address leads there. |
| `timeLimit` | The download took longer than 5 minutes. Ask again when the connection is better. |
| `hashMismatch`, `downloadTooLarge` | The file isn't the one of the release. Nothing was installed. Find out what is at the release files address. |
| `fileWriteFailed`, `swapFailed` | The new file couldn't be written or put in place. Look for a full disk or, on Windows, for security software that blocks the file. |
| `oldProgramNotRemoved` | Windows only: `elohim-agent.exe.old`, from an earlier update, couldn't be deleted. Restart the service or the machine, then ask again. |
| `notRestartable` | The agent was started by hand, not by systemd or as a Windows service, so nothing would start it again. Start the service instead. |
| `agentStopped` | The agent was stopped during the download. Ask again once it's up. |
| `signatureInvalid` | The agent doesn't trust the key that the release is signed with. [Install the agent again](#if-the-agent-doesnt-come-back). |
| `notDelivered` | The connection to the agent was lost while Elohim asked. Ask again. |
| `interrupted` | The agent was restarted before it was done, or you installed another version meanwhile. Ask again. |
| `timeout` | The agent wasn't back on the new version after 10 minutes. If the machine is down in Elohim, see the next section. |

The API's description, `api/openapi.yaml`, has the other reasons.

## If you have a download server of your own

A download may be redirected only to the server of the release files address itself, or to one on Elohim's list `releaseRedirectServers`. At first that list has only `release-assets.githubusercontent.com`, where GitHub keeps its files. So there is nothing to do for GitHub, or if your server hands out the files itself.

If your server redirects to another one, put that one on the list. This replaces the whole list, so name every server that you need, at most 10, each with its port unless that's 443:

```sh
curl --request PATCH --header 'Content-Type: application/json' \
  --data '{"releaseRedirectServers": ["files.example.com:8443"]}' \
  http://127.0.0.1:8080/api/v1/settings
```

With `[]` no other server is allowed, and `null` brings the first list back. Redirects to anything but HTTPS are always refused. The list doesn't apply to agents in Docker, whose image Docker fetches itself.

## If the agent doesn't come back

Get a new token for the machine in Elohim and paste the new bundle on the machine, as for the first install. It installs the version that Elohim runs, over whatever is there.

If that version is the problem, go back to the previous version of Elohim first. Its bundles install the agent of that version, and the agents that you updated already can be updated back to it in the same way as above.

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
