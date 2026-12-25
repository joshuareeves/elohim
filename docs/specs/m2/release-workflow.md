# Spec m2/release-workflow

**Status:** Drafting · **Milestone:** M2 · **Depends on:** [m2/hub-image](hub-image.md) · [M2 index](README.md)

A version tag on GitHub builds, signs and publishes a release: the agent's programs, both images, the signed manifest and the compose file. It ends with the first pre-release, from which a hub can be installed and can add machines.

## Decisions

- **Settled before this spec:**
  - The signing key is a secret of GitHub Actions, in the protected `release` environment ([ARCHITECTURE §17](../../ARCHITECTURE.md#17-open-questions), 2026-12-17). Only a small signing job can read it, which runs nothing from this repo ([§15](../../ARCHITECTURE.md#infrastructure)).
  - The workflow runs the full check itself before it builds ([m2/ci](ci.md)).
  - The tag `latest` of the hub's image moves with releases, not with pre-releases. `compose.yaml` is among the release's files with the version and the digest filled in, and the image's line is on the release's page ([m2/hub-image](hub-image.md)).
  - `docs/installing-the-hub.md` keeps its notice "Not released yet" until `v0.1.0` ([m2/first-release](README.md)).
- **One signing key, made by the owner** (decided by the owner, 2026-12-25), on their own PC with `minisign` and a password. Nobody else, the orchestrator included, sees the secret half or the password.
  - **Copies:** the key file and its password are two secrets of the `release` environment on GitHub, which the owner pastes in on the website, and both are in the owner's password manager. The file on the PC is deleted afterwards. The public half goes into `trusted-keys.json`, whose list is empty so far.
  - **If one copy is lost,** nothing breaks: the key is replaced over two releases, as [release.md](../../process/release.md#the-signing-key) says.
  - **If both are lost,** a new key is made. The hub is updated by hand as usual, but agents refuse a release signed with the new key, so each is installed again by hand.
  - **If the key leaks,** it is replaced at once with two releases, one right after the other. An agent that misses the first is installed again by hand. The leaked key alone reaches no machine: agents update only when their hub tells them to, so an attacker would also need the hub or the GitHub account.
  - **No spare key** that releases trust from the start. It would only save installing the agents again after both copies are lost, and would probably be kept in the same place as the first.
- **A tag starts a release, and the owner's click publishes it** (decided by the owner, 2026-12-25):
  1. The orchestrator pushes the tag, with the owner's OK for that version.
  2. The workflow checks that the tag is a valid version and that its commit is on `main`. It runs the full check on Linux and Windows and builds everything. Any failure stops it.
  3. GitHub asks the owner to approve. The run's page shows the version, the commit and that the checks passed.
  4. Only after that does the signing job get the key, and the release is published.
  - **Nothing is public before the approval,** the images included: the build keeps them within the run. So step 2 of [release.md](../../process/release.md#2-build-and-push-the-images), which pushes them right away, changes.
  - **What the click protects against** is mistakes, such as a tag on the wrong commit. It doesn't stop somebody who has taken over the owner's GitHub account ([ARCHITECTURE §17](../../ARCHITECTURE.md#17-open-questions)).
- **Each version number is used once, and a published release is never changed or deleted** (decided by the owner, 2026-12-25). Numbers may be missing from the list, possibly even `v0.1.0`.
  - **A failure before the approval:** nothing is public. If the cause was outside our code, such as a lost connection, the same run is repeated. A real fault is fixed and gets the next number.
  - **A failure after the approval:** the files are first collected in a draft release that only the owner can see. Publishing it is the last step but one, and `latest` moves after that. The failed step is repeated with the same files. An image may be public by then, but nothing points to it yet.
  - **A published release that turns out to be bad:** the next version fixes it, and a warning goes to the top of its page. It isn't deleted, since a hub on that version needs its files to add and update machines. `latest` doesn't move back, since an older hub may refuse the newer database.
  - **The exception** is a release that does harm by being available, for example because it contains a secret. It is deleted, and hubs on it have to be updated before they can add machines again.
  - **GitHub's setting "immutable releases"** enforces this for the files and the tag; the page's text can still be edited. The owner turned it on on 2026-12-25. It mainly protects `compose.yaml`, which the signed manifest doesn't cover.
- **A release knows the address of its files and the agent's image by itself** (decided by the owner, 2026-12-25). "Add host" then works for Linux and Docker without a visit to Settings. Windows still needs the hub's own address, which the hub can't tell from inside its container.
  - **They are defaults of the two settings,** as the redirect servers have one: Settings shows them, another value replaces them, and clearing a field brings the default back. A hub whose admin entered nothing follows the defaults of each new version.
  - **The workflow fills them in at the build,** from the repository it runs in, so that somebody who releases a copy of Elohim gets their own. Builds from source and tests have none, and so never contact GitHub by accident.
  - **The hub contacts GitHub by itself** after its first start and after each update, to fetch its manifest. GitHub sees the public IP address, as it does when Docker fetches the image. Only another address or a firewall stops it. What the hub accepts doesn't change: a manifest signed with a trusted key.
- **Pre-releases are numbered `v0.1.0-alpha.1`, `v0.1.0-beta.1`** (decided by the owner, 2026-12-25). Alpha means that something planned for the version is missing, beta that everything is in and is being tried. Another try gets the next number, such as `alpha.2`.

  | Version | When | What it says |
  |---|---|---|
  | `v0.1.0-alpha.1` | end of this spec | It installs and runs, but has no backups yet. Only for trials. |
  | `v0.1.0-beta.1` | end of `m2/backup-and-upgrade` | Everything for `v0.1.0` is in and gets tried on real machines. |
  | `v0.1.0` | end of `m2/first-release` | The first one to keep running. |

  - **The hyphen makes a version a pre-release:** GitHub marks it as one, its page says at the top that it's for trials only, and `latest` doesn't move. The workflow doesn't care about the word after it.
  - **Everything else is the same as for a release:** the checks, the approval and the signature.
- **No image scanner** (decided by the owner, 2026-12-25). The images hold no operating system, only our program and, for the hub, the public authorities' certificates. What a scanner could find there are the programs' Go packages. `task check` compares those with the lists of known vulnerabilities already, with Go itself and the npm packages, which an image doesn't show. The workflow runs that check before it builds.
  - **The cost would be** one more outside program among those that build a release. Trivy itself was published with malicious code in March 2026 ([advisory](https://github.com/aquasecurity/trivy/security/advisories/GHSA-69fq-xp46-6x23)).
  - **Not covered:** a vulnerability in Go itself that becomes known after a release is only noticed at the next push. `m2/first-release` looks at a weekly run of the check for that.
- **The release's page is ours, not GitHub's automatic notes** (decided by the owner, 2026-12-25). Those are built mainly from pull requests, which we don't use. The workflow puts the page together, in this order:
  1. for a pre-release, a warning: for trials only, and the data may not carry over to the release;
  2. a step that an update needs by hand, only if there is one;
  3. **What's new,** for somebody who runs a hub: strictly what is new, not what is still missing, and no list of commits;
  4. the `image:` line for `compose.yaml`, with version and digest;
  5. links to the pages on installing the hub and updating agents, as they were at that version;
  6. the files, which GitHub lists by itself: `compose.yaml`, the three agent programs, the manifest and its signature.
  - **The text comes from `CHANGELOG.md`,** which has a section for each version. The orchestrator writes it and shows it to the owner when asking for the OK for the tag. If the section is missing, the workflow stops before it builds.
- **The `elohim` CLI isn't released** until it can do something, which is planned with SSH in M6. So far it only prints its version. `release.md`, which calls it released but unsigned, is corrected.

## To decide with the owner

1. The rights that the workflow gets. The Semgrep rules allow none beyond reading the repository, and no secret.
