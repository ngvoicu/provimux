# Provimux releases

`main` is a CLIProxyAPI release tag, then the owner's patch commits, then the Provimux layer (commits with the trailer `Provimux-Layer: branding`). When CLIProxyAPI publishes a release, the owner moves that whole stack onto it by hand and releases it as `v<base>-pmx.1`. A Provimux-only change on the same base is `-pmx.2`, `-pmx.3` and so on.

One commit of the layer, **the README commit** (trailers `Provimux-Layer: branding` and `Provimux-Readme: root`), replaces upstream's root READMEs: `README.md` becomes a short pointer to Provimux's README, `README_CN.md` and `README_JA.md` are deleted. It changes exactly those three paths, and there is exactly one. The guard requires it (`require_readme=1` in `guard.sh`). `design/root-readme.md` gives the reasons; the automatic sync it describes was retired on 2026-12-29.

Nothing watches CLIProxyAPI, rebases `main` or publishes unasked. No workflow uses a token of the owner's: the pushes, the authorization and the tap update are the owner's own, with their `git` and `gh` credentials.

The automatic publishing had a token: `PROVIMUX_TOKEN`, a secret of the environment `provimux-token`, which could write `ngvoicu/provimux`, `ngvoicu/homebrew-tap` and `ngvoicu/provimux-ui`. Nothing here reads it any more. Once the automatic workflows of both Provimux and provimux-ui are gone from their `main`, the owner deletes the environment, which deletes its secret, and revokes the token (Settings → Developer settings → Fine-grained tokens):

```sh
gh api -X DELETE repos/ngvoicu/provimux/environments/provimux-token
```

| Piece | Where it runs | What it does |
|---|---|---|
| `guard.sh` | GitHub Actions (`provimux-guard.yml`, on every push to `main` and every pull request), and by hand before a push | Checks the stack: the base, the order of patches and layer, the protected paths, the README commit, the dates in the layer's tests. Its header lists the rules. |
| `provimux-ci.yml` | GitHub Actions, on every push to `main`, every pull request to `main`, and manual runs | Runs Linux `go build ./...`, the full Go test suite (skipping only upstream's flaky `TestAIStudioExecutorClaudeMalformedFunctionCallCancelAfterErrorRecordsConductorFailure`, with `./test/provimux/...` in its own step), and `selftest.sh`. Read-only (`contents: read`). |
| `provimux-release.yml` | GitHub Actions, on the push of a `v<base>-pmx.<n>` tag | Builds, publishes the GitHub release and the image, checks the formula against the tap (`tap-check`). `GITHUB_TOKEN` only. Publishes nothing without the owner's authorization (`provenance`). |
| `publish.sh --authorize` | the owner's Mac | Authorizes the release of one tag at one commit. |
| `publish.sh --tap` | the owner's Mac | Moves the Homebrew tap to the newest release. |
| `tap.sh check` | anywhere | Says whether the tap is right. Read-only. |

## Release a new base

Work in a scratch worktree, never in a clone where other work is in progress. **Capture the remote `main` as a literal SHA** first and use that value as the lease. Never use `provimux/main` resolved at push time, because a fetch in between would move it:

```sh
git fetch provimux
lease=$(git rev-parse provimux/main)      # e.g. 176f71c204cff20a48d82e922bbf294411d1c5e7
echo "$lease"                             # note it down
git worktree add --detach ../pmx-release "$lease" && cd ../pmx-release
```

Every push of `main` below uses `--force-with-lease=refs/heads/main:<that SHA>`. It is refused when someone else moved `main` in the meantime. If that happens, start again; don't re-read the lease.

1. **Upstream's release.** It must be stable (`[false,false]`: neither a draft nor a prerelease). Take both tags' commits from upstream, not from local tags, which can be stale; the new base must descend from the old one:

   ```sh
   cpa=https://github.com/router-for-me/CLIProxyAPI
   old=v<old base> new=v<base>
   gh release view "$new" -R router-for-me/CLIProxyAPI --json isDraft,isPrerelease --jq '[.isDraft, .isPrerelease]'
   git fetch -q --no-tags "$cpa" "refs/tags/$old" && ob=$(git rev-parse 'FETCH_HEAD^{commit}')
   git fetch -q --no-tags "$cpa" "refs/tags/$new" && up=$(git rev-parse 'FETCH_HEAD^{commit}')
   git merge-base --is-ancestor "$ob" "$lease" && git merge-base --is-ancestor "$ob" "$up" && echo ok
   ```
2. **Rebase.** The author dates become the committer dates, so the same inputs give the same commits. A stop: "When the rebase stops", below.

   ```sh
   git rebase --committer-date-is-author-date "$up"
   ```
3. **Compare the stacks.** Every patch and layer commit must still be there, unchanged (`=`) unless you resolved it:

   ```sh
   git range-diff "$ob..$lease" "$up..HEAD"
   git diff --stat "$lease" HEAD -- README.md README_CN.md README_JA.md      # prints nothing
   ```

   The README commit shows `!` when upstream edited its READMEs; the second command proves the result is the same. Any other `<` or `!`: "A patch was dropped or changed by the rebase".
4. **New workflow files.** When this prints a path, push as in "New upstream workflow files" instead of step 8:

   ```sh
   comm -13 <(git ls-tree -r --name-only "$ob" -- .github/workflows/ | sort) <(git ls-tree -r --name-only "$up" -- .github/workflows/ | sort)
   ```
5. **Changelog.** One layer commit that changes only `CHANGELOG.md`, `docs(provimux): release v<base>-pmx.1`, is the commit the tag names:

   ```sh
   git commit -m "docs(provimux): release $new-pmx.1" -m 'Provimux-Layer: branding' .github/provimux/CHANGELOG.md
   cand=$(git rev-parse HEAD)
   ```
6. **Guard**, the copy of the current `main`, on the exact base:

   ```sh
   git show "${lease}:.github/provimux/guard.sh" >"${TMPDIR:-/tmp}/guard.sh"
   PMX_EXPECT_BASE="$new" PMX_EXPECT_BASE_COMMIT="$up" bash "${TMPDIR:-/tmp}/guard.sh"
   ```
7. **Build and tests**, compared with the plain tag: "Run the tests without credentials". Go on only when it prints `compared ...` and every failure it lists is explained.
8. **Push `main`** with the lease, then wait until `provimux-guard` passes on that commit. The owner's push bypasses ruleset 27584853 (required check `provimux-guard`, admins only), so nothing else waits for it:

   ```sh
   git push --force-with-lease=refs/heads/main:$lease provimux "${cand}:refs/heads/main"
   gh run list -R ngvoicu/provimux -w provimux-guard -c "$cand"
   ```

   GitHub's push protection may refuse a constant upstream added (GH013). Whether to allow it is the owner's decision.
9. **Push the tags.** Read upstream's tag once more (still `$up`), then push both tags in one atomic push. The `-pmx` tag starts `provimux-release.yml`:

   ```sh
   git ls-remote "$cpa" "refs/tags/$new" "refs/tags/$new^{}"
   [ "$(git ls-remote provimux refs/heads/main | cut -f1)" = "$cand" ] &&
     git push --atomic provimux "${up}:refs/tags/$new" "${cand}:refs/tags/$new-pmx.1"
   ```

   Leave out `${up}:refs/tags/$new` if Provimux already has that tag (at `$up`).
10. **Authorize** the release. The run waits up to 10 minutes for this; later, rerun it. It may also be done before the tag push, as soon as the commit is on GitHub:

    ```sh
    bash .github/provimux/publish.sh --authorize "$new-pmx.1" "$cand"
    ```
11. **Check the release** ("Check a release"), then **update the Homebrew tap**:

    ```sh
    bash .github/provimux/publish.sh --tap "$new-pmx.1"
    bash .github/provimux/tap.sh check "$new-pmx.1" "$(mktemp -d)"           # must print "ok: ..."
    ```
12. Close an open issue `sync: v<base>`, and remove the scratch worktree.

A dry run of the release, before the tags or at any time, builds everything and publishes nothing: `gh workflow run provimux-release -R ngvoicu/provimux --ref main`.

## When the rebase stops

A stop names one commit and its conflicting files. Later commits can stop too, so expect more than one. After the last one, the range-diff of step 3 must show a change only at the commits you resolved.

A rebase without a stop can still fail to build: upstream may rename or move a function that a patch calls. The build and the tests of step 7 find that; fix it in the commit that makes the call.

### The README commit

When the rebase stops at the README commit (`Provimux-Readme: root`), take that commit's paths:

```sh
git checkout REBASE_HEAD -- README.md
git rm -q -f --ignore-unmatch README_CN.md README_JA.md
GIT_EDITOR=true git rebase --continue
```

### Upstream took a patch in another form

Compare the commit's effect with the new upstream tag: a squash or rework may implement all or only part of our patch. A similar subject alone is not enough. Skip a stopped commit only when upstream covers all of it (`git rebase --skip`). If it covers part, resolve the conflict to keep the missing behavior, stage the resolution and `git rebase --continue`. Keep the branding trailers. Say in the changelog what was dropped and why.

### Both sides added a line at the same place

Then nothing is covered: keep both lines. When a later commit of ours removes our line, the rebase stops there again: remove only ours. v8.1.40 did this in the four token stores (`internal/store/{git,object,postgres}store.go`, `sdk/auth/filestore.go`), where upstream's `RecordCodexOuterBaseline` sits beside a mark the layer adds and later drops.

### Upstream added or moved a root README

The guard fails (rule 5 names a root `README*` that is not `README.md`), or the rebase stops at the README commit on a path outside its three (`docs/README_CN.md`).

- **Added** (`README_KO.md`): read it (`git show v<base>:<path>`). On the old `main`, one layer commit adds the path to `readme_paths` in `guard.sh`; push it with the lease and start again from there. In the rebase the README commit then also removes the new file: at its stop (a release that adds a translation usually edits the language line of `README.md`), or by amending it when it does not stop.
- **Moved or renamed** (`README_CN.md` to `docs/README_CN.md`): the file is then elsewhere in the tree with its links; decide there (keep it, or remove it in a layer commit), then the same.

### A patch was dropped or changed by the rebase

A clean rebase drops a patch whose effect is already in the new tree, for example a patch that upstream cherry-picked and then reverted. In that case the fix is gone from Provimux. Read the range-diff:

- **Intended** (upstream has the fix, or the change is only context): go on.
- **Not intended:** put it back in the candidate, among the patches below the layer (`git rebase -i "$up"`), then compare again.

## New upstream workflow files

Provimux carries upstream's workflow files unchanged and disables each one in the repository settings (`upstream-workflows.md`). A new file would run as soon as it reaches `main` if it triggers on a push, and on the tags if it triggers on tags. A workflow can only be disabled once it exists on `main`, so such a release takes two pushes, with Actions off in between. This replaces step 8 of "Release a new base"; `$cand`, `$lease` and `$cpa` are the values from there.

1. Read each new file: `git show "${up}:<path>"`.
2. Turn Actions off for the repository. While it is off, no workflow runs, and pushes queue nothing:

   ```sh
   gh api -X PUT repos/ngvoicu/provimux/actions/permissions -F enabled=false
   ```
3. Push only `main`, with the literal lease:

   ```sh
   git push --force-with-lease=refs/heads/main:$lease provimux "${cand}:refs/heads/main"
   ```
4. Disable each new workflow and check that it shows `disabled_manually`. If a workflow is not listed, don't go on; leave Actions off and investigate.

   ```sh
   gh workflow disable <file name> -R ngvoicu/provimux
   gh workflow list -a -R ngvoicu/provimux
   ```
5. Turn Actions back on. With the new workflows disabled, nothing new can run:

   ```sh
   gh api -X PUT repos/ngvoicu/provimux/actions/permissions -F enabled=true -f allowed_actions=all
   ```
6. The push queued no `provimux-guard` run, so the guard of step 6 of "Release a new base" is the one that counts here. Go on with step 9 there.
7. Add a row for each new workflow to `upstream-workflows.md` (a layer commit, `Provimux-Layer: branding`).

## Run the tests without credentials

Run `go build` and `go test` in a throwaway container that has none of the owner's credentials (no home directory, no SSH agent, no keychain), on an exported copy of the tree. Never in the shell that holds the owner's `git` and `gh` credentials. For a new base, run the plain tag and the candidate:

```sh
out=$(mktemp -d)
run_tests() {   # COMMIT NAME: builds it, then tests it; the packages and go's results in $out/NAME.json
  git archive "$1" | docker run --rm -i golang:<go version> sh -c '
    mkdir /src && tar -x -C /src && cd /src || exit 3
    go build ./... || exit 3
    go list -f "{\"Action\":\"listed\",\"Package\":\"{{.ImportPath}}\"}" ./... || exit 3
    go test -json ./...
    [ $? -le 1 ]' >"$out/$2.json"          # 1: some test failed; anything else: go test did not run to its end
}
compare_tests() {
  jq -rn --slurpfile tag "$out/tag.json" --slurpfile cand "$out/candidate.json" '
    def packages: map(select(.Action == "listed") | .Package) | unique;
    def ended: map(select(.Test == null and (.Action | IN("pass", "fail", "skip"))) | .Package) | unique;
    def failed: map(select(.Action == "fail")) | (map(select(.Test) | .Package) | unique) as $by_test |
      map(select(.Test or (.Package | IN($by_test[]) | not)) | "\(.Package) \(.Test // "(package)")") | unique;
    if ($tag | packages) == [] or ($cand | packages) == [] then error("no packages")
    elif ($tag | packages != ended) or ($cand | packages != ended) then error("a package has no result")
    elif ($tag | packages) - ($cand | packages) != [] then error("the candidate lacks a package of the tag")
    else ($cand | failed) - ($tag | failed) |
      .[], "compared \($tag | packages | length) and \($cand | packages | length) packages: \(length) failures only on the candidate"
    end'
}
run_tests "$up" tag && run_tests "$cand" candidate && compare_tests || echo "STOP: no result"
jq -r 'select((.Output // "") | contains("provimux-warning:")) | .Output' "$out/candidate.json"
```

It is a result only when it prints the line `compared ...`; the lines above that one are what fails only on the candidate. `STOP: no result` means that a build, a container or a run did not finish, or that a package has no result: read the error above it and run again.

The rule is "no worse than upstream", because upstream does not gate its releases on tests and always has failing tests of its own. Both trees must build, and a test may fail only when the same test fails on the plain tag. A package that fails without a failing test (it does not compile, or it ran out of time) is listed as `(package)`.

**Failures by chance.** Some of upstream's tests fail now and then with nothing wrong: a wall-clock wait with a thin margin, a race between a goroutine and the assertion, frames arriving in another order. Run a test that fails only on the candidate again, alone and each time in a fresh process (`go test -count=1 -run '^<test>$' ./<package>`, 10 times). One that fails every time is a real failure. A test of ours (a layer or patch test) that fails by chance is ours to fix, in the test or in the code.

### Tests and the date

A test of ours (a layer or patch test) never depends on today's date: its times are on a clock the test sets, or `time.Now()` plus a margin the test cannot cross, so it passes the same on any day, as `TestProvimuxLiveListStateAfterPut` did not (a list fetched at a fixed 2026-11-19 stopped being held 7 days later, and the test failed from 2026-11-26 on unchanged `main`). `guard.sh` (rule 6) refuses a line the layer adds to a test (`*_test.go`, `test/provimux/`) with a literal date (`time.Date` with a year, a `YYYY-MM-DD` string, `time.Unix` of a 10-digit epoch) unless a comment `date-safe: <why>` covers it: on the line, or above it with no empty line between; the why says what keeps the date from meeting today's (the clock it sets, a pure function, a stored fixture).

### Devin models at the placeholder output limit

Since v8.1.37 upstream's Devin catalog (`internal/registry/models/devin_models.json`) carries each model's real `max_completion_tokens`, and Provimux ships that list unchanged. Upstream's generator (`go run ./cmd/fetch_devin_models`, which needs a Devin login: the owner's, only on his word each time) writes the placeholder 64000 only for a variant without a limit. A catalog model stands for all its variants: upstream's generator keeps their largest limit, so the shipped `devin_models.json` holds upstream's largest limits unless regenerated locally; the owner's patch `fix(devin): keep the smallest output limit among a model's variants` applies when regenerating the file, keeping the smallest limit so every variant accepts it.

`TestEmbeddedDevinCatalogHasNoOutputLimitPlaceholder` (`internal/registry/devin_models_catalog_test.go`, a layer commit: Provimux's own check, not part of the patch) names the models at the placeholder or with no limit, except those listed in `devinOutputLimitReally64000` (Devin itself says 64000). By default it **skips** with the line `provimux-warning: <n> Devin model(s) carry upstream's placeholder output limit 64000 (or none), not Devin's own: <ids>; regenerate ...`, so it stops no release; the last command of "Run the tests without credentials" prints that line. A release with such models ships them with 64000 until the list is regenerated.

**`PMX_DEVIN_CATALOG_STRICT=1`** makes it fail instead. Whoever regenerates the list (in the patch, through "Change a patch in the stack on `main`") runs it strict, in the credential-free container, to prove nothing is left:

```sh
git archive HEAD | docker run --rm -i --network none -v pmx-gomod:/go/pkg/mod golang:<go version> sh -c 'mkdir /src && tar -x -C /src && cd /src && PMX_DEVIN_CATALOG_STRICT=1 go test ./internal/registry -run TestEmbeddedDevinCatalogHasNoOutputLimitPlaceholder -v'
```

## Change a patch in the stack on `main`

The owner's patches live only in the patch stack on `main`: the commits between the base tag and the first layer commit. There is no other copy of them (no fork, no pull-request branch). To fix, change, add or remove a patch, rewrite the stack in place, below the layer, then put the layer back on top. Start from a scratch worktree at `$lease` ("Release a new base"):

```sh
base=v<base>                                               # main's current base
layer=$(git log --reverse --format=%H --grep='^Provimux-Layer: branding$' "$base..$lease" | head -n 1)
git log --oneline "$base..$layer^"                         # the patch stack
git checkout --detach "$layer^"                            # the top of the patch stack
git rebase -i "$base"                                      # 'edit' a patch's commit (amend it, then git rebase --continue), 'drop' one, reorder
git commit ...                                             # a new patch: its commits go here, on top of the stack
git cherry-pick "$layer^..$lease"                          # the layer back on top
git show "$lease:.github/provimux/guard.sh" >"${TMPDIR:-/tmp}/guard.sh" && bash "${TMPDIR:-/tmp}/guard.sh"   # main's guard, not the branch's
git archive HEAD | docker run --rm -i golang:<go version> sh -c 'mkdir /src && tar -x -C /src && cd /src && go build ./... && go test ./...'   # "Run the tests without credentials"
git range-diff "$base..$lease" "$base..HEAD"               # only the patch commits you meant to change differ
git push --force-with-lease=refs/heads/main:$lease provimux HEAD:refs/heads/main
```

A patch commit carries no `Provimux-Layer` trailer: the first commit with it starts the layer, every later commit must carry it, and no layer commit may change a protected path (guard rules 2 and 3). To release the change, cut the next `-pmx.<n>` (next section).

## Cut `-pmx.2` on the same base (a Provimux-only fix)

1. Put the fix on `main`. A layer change is a commit ending with the trailer `Provimux-Layer: branding`, pushed on top of `main` with the literal lease. A patch change goes through the previous section. The last commit is the changelog's, `docs(provimux): release v<base>-pmx.2`, as in "Release a new base".
2. Wait until `provimux-guard` passes on that commit (`gh run list -R ngvoicu/provimux -w provimux-guard -c <sha>`).
3. Tag that exact commit and push the tag:

   ```sh
   sha=<the main commit that passed>
   [ "$(git ls-remote provimux refs/heads/main | cut -f1)" = "$sha" ] && git push provimux "${sha}:refs/tags/v<base>-pmx.2"
   ```
4. Authorize it (the release run waits up to 10 minutes for this; later, rerun it):

   ```sh
   bash .github/provimux/publish.sh --authorize v<base>-pmx.2 "$sha"
   ```
5. When the release run has succeeded, check the release (next section) and update the Homebrew tap:

   ```sh
   bash .github/provimux/publish.sh --tap v<base>-pmx.2
   ```

The tag starts `provimux-release.yml`. The image `:latest` and the GitHub "latest" move only forward, and the Homebrew tap only ever to GitHub's "latest", so `-pmx.2` replaces `-pmx.1`.

## Check a release

A release is complete when it is published (not a draft, not a prerelease) with all 11 assets and its `provimux-release` run (image push and `tap-check` included) succeeded:

```sh
gh release view v<base>-pmx.<n> -R ngvoicu/provimux --json isDraft,isPrerelease,assets --jq '{isDraft, isPrerelease, assets: [.assets[].name]}'
gh run list -R ngvoicu/provimux -w provimux-release -b v<base>-pmx.<n>
```

If the release run failed, rerun its failed jobs (`gh run rerun <id> --failed -R ngvoicu/provimux`). Published assets and tags are never replaced, and the authorization still counts. A `build darwin-arm64` job that found no runner needs only that. Close the issue `sync: v<base>` the failed run opened once the release is complete.

## Release provenance, immutable releases, "latest"

- **Tag ruleset** `provimux tags v*` (27670572): on `refs/tags/v*`, creation, update and deletion are blocked for everyone except repository admins (bypass: role admin, always). The owner can still push `v<base>` and `v<base>-pmx.<n>`; `GITHUB_TOKEN` and anyone else cannot.
- **Job `provenance`** of `provimux-release.yml` (on a tag push; `publish-release` and therefore every later publishing job need it): the tag must still be this run's commit, and the commit must carry the **commit status `provimux-release/<tag>`** with state `success`, whose newest instance was **created by the repository owner** (a `User`; a status created with any workflow's `GITHUB_TOKEN` is `github-actions[bot]` and does not count). `publish.sh --authorize <tag> <commit>` sets it. It is durable and individually addressable per tag and commit: a full rerun of the release at any later time finds it. The job waits up to 10 minutes for a missing status and stops at once, with its own message, when the statuses cannot be read.
- **Immutable releases** are on for the repository (Settings → General → Releases): a published release's assets and tag cannot change. `publish-release` requires the release to read back `immutable: true` after publishing, and every promotion job (`tap-check`, `image-push`, `image-latest`) requires it again first; `release-latest` requires it of its own release.
- **"latest"**: `publish-release` publishes with `--latest=false` (GitHub would otherwise make every newly published release latest, so an older base's `-pmx.<n>` published later, or a rerun, would move it back) and outputs the id of the release it published and verified. The job `release-latest` promotes **only that release id**, never another release it finds: one job at a time across all runs (`concurrency: provimux-release-latest`, `queue: max`); inside it, it reads that release (its tag, published, immutable) and the current latest, stops when either cannot be read (anything but a 404 for "no latest", or a 200 without a tag name), leaves a latest that is not older, and fails when latest does not read back as its release. The image `:latest` follows the same rules in `image-latest` (`concurrency: provimux-image-latest`, only forward, its own index, read back); a registry `HEAD` that answers 200 without a valid `Docker-Content-Digest` stops (it is not "absent").
- **Read-backs wait for the write to show.** Every write the release run reads back is read again for about a minute while it does not show yet, then fails: 6 reads in all, 2, 4, 8, 16 and 32 seconds apart. A manifest pushed to the registry (`put_manifest` in `image-push` and `image-latest`: each image and the index by digest, the version tag, `:latest`) is read again while the registry answers 404 (ghcr.io answered 404 for `8.1.3-pmx.1` right after accepting it), and fails with "never appeared after the push"; the published release in `publish-release`, while it is not found by its tag, still a draft or not yet immutable; GitHub's latest in `release-latest`, while it still reads as before the change. Another digest or another release, and any other read error, fail at once.
- **Release notes** (`prepare`, step "Write release notes"): the CLIProxyAPI base, the README link, the model catalogs' commit and the image index, then the subjects of the owner's patches and of the layer commits since the previous `-pmx` release on the base (or since the base). The repository is public, so the notes carry **no board or task numbers**: `subject.jq` removes "(T-<digits>)" and a bare "T-<digits>" token from each subject (the commits keep theirs). The notes of the releases up to `v8.1.4-pmx.2` were edited the same way on 2026-11-26 (only those tokens; tags and assets are immutable and unchanged).
- **A failed release run reports itself** (job `report`, after any failed or cancelled job of a tag push): it opens or updates `sync: v<base>` (`release <tag> failed, owner needed`) with the failed jobs and the rerun command, once per run attempt.

Set on 2026-11-19 with:

```sh
gh api -X PUT repos/ngvoicu/provimux/immutable-releases
gh api -X POST repos/ngvoicu/provimux/rulesets --input - <<'JSON'
{"name": "provimux tags v*", "target": "tag", "enforcement": "active",
 "conditions": {"ref_name": {"include": ["refs/tags/v*"], "exclude": []}},
 "rules": [{"type": "creation"}, {"type": "update"}, {"type": "deletion"}],
 "bypass_actors": [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}]}
JSON
```

## The Homebrew tap

`ngvoicu/homebrew-tap` (`Formula/provimux.rb`) **only ever moves to the newest release**, and only in its version, url and sha256 lines. `provimux-release.yml` prepares the formula (job `formula`, `update-formula.sh`) and checks it against the tap without committing (job `tap-check`, `tap.sh verify`). The owner updates the tap after the release run succeeded (`publish.sh --tap`). `tap.sh` holds no token:

- `tap.sh release <tag> <dir>`: the release is published, not a prerelease, immutable, with every expected asset uploaded and a digest; `checksums.txt`'s digest is its bytes; every archive's digest is `checksums.txt`'s;
- `tap.sh prepare <tag> <dir>` (what `publish.sh --tap` runs): first the repository's newest release, GitHub's `latest`, read strictly (unreadable, or not a `v<base>-pmx.<n>` tag: it stops). For any older tag it does nothing to the tap: `superseded by <newest>; tap left alone` (not an error, no push); a tag newer than `latest` is an error. At the newest tag: `release`, a clone of the tap, the tap's own formula updated by `update-formula.sh` from the release's `checksums.txt`. Byte for byte the tap's: nothing to do. A tap at a **higher** version than the newest release: an error (reported, never "ok"). Otherwise (an older version, or this version with other bytes: a repair) `verify` and one local commit with the verified formula. It prints the repository, the lease on the tap's `main` as read, and the ref to push;
- `tap.sh still <tag>`: GitHub's `latest` read again, strictly, right before `publish.sh --tap` pushes what `prepare` committed: still this tag, or "superseded by <newest>; tap left alone" and no push; unreadable: a failure. The push itself also leases on the tap's `main` as read;
- `tap.sh check <tag> <dir>` (read-only, the owner's tool): `ok` only when `<tag>` is the newest release and the tap's formula is byte for byte its own formula updated from that release's `checksums.txt`; otherwise `wrong: <why>` (an older tag, a tap at another version, higher included, other urls or sha256), exit 1; a read failure exits 2;
- `tap.sh verify <version> <checksums> <tap formula> <new formula>`: only the version, url and sha256 lines differ, the URLs are that version's archives, each sha256 is `checksums.txt`'s.

**Tap failures have their own issue.** Any failure of the tap update (prepare, verify, the re-check of `latest` or push), in `publish.sh --tap`, and a failed `tap-check` of the release run (reported by its `report` job, next to the `sync:` issue, from `needs.tap-check.result` so that it opens even when the jobs API is down), opens the issue `homebrew tap: <tag> needs the owner`, or comments on the open one (once per distinct reason). It is separate from `sync: v<base>`, and no script retitles or closes it. **The owner closes it by hand**, after both of these pass with the newest release (if a newer `-pmx` release exists by then, use that tag: the tap follows only the newest):

```sh
bash .github/provimux/publish.sh --tap v<base>-pmx.<n>             # "Homebrew tap: ..." (pushed, or left as it is)
bash .github/provimux/tap.sh check v<base>-pmx.<n> "$(mktemp -d)"  # must print "ok: ..."
```

Running `publish.sh --tap` again is safe.

## Accepted risks

The owner accepted these on 2026-11-19, after a review; they are not fixed:

- **A mistaken `v*` tag** pushed by someone with write access. Only the owner has write access, and the tag ruleset 27670572 lets only admins create, move or delete `v*` tags. A tag runs the release workflow of **its own commit**. On a commit with the current workflow (from `2bdb6173` on), its release run publishes nothing without the owner's authorization (`provenance`). On a commit from before the provenance gate (for example `8b943f74`), that older release workflow can publish a GitHub release and images with that run's `GITHUB_TOKEN`. In both cases the Homebrew tap and `main` are out of its reach: no workflow holds a token that can write them.
- **A promotion in the seconds between `tap.sh still` and the tap push** (found by a review; accepted on 2026-11-19). `publish.sh --tap` reads GitHub's `latest` again right before the push, but a newer release promoted between that read and the push does not stop the older formula's push: the lease covers only the tap's own `main`. The next `publish.sh --tap <newest>` moves the tap on.
- **The existing release `v8.0.78-pmx.1` is mutable** (published before immutable releases were turned on; GitHub does not make existing releases immutable). Every later release is immutable, and `release-latest` no longer looks at other releases, so it does not block later releases.

## The NAS mirror

The owner's Forgejo server keeps a copy at `<nas-ssh-url>` (the remote `origin` of the owner's clone): `main` and the `v<X.Y.Z>-pmx.<n>` tags of `ngvoicu/provimux`, nothing else. GitHub is the truth; nobody pushes to the NAS. Its workflow `Follow GitHub` (`.forgejo/workflows/follow-github.yml`, a layer file) runs there every hour at minute 07 (UTC), and by hand: it brings the NAS's `main` to GitHub's and adds GitHub's new `-pmx` tags, running only `git`. The NAS is a mirror: a fast-forward when it can be one; when GitHub's `main` is not a descendant of the NAS's (each new base rebases `main` onto the new upstream release), the run first keeps the NAS's `main` as `refs/nas-backup/main-<UTC time>` (e.g. `main-20261122T150700Z`), then sets the NAS's `main` to GitHub's, in one atomic push with `--force-with-lease` on the NAS's `main`, so no commit is ever lost on the NAS. Only the NAS is written; GitHub is only read. It never merges and never moves a tag: a `-pmx` tag at another commit on GitHub is reported and left as it is, and the run fails; its log is under Actions in the server's web interface (`<nas-web-url>/<repository>/actions`). The backups: `git ls-remote origin 'refs/nas-backup/*'`; one is fetched with `git fetch origin refs/nas-backup/main-<time>`. GitHub never reads `.forgejo/`; Forgejo, while `.forgejo/workflows/` exists, ignores `.github/workflows/`, so none of the workflows above runs on the NAS. Keep `.forgejo/workflows/` in the layer: without it a push of `main` or of a tag to the NAS would start them there. It has followed when `git ls-remote origin refs/heads/main` and `git ls-remote provimux refs/heads/main` agree.

## Testing the scripts

`bash .github/provimux/selftest.sh` runs the fixture tests offline (local repositories, stub `gh`, `curl` and `sleep`), with macOS bash 3.2 too. Its header lists the cases: the guard, `release-meta.sh`, `run_artifact`, `tap.sh`, `publish.sh`, the inline checks of `provimux-release.yml` (run from the workflow file) and `archive-readmes.sh`. `provimux-ci.yml` runs it on every push and pull request to `main`; also run it by hand after changing any of these scripts or that workflow. It takes about a minute.
