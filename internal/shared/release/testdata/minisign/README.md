# minisign fixture

A manifest signed with the real `minisign` tool, so the tests prove that the
Go verifier reads what minisign writes (`m1/release-manifest` AC 5). Every
other test signs with a Go helper and a key made on the spot.

- `manifest.json`: a valid manifest for the made-up release `0.0.1-fixture`.
- `manifest.json.minisig`: its signature (prehashed, minisign's default).
- `minisign.pub`: the public key, ID `3287C76448BFB083`.

**The key is a test key.** Its secret half was made without a password,
never committed, and deleted after signing. `task check` fails if
`trusted-keys.json` ever lists this key
(`TestEmbeddedTrustedKeysHoldNoFixtureKey`).

## How it was made

With minisign 0.12 (`minisign -v`), from the repo root, in a scratch folder
`$SCRATCH` outside the repo:

```sh
mkdir -p "$SCRATCH/binaries"
printf 'fixture stand-in for the linux/amd64 agent\n' > "$SCRATCH/binaries/elohim-agent-linux-amd64"
printf 'fixture stand-in for the linux/arm64 agent\n' > "$SCRATCH/binaries/elohim-agent-linux-arm64"
printf 'fixture stand-in for the windows/amd64 agent\n' > "$SCRATCH/binaries/elohim-agent-windows-amd64.exe"

FIXTURE=internal/shared/release/testdata/minisign
go run ./cmd/elohim-release manifest --version 0.0.1-fixture --binaries "$SCRATCH/binaries" \
  --agent-image-digest "sha256:$(printf 'fixture agent image' | sha256sum | cut -d' ' -f1)" \
  --hub-image-digest "sha256:$(printf 'fixture hub image' | sha256sum | cut -d' ' -f1)" \
  --output "$FIXTURE/manifest.json"

minisign -G -W -p "$FIXTURE/minisign.pub" -s "$SCRATCH/minisign.key"
minisign -S -s "$SCRATCH/minisign.key" -m "$FIXTURE/manifest.json" -x "$FIXTURE/manifest.json.minisig" \
  -c "Elohim test fixture, not a release" -t "Elohim test fixture: manifest.json"
minisign -V -p "$FIXTURE/minisign.pub" -m "$FIXTURE/manifest.json" -x "$FIXTURE/manifest.json.minisig"
rm -rf "$SCRATCH"
```

Making it again gives a new key, so all three files change together. Do that
if the manifest format gets a new major; the fixture must stay a manifest the
parser accepts.
