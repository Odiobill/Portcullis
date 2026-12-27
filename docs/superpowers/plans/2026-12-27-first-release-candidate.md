# Portcullis first candidate checklist

Target `v0.1.0-rc.1` on Linux. Track the candidate with an annotated Git
tag and the [changelog](../../../CHANGELOG.md). Build from source locally.
M2 features remain deferred through stabilization.

## Before tagging

- [ ] Review the [upgrade notes](../../../README.md#upgrade-notes) with
  operators. Preserve manual sites and local deployment reports before pulling.
  Check for credentials copied from earlier sample files.
- [ ] Confirm `VERSION` contains `0.1.0-rc.1`. Move the candidate changes
  from Unreleased to a dated changelog entry in the commit to be tagged.
- [ ] Run the [repository checks](../../../AGENTS.md), then
  `bash scripts/test-install.sh`, `bash scripts/test-version.sh` and
  `bash docker/backup/tests/backup_test.sh`. Check that the prospective
  checkout includes no active tenant routes.
- [ ] From a clean checkout of the reviewed commit, build the CLI and
  run the [disposable smoke test](../../../README.md#isolated-disposable-smoke).
  Compare the local and in-image `portcullis version --json` results
  with the authenticated dashboard and OCI labels. Expect development
  metadata until the matching tag exists.
- [ ] In that isolated project, check static and proxy routes, preview
  and apply a service edit, and confirm a conflicting edit leaves the
  previous registry entry and working route intact. Verify provisioning
  writes a private credential file, JSON omits the password and deletion
  of a provisioned service fails.
- [ ] Record the full commit and sanitized results. Block tagging on
  credential exposure, data loss, broken recovery or any failed check.

## Tag and stabilize

After approval, verify that the working tree is clean, that `HEAD` is the
reviewed commit on `main` and that the tag is unused locally and remotely.
From that checkout, create and verify the local tag.

```bash
tag="v$(cat VERSION)"
git tag -a "$tag" -m "Portcullis $tag" HEAD
git show --no-patch "$tag"
make cli
./build/portcullis version --json
```

Rebuild the disposable images and check for the exact tag and full commit.
Then push only the verified tag with `git push origin "refs/tags/$tag"`.
Do not move a published tag. Use `0.1.0-rc.2` for another candidate.

Review fresh-install and upgrade feedback before advancing to `0.1.0`.
Any live rollout, migration or restore remains a separate steward decision.
