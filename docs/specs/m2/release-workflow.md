# Spec m2/release-workflow

**Status:** Done · **Milestone:** M2 · **Depends on:** [m2/hub-image](hub-image.md) · [M2 index](README.md)

A version tag on GitHub builds, signs and publishes a release: the agent's programs, both images, the signed manifest and the compose file. It ends with the first pre-release, from which a hub can be installed and can add machines.

## Decisions

- **Agreed by the owner on 2026-12-25,** with everything below. A push to `main`, the version tag and the approval are each asked for separately.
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
  - **Nothing is published before the approval,** the images included: the build keeps them within the run. Anyone signed in to GitHub can download a run's files there, though, also after a rejection, since the repository is public. The owner accepted that (2026-12-25) rather than approving before the build: they are unsigned, so no hub or agent takes them, and anybody can build the same from the source. So step 2 of [release.md](../../process/release.md#2-build-the-images), which pushes them right away, changes.
  - **What the click protects against** is mistakes, such as a tag on the wrong commit. It doesn't stop somebody who has taken over the owner's GitHub account ([ARCHITECTURE §17](../../ARCHITECTURE.md#17-open-questions)).
- **Each version number is used once, and a published release is never changed or deleted** (decided by the owner, 2026-12-25). Numbers may be missing from the list, possibly even `v0.1.0`.
  - **A failure before the approval:** nothing is public. If the cause was outside our code, such as a lost connection, the same run is repeated. A real fault is fixed and gets the next number.
  - **A failure after the approval:** the files are first collected in a draft release that only the owner can see. Publishing it is the last step but one, and `latest` moves after that. The failed step is repeated with the same files. An image may be public by then, but nothing points to it yet.
  - **A published release that turns out to be bad:** the next version fixes it, and a warning goes to the top of its page. It isn't deleted, since a hub on that version needs its files to add and update machines. `latest` doesn't move back, since an older hub may refuse the newer database.
  - **The exception** is a release that does harm by being available, for example because malicious code or a secret got into it. The owner deletes it at once, together with both images of that version, and the fixed version follows as soon as it's ready (decided by the owner, 2026-12-25).
    - **Until then `latest` leads nowhere,** so a new installation or an update stops with an error, which is better than getting the harmful version. Running hubs keep running, but one on the deleted version can't add or update machines before it has the fix.
    - **The fixed version's page** says at the top what was wrong and what users of the bad one should do. A secret that got out is replaced as well, since deleting doesn't take it back.
  - **GitHub's setting "immutable releases"** enforces this for the files and the tag; the page's text can still be edited. The owner turned it on on 2026-12-25. It mainly protects `compose.yaml`, which the signed manifest doesn't cover.
- **A release knows the address of its files and the agent's image by itself** (decided by the owner, 2026-12-25). "Add host" then works for Linux and Docker without a visit to Settings. Windows still needs the hub's own address, which the hub can't tell from inside its container.
  - **They are defaults of the two settings,** as the redirect servers have one: Settings shows them, another value replaces them, and clearing a field brings the default back. A hub whose admin entered nothing follows the defaults of each new version.
  - **The workflow fills them in at the build,** from the repository it runs in, so that somebody who releases a copy of Elohim gets their own. Builds from source and tests have none, and so never contact GitHub by accident.
  - **The hub contacts GitHub by itself** after its first start and after each update, to fetch its manifest. GitHub sees the public IP address, as it does when Docker fetches the image. Only another address or a firewall stops it. What the hub accepts doesn't change: a manifest signed with a trusted key.
- **Pre-releases are numbered `v0.1.0-alpha.1`, `v0.1.0-beta.1`** (decided by the owner, 2026-12-25). Alpha means that something planned for the version is missing, beta that everything is in and is being tried. Another try gets the next number, such as `alpha.2`.

  | Version | When | What it says |
  |---|---|---|
  | `v0.1.0-alpha.1` | end of this spec | It installs and runs, but has no backups yet. Only for trials. |
  | `v0.1.0-beta.2` (the tag `beta.1` was never published) | end of `m2/backup-and-upgrade` | Everything for `v0.1.0` is in and gets tried on real machines. |
  | `v0.1.0` | end of `m2/first-release` | The first one to keep running. |

  - **The hyphen makes a version a pre-release:** GitHub marks it as one, its page says at the top that it's for trials only, and `latest` doesn't move. The workflow doesn't care about the word after it.
  - **Everything else is the same as for a release:** the checks, the approval and the signature.
- **No image scanner** (decided by the owner, 2026-12-25). The images hold no operating system, only our program and, for the hub, the public authorities' certificates. What a scanner could find there are the programs' Go packages. `task check` compares those with the lists of known vulnerabilities already, with Go itself and the npm packages, which an image doesn't show. The workflow runs that check before it builds.
  - **The cost would be** one more outside program among those that build a release. Trivy itself was published with malicious code in March 2026 ([advisory](https://github.com/aquasecurity/trivy/security/advisories/GHSA-69fq-xp46-6x23)).
  - **Not covered:** a vulnerability in Go itself that becomes known after a release is only noticed at the next push. `m2/first-release` looks at a weekly run of the check for that. *Since [m2/first-release](first-release.md) (2026-12-29)* the check also runs once a week by itself, on `main`, which notices it as long as `main` still has that version of Go.
- **The release's page is ours, not GitHub's automatic notes** (decided by the owner, 2026-12-25). Those are built mainly from pull requests, which we don't use. The workflow puts the page together, in this order:
  1. for a pre-release, a warning: for trials only, and the data may not carry over to the release;
  2. a step that an update needs by hand, only if there is one;
  3. **What's new,** for somebody who runs a hub: strictly what is new, not what is still missing, and no list of commits;
  4. the `image:` line for `compose.yaml`, with version and digest;
  5. links to the pages on installing the hub and updating agents, as they were at that version;
  6. the files, which GitHub lists by itself: `compose.yaml`, the three agent programs, the manifest and its signature.
  - **The text comes from `CHANGELOG.md`,** which has a section for each version. The orchestrator writes it and shows it to the owner when asking for the OK for the tag. If the section is missing, the workflow stops before it builds.
- **The `elohim` CLI isn't released** until it can do something, which is planned with SSH in M6. So far it only prints its version. `release.md`, which calls it released but unsigned, is corrected.
- **Each right is in one job only** (decided by the owner, 2026-12-25). The rule of [m2/ci](ci.md) AC 5, by which a workflow may only read the repository and uses no secret, gets an exception for the release workflow and stays as it is for every other.

  | Job | May do | Runs our code |
  |---|---|---|
  | Check, build, and check the signature | only read | yes, with other people's packages |
  | Sign, after the approval | read the signing key, nothing else | no, only `minisign` |
  | Publish | create the release, upload the images | only a short script without outside packages |

  - **The publish job could also change `main`,** since GitHub has no separate right for releases. The owner accepted that (2026-12-25): the job runs very little, and only after the approval.
  - **The owner sets up on GitHub, once:** the `release` environment with the owner as approver, for version tags only, without a way around it for administrators, and with the two secrets; a rule that version tags can't be moved or deleted, since immutable releases only protect them once published; and that the two image packages are public, after their first upload. GitHub makes new packages private, so the first run stops there, before the release appears, and is then continued.
- **A known limit of signing:** the signature covers whatever the build job made. A malicious Go or npm package that runs during the build could change the programs before they are hashed. What stands against that are fixed versions with hashes, the 3 days before a new version is taken, and the lists of known vulnerabilities, not the signature. The owner accepted this risk (2026-12-25).
- **Proposed by the orchestrator and agreed with the whole spec:**
  - **Trying the workflow before the first tag:** while this is built, the check and build jobs also run for pushes to the branch `m2/release-workflow`, as often as needed. They sign and publish nothing. That trigger goes before the merge, and the branch is deleted at the end. Signing and publishing are first tried for real by `v0.1.0-alpha.1`. If something there needs a fix, the next number is `alpha.2`.
  - **The first pre-release is tried in containers on the development machine,** not on real machines, which are for `m2/first-release`.
- **Tasks,** in sequence, since they share `release.md`: **a** the hub's built-in addresses (AC 11); **b** the change list, the release's page and the files of a release, made by commands that also run here (ACs 3, 8, 9); **c** the workflow and its rights (ACs 1, 2, 4 to 7, 10); **d** the owner's key and the docs (ACs 12, 13); **e** the first pre-release, by the orchestrator and the owner (AC 14).
- **Settled before building task a (AC 11)** *(pre-build question pass, 2026-12-25)*:
  - **Stored is only what an admin entered.** Nothing entered, or a value equal to the default, is stored as no value, as for the redirect servers, so that the hub follows the default of a later version, also after another setting was saved.
  - **An entered value that a later version has as its default** stays stored when another setting is saved, until it's cleared or entered again *(ruled after building)*.
  - **Clearing always clears what is stored,** also when the entered value has become the new version's default. The audit entry and the signal to the fetcher come only when the value in effect changes.
  - **The API and the audit log** show the value in effect, as for the redirect servers: the default is the "old" value when it's replaced and the "new" one when it's brought back. A new version's other default isn't audited, since no admin did it. The API doesn't say whether a value is the default. Without a default, a setting without a value looks as it does today.
  - **A stored URL that the rules refuse** counts as nothing entered, so the default applies. It stays stored until the setting is changed or cleared. That is audited with the refused text as the old value, even if the value in effect stays the same.
  - **Two complete addresses are linked in,** into the package of the settings, not into the agent. The workflow makes them: the URL from the repository's name, the image from the owner's name in lower case.
  - **What a build may have:** both addresses, or neither, which leaves the settings without a default as today. With only one, or one that the rules refuse, the hub doesn't start and names it. A build without a version never has defaults and contacts nobody. The workflow starts the built hub once before the approval, since a published release can't be corrected (task c).
  - **`release.md`'s command for the hub** gets both addresses from variables, as it gets the version. The tests that run it leave them empty, or give a server of their own.
  - **The guide's "last two lines" of the log** are no longer the last ones, since the hub now fetches its manifest at the start. The guide says which two lines to look for instead.
  - **Settings has no button and no mark for the default.** The hints of both fields say that an empty field means the address that this version comes with, if it has one. That is true in every build.
  - **Tests give the hub its defaults as parameters,** with a server on the machine itself. One test builds the real program with the flags from `release.md` and reads both addresses from the running hub, since Go doesn't report a misspelled name in a flag.
  - **The guide says that the hub contacts GitHub by itself** (task d): it fetches its release's manifest there, and GitHub sees the public IP address.
- **Settled before building tasks b and c (ACs 1 to 10)** *(pre-build question pass, 2026-12-25)*:
  - **The commands become scripts in `tools/`** for building and for publishing. release.md names them, and the tests run them with a registry of their own. `elohim-release`, in Go, gets commands for the checks of AC 1, the release's page, `compose.yaml` and checking the signature. All of it runs before the publish job, which only gets finished files.
  - **The images stay in the run as OCI archives** and are uploaded with Skopeo, which GitHub's machine has, with their digests unchanged. A test shows that with a registry of its own, for both platforms. If the build's Docker can't write such archives, the build stops and says so.
  - **`check.yml` is reused,** so that there is one definition of the check. The Semgrep rules allow `workflow_call` and exactly that one local path. For a tag, `api/proto` is compared with the tag's own commit, as for a push to `main`. Whether the commit is on `main` is checked with GitHub's `main`.
  - **The build is a job of its own** beside the check, with the tools from `tools/install.sh`. It starts the built hub once and reads its two addresses.
  - **The signature is checked by a small job between signing and publishing,** which may only read: `elohim-release` uses the hub's own code for it and also compares the version. It belongs to the first row of the table of rights.
  - **`minisign` 0.12,** the version that the fixture was made with. From 2.0 on, a new key is of another kind unless asked for otherwise, and Elohim accepts only Ed25519. Its download and SHA-256 stand in `release.yml` itself: the signing job has no checkout and takes nothing but the manifest from the build. release.md lists it among the things that nothing reports a new version of.
  - **The key never reaches the disk:** `minisign` reads it from a pipe (tried with 0.12 and a throwaway key, 2026-12-25). The password comes through standard input. Only the signing step gets the two secrets, `MINISIGN_SECRET_KEY` and `MINISIGN_PASSWORD`, after `minisign` was downloaded and checked. The job hands on nothing but the signature.
  - **Publishing goes in this order:** upload the images, fetch both without an account for all platforms, delete a leftover draft of the same tag, make a new one with all files, publish, move `latest`.
    - **Before the first upload,** the three programs and both images are compared with the signed manifest *(added after building)*. The signing job sees only the manifest, so nothing else ties what is published to what was signed.
    - **Repeated after publishing,** the job compares the release's files with the run's. The same ones: it goes on with `latest`. Others: it refuses.
    - **An image tag that is already in the registry with another digest** stops the job. The next number is taken. So "Re-run all jobs", which builds again, can't replace an image that was public. Only a clear "not found" counts as free.
      - *Ruled while building (2026-12-25):* for a package that doesn't exist yet, GitHub's registry says "denied" instead, so the very first release would never get through. "Denied" or "name unknown" therefore counts as free too, but only if GitHub's packages API also answers 404, for a user and for an organization of the owner's name. Any other answer stops the job. An image that is really there can't be replaced this way: whoever is denied reading it can't write it either. Whether GitHub answers like that to the workflow's token shows with the first pre-release.
    - **If the script itself is wrong,** repeating doesn't help, since the tag has the same script. The next number is taken, and the owner deletes the draft.
    - **`latest` and GitHub's mark for the newest release** move only if the version is higher than the newest one so far. Two runs never publish at the same time.
  - **A rejected or forgotten approval** counts as a failure before the approval. GitHub ends a run that waits longer than 30 days. The run's files are kept for 35 days. A job can only be repeated within 30 days of the run's start, so after an approval close to that limit, a failure while publishing costs the number.
  - **The rules for rights:** the general Semgrep rules leave out exactly `release.yml`, which gets rules and test cases of its own: which job has which right, secret and environment, and a version tag as the only trigger. That last rule comes when the trial branch's trigger goes.
  - **Text from a tag or the change list** never gets into a command: no `${{ }}` in a `run:`, the tag from an environment variable and checked first, the page's text only as a file.
  - **`CHANGELOG.md`** has a heading `## <version>` without the `v`, and below it an optional part `### Before you update`. That part is the last one of its section *(ruled after building)*; the page puts it first. A section that is missing, empty or there twice is an error. The page's `image:` line is copied from the finished `compose.yaml`, with its spaces.
  - **On the trial branch,** a temporary line uses a made-up version and change list, and leaves out the checks of AC 1, which have tests of their own.
  - **An old version can't be patched from a branch of its own** for now, since AC 1 wants the commit on `main`. ARCHITECTURE §15 gets a note.
  - **Whether new image packages start out private** isn't clear: GitHub's pages contradict each other. AC 6 works either way.

## Acceptance criteria

### Starting a release

1. Pushing a version tag starts the release workflow, and nothing else does. It stops before it builds anything, with a message that says why, if the tag isn't a valid version, its commit isn't on `main`, `CHANGELOG.md` has no text for the version, or `trusted-keys.json` lists no key.
2. The workflow runs the whole check on Linux and on Windows for the tag's commit, as [m2/ci](ci.md) does for a push. If either is red, nothing is offered for approval.
3. It builds the agent's programs, both images for `linux/amd64` and `linux/arm64`, the manifest and `compose.yaml`. Until the approval, nothing of this is published: it's only among the run's files. What is published later are these same files and images, not built again.
4. Before the owner approves, the run's page shows the version, the commit and the text of the release's page.

### Signing and publishing

5. The signing job gets the key only after the owner's approval. It has no other right, checks out nothing from the repository, and runs only a `minisign` of a fixed version, checked against its SHA-256. The key and its password appear in no log and no file of the run. The signature is checked against `trusted-keys.json` before anything is published.
6. The publish job uploads the images as `v<version>`, checks that they can be fetched without an account and have the digests of the manifest, collects the files in a draft, and then publishes the release. If the images aren't public yet, it stops and says what to do. Repeating the job after any failure ends in the same release with the same files, and a version that is published already with other files is refused.
7. For a version without a hyphen, `latest` moves to the hub's new image once the release is published, and GitHub shows the release as the newest. A version with a hyphen is marked as a pre-release and moves neither.
8. The release's page has, in this order: for a pre-release the warning, the step by hand if there is one, what's new from `CHANGELOG.md`, the `image:` line with version and digest, and links to the user pages as they were at that version. The files are `compose.yaml`, the three agent programs, the manifest and its signature, and nothing else of ours.
9. The published `compose.yaml` is `deploy/compose.yaml` with the owner, the version and the digest filled in, and no placeholder left. The tests that start a hub with it use the same step to fill it in as the workflow.
10. Each job has only the rights of the table above. `task check` fails if any other workflow, or another job of this one, gets a right to write, a secret or the `release` environment, with a test case for each. The publish job runs only our script and what GitHub's machine brings along, with no Go or npm packages.

### The hub

11. A release build has the address of its release files and the agent's image as defaults, from the repository that built it. Settings shows them, another value replaces them, and clearing a field brings the default back. A hub on which nobody entered anything verifies its manifest by itself, and then makes an install command for Linux and a `compose.yaml` for Docker. A build from source has no defaults and contacts nobody.

### The key and the docs

12. `trusted-keys.json` has the public half of the owner's key. The steps to make the key, store it, check that the stored copy works and delete the file are in [release.md](../../process/release.md), and the owner has followed them.
13. The docs are current: release.md says how a release is cut now, what to do after a failure and with a bad release, how the key is replaced when it's lost or leaks, and which settings GitHub needs. [Installing the hub](../../installing-the-hub.md) no longer has the step that enters the two addresses. [ARCHITECTURE](../../ARCHITECTURE.md) describes the workflow as it is, no longer as planned.

### The first pre-release

14. `v0.1.0-alpha.1`, or the next number, is published with the owner's OK. Checked from outside, without an account: the signature is valid for the public key, the programs have the manifest's hashes, and both images can be fetched for both platforms. A hub started in a container with the published `compose.yaml` shows its release as verified without any setting, and an agent in a container is added to it.

## Out of scope

- Installing on real machines, and the notice "Not released yet" on the user page (`m2/first-release`).
- Backups and the way back to an older version (`m2/backup-and-upgrade`).
- The hub telling that a newer release exists, and updating itself (`m2/hub-update`).
- Checking the signature of `compose.yaml` or of the hub's image when a user installs or updates the hub by hand. Immutable releases and the digest protect those.
- A weekly run of the check (`m2/first-release`), and releasing the `elohim` CLI (M6).
