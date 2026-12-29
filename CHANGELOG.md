# Changelog

What is new in each version of Elohim, for somebody who runs a hub: strictly what is new, not what is still missing, and no list of commits.

The page of each release is made from this file ([release.md](docs/process/release.md)), so its form is fixed:

- **Each version has a section,** the newest first. Its heading has two `#` and then only the version, without the `v` of the tag, such as `0.3.0` or `0.3.0-beta.1`.
- **What is new** stands right below that heading.
- **A step that an update needs by hand** goes at the end of the section, below the heading `### Before you update`. A version that needs none doesn't have that heading.
- **No other line begins with exactly two `#`,** not even in a block of code. The release would stop there.

## 0.1.0-beta.2

Back up the hub and bring it back, also on a new machine, and go back if an update turns out bad.

- **Backing up** is a button under **Settings → Backups**, into a folder on another disk or on a network share. The page shows the line that your `compose.yaml` needs for it. A backup has all settings, users, hosts and the audit log and, if you want, the history for the charts. The master key isn't in it, so keep that safe yourself.
- **Restoring** works there too, with a code from your authenticator app, or with a command if the hub doesn't work or on a new machine. The hub keeps the data from before, so you can go back to it.
- **After a restore,** the Hosts page says which machines need a new token.
- **Going back after an update:** if a new version doesn't work for you, you can return to the one before, with your settings, users and hosts as they were right before the update. The audit log and the charts keep everything.
- **New pages** lead you through backing up, restoring and moving the hub ("Backing up the hub"), updating it and going back ("Updating the hub"), and getting back in after a forgotten password or a lost phone ("Getting back in").

## 0.1.0-alpha.1

The first version of Elohim: see how the servers in your home lab are doing, in one place in your browser.

- **The hub** runs in Docker on a Linux machine and is set up with one `docker compose up -d`.
- **Your machines:** add Linux and Windows machines with a command that the hub makes for you, or an agent in Docker with a `compose.yaml`. You can group them into zones.
- **Their state:** which machines are up, and their processor, memory, disks and network, now and over the last 30 days. Linux machines also show their temperatures.
- **Signing in** takes a password and a code from an app on your phone.
- **Updating agents** from the hub, one machine at a time. Agents only install programs that Elohim's release key has signed.
