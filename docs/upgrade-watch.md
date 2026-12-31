# Watching Cosmos SDK chain upgrades

Run `go run ./cmd/upgrade-watch -config upgrade-watch.json` for one read-only
observation. The command is separate from the Kubernetes manager. It needs
no kubeconfig. Run it from a serialized scheduler, for example every ten
minutes in the private GitOps repository.

## Release selection

Start with an empty `releases` array. When a software upgrade enters voting,
review the release notes, repository, tag and full commit. A plan name can
refer to a family of releases. It cannot identify a safe patch release on its own.
The watcher ignores executable instructions and URLs in proposal metadata.

This example uses fictitious hashes and heights. Use the trusted endpoints
for the network and the actual manifest path in the deployment repository.

```json
{
  "chain": "gaia",
  "chainID": "cosmoshub-4",
  "node": "cosmoshub",
  "manifest": "nodes/hub.yaml",
  "rest": "https://rest.example.org",
  "rpc": "https://rpc.example.org",
  "builderSHA": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "delaySeconds": 30,
  "releases": [{
    "proposalID": 111,
    "plan": "v30",
    "height": 35000000,
    "tag": "v30.0.1",
    "commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  }]
}
```

Set `chain` to a reviewed Heighliner `chains/` entry name or a single-entry
filename. Examples: `gaia`, `orai` (alias for `oraichain`), `provenance`, `terra`,
and `terra-classic`. The builder resolves its repository, binary and recipe from
the pinned catalog, without a separate chain allowlist in this watcher. Images
are built for linux/amd64. Existing cosmoshub-4 configs without `chain` default
to `gaia`; all other networks must name their catalog entry explicitly.

Provide the actual `chainID`, trusted RPC/REST endpoints and manifest separately
for each network. The watcher verifies that both endpoints and the manifest
match that chain ID. Only networks exposing the supported Cosmos SDK governance,
upgrade and CometBFT APIs are eligible; a Heighliner entry by itself does not
prove API compatibility. The imported template or binaries without a matching
`version` command fail in the builder and require an adapter. Use one serialized
scheduler per configured target. Real chain builds and bootstraps must be checked
before rollout, including for the newly selectable Orai, Provenance and Terra.
Each entry authorizes one plan name and height. A matching proposal ID also
allows a speculative build during voting. Omit the ID to wait for a scheduled
plan. The SDK current plan supplies no proposal ID. An unmapped scheduled
plan fails the poll so the scheduler can alert a maintainer.

## Enable automation

1. Merge the reviewed `upgrade-build.yml` workflow into PFC-Validator/heighliner.
   Set `builderSHA` to its reviewed main commit. New dispatches stop when main
   moves. Completed runs must match the configured SHA and request hash.
2. Pin this command by commit. Provide separate `HEIGHLINER_TOKEN` (Actions
   write and contents read for Heighliner) and `GITOPS_TOKEN` (contents and
   pull requests write for the deployment repository). Set `GITHUB_REPOSITORY`
   to the GitOps repository and `GITOPS_BOT` to its bot login including `[bot]`.
   Protect main and require human review. Never put these credentials in pods.
3. Enable `-apply`. The first matching poll dispatches a build. Subsequent
   polls check the same workflow run. A failed build or missing result needs
   investigation. The builder refuses to overwrite a commit tag. Keep the
   digest artifact through the rollout and confirm GHCR pull access.
4. Review the PR before merging. Confirm the current plan, source, digest,
   delay, available disk, snapshot and rollback procedure. The optional ETA
   extrapolates 100 blocks. Scheduling uses plan height H verbatim because
   the operator adds one to the last committed height. A delay is a grace
   period, not proof of a clean database shutdown.

## Changes and recovery

The watcher requires synced RPC, a matching recent REST block and a valid
plan response. It reads the plan again before proposing a version. Only an
explicit null plan means no upgrade. Conflicting version history stops the
edit. The PR contains an append-only change to one CosmosFullNode. No cluster
write or automatic merge is performed.

A cancellation, new height or changed release mapping retires an untouched
open bot PR. Check human-edited PRs and already merged schedules manually.
If the same plan returns, the watcher reopens its own retired PR only when
the closing actor, retirement marker and original head still match. Review
the timing again because the PR retains its original estimate. Human closures
and merges stay closed. Missing branches and ambiguous bot closures raise errors. If creating a branch succeeded but opening the PR failed, inspect
the existing branch and open the PR manually or remove the unused branch
after checking it. The watcher never force-pushes.
