#!/usr/bin/env bash
# shellcheck disable=SC2030,SC2031 # PATH is set for the subshells that run the stubs only
# Fixture tests for the Provimux release scripts (.github/provimux/SYNC.md, "Testing the
# scripts"). Offline: local git repositories stand in for upstream and for Provimux, and
# a stub gh answers the GitHub API from files. Runs no repository code but these scripts.
#
#   bash .github/provimux/selftest.sh        exit 0 when every case passes
#
# Cases:
#   subject.jq    release notes list subjects without board numbers
#   guard.sh      base only upstream (no local tag); a reachable base tag withdrawn or
#                 moved upstream; the expected base; on git objects only (a bare
#                 repository, HEAD = the candidate); rule 6, dates in the layer's tests (a
#                 literal date with and without a date-safe comment, a comment's reach, what
#                 is not a date, a patch's test); rule 5, the README commit
#                 (design/root-readme.md)
#   release-meta  the base tag only upstream; a withdrawn base
#   run_artifact  by id, run, name, digest and bytes; tap-check's own step (run from the
#                 release workflow) downloads the formula with it
#   tap.sh        release (immutable, assets, digests), verify (only version, url,
#                 sha256 lines), prepare (only GitHub's latest, read strictly: a
#                 superseded tag leaves the tap alone; a higher tap version is refused; a
#                 same-version repair; local commit, lease as read, nothing pushed), check
#                 (ok only for the latest, byte-identical), still (latest again before a
#                 tap push)
#   publish.sh    --authorize (only the owner, only a full SHA and a -pmx tag), --tap (the
#                 re-check before the push, the lease; a failure opens the issue "homebrew
#                 tap: <tag> needs the owner" or comments on it once, never retitles or
#                 closes it); anything else is the usage text
#   provenance    the release workflow's inline check (run from the workflow): only the
#                 owner's newest success status for exactly this tag counts; a bot's,
#                 another tag's, a moved tag, an unreadable list (told apart) refuse
#   latest        release-latest (run from the workflow): only its own release id,
#                 never backward, stops on an unreadable or tagless latest, fails a
#                 wrong readback; a readback still showing the old latest (or none) is
#                 read again (stub sleep: 2 4 8 16 32 s), another release fails at once
#   published     publish-release's readback (run from the workflow): not found (404),
#                 a draft or not immutable is read again; another read error fails at once
#   image readback  put_manifest of the image step (run from the workflow, a stub curl
#                 for the registry): an absent tag right after the PUT is read again
#                 (6 reads, then "never appeared"); another digest or an HTTP 500 fails
#                 at once
#   report        the report job (run from the workflow): a failed run in the sync issue, a
#                 failed tap-check in the tap issue too
#   archive-readmes  the READMEs of a release archive, with links that work there
# Needs bash 3.2+, git, jq, zip, unzip.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/provimux-selftest.XXXXXX")"
trap 'rm -rf "${tmp:?}"' EXIT
pass=0 failed=0
ok() { echo "ok    $*"; pass=$((pass + 1)); }
bad() { echo "FAIL  $*"; failed=$((failed + 1)); }
# expect NAME WANT GOT
expect() { if [[ "$3" == "$2" ]]; then ok "$1"; else bad "$1 (want '$2', got '$3')"; fi; }
# contains NAME FILE TEXT
contains() { if grep -qF -- "$3" "$2"; then ok "$1"; else bad "$1 ('$3' not in the output)"; fi; }
lacks() { if grep -qF -- "$3" "$2"; then bad "$1 ('$3' in the output)"; else ok "$1"; fi; }
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com \
  GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com

# --- subject.jq: release notes list subjects without board numbers ------------------------------
echo "# subject.jq: subjects in the release notes"
subj() { printf '%s\n' "$1" | jq -R -r -f "$here/subject.jq"; }
expect "a trailing (T-<digits>) goes" "docs(provimux): README as one family with provimux-ui" "$(subj 'docs(provimux): README as one family with provimux-ui (T-9999)')"
expect "(T-1, T-22) in the middle goes" "fix(x): a b" "$(subj 'fix(x): a (T-1, T-22) b')"
expect "bare tokens go, leading or between words" "fix: lead and two tokens" "$(subj 'T-5 fix: lead and T-1 T-2 two tokens')"
expect "look-alikes stay" "fix: XT-9, T-9a, T-, T-shirt, (see T-3x), (notes)" "$(subj 'fix: XT-9, T-9a, T-, T-shirt, (see T-3x), (notes)')"
expect "a subject without one is unchanged" "ci(provimux): guard  two spaces stay" "$(subj 'ci(provimux): guard  two spaces stay')"
wf_notes="$(sed -n '/- name: Write release notes/,/release-notes.md$/p' "$here/../workflows/provimux-release.yml")"
if grep -qF 'jq -R -r -f .github/provimux/subject.jq' <<<"$wf_notes"; then ok "the release notes step uses subject.jq"; else bad "the release notes step uses subject.jq"; fi

# --- fixture repositories ------------------------------------------------------------------------
# up: "upstream" with v1.0.0 -> v1.1.0, and an unrelated commit (for a moved tag).
up="$tmp/up"
git init -q -b main "$up"
(
  cd "$up"
  mkdir -p .github/workflows internal/auth
  printf 'module example.com/x\n\ngo 1.24\n' >go.mod
  printf 'env:\n  GO_VERSION: "1.24.1"\n' >.github/workflows/release.yaml
  echo a >internal/auth/a.go
  git add -A && git commit -q -m one && git tag v1.0.0
  echo b >b.txt && git add -A && git commit -q -m two && git tag -a -m v1.1.0 v1.1.0
  git checkout -q -b other v1.0.0 && echo c >c.txt && git add -A && git commit -q -m other && git checkout -q main
)
v110="$(git -C "$up" rev-parse 'v1.1.0^{commit}')"
other="$(git -C "$up" rev-parse other)"
# pmx: Provimux = v1.1.0 + a patch + a layer commit; local tags v1.0.0 and v1.1.0.
pmx="$tmp/pmx"
git clone -q "$up" "$pmx"
(
  cd "$pmx"
  git checkout -q --detach v1.1.0
  echo p >patch.txt && git add -A && git commit -q -m 'owner patch'
  echo l >layer.txt && git add -A && git commit -q -m 'layer' -m 'Provimux-Layer: branding'
  # The README commit, so the guard passes with require_readme=0 and =1 alike.
  printf '# Provimux\n' >README.md && git add README.md && git commit -q -m 'docs(provimux): root README' -m 'Provimux-Layer: branding
Provimux-Readme: root'
)
guard() { (cd "$pmx" && PMX_UPSTREAM="$up" "$@" bash "$here/guard.sh") >"$tmp/guard.out" 2>&1 && echo pass || echo fail; }

echo "# guard.sh"
expect "base tag here and upstream: passes" pass "$(guard env)"
sed 's/^require_readme=[01]$/require_readme=1/' "$here/guard.sh" >"$tmp/guard-fix-req1.sh"
expect "  ... also with require_readme=1 (the fixture has its README commit)" pass "$( (cd "$pmx" && PMX_UPSTREAM="$up" bash "$tmp/guard-fix-req1.sh") >"$tmp/guard.out" 2>&1 && echo pass || echo fail)"
contains "  ... on base v1.1.0" "$tmp/guard.out" "Base: v1.1.0"
git -C "$pmx" tag -d v1.1.0 >/dev/null
expect "base tag only upstream (no local tag): passes" pass "$(guard env)"
contains "  ... on base v1.1.0" "$tmp/guard.out" "Base: v1.1.0"
expect "expected base v1.1.0 at its commit: passes" pass "$(guard env PMX_EXPECT_BASE=v1.1.0 PMX_EXPECT_BASE_COMMIT="$v110")"
expect "expected base v1.0.0 (older than the base): fails" fail "$(guard env PMX_EXPECT_BASE=v1.0.0)"
echo "# guard.sh rule 6: dates in the layer's tests"
g6="$(git -C "$pmx" rev-parse HEAD)"
# dated FILE CONTENT [TRAILER]: one commit on the fixture adding FILE (a layer commit unless
# TRAILER is "patch": then below the layer), then the guard; the fixture is put back after.
dated() {
  (
    cd "$pmx"
    if [ "${3:-}" = patch ]; then
      git checkout -q --detach "$g6~2"
      mkdir -p "$(dirname "$1")" && printf '%s\n' "$2" >"$1" && git add -A && git commit -q -m 'owner patch test'
      git cherry-pick "$g6~2..$g6" >/dev/null
    else
      mkdir -p "$(dirname "$1")" && printf '%s\n' "$2" >"$1" && git add -A && git commit -q -m 'test' -m 'Provimux-Layer: branding'
    fi
  )
  guard env
  git -C "$pmx" checkout -q --detach "$g6"
}
expect "a layer test with time.Date of a year and no date-safe comment: fails" fail "$(dated pkg/a_test.go 'package pkg
var at = time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)')"
contains "  ... names the file and the line" "$tmp/guard.out" "pkg/a_test.go:2: a literal date in a layer test"
expect "the same line under a date-safe comment: passes" pass "$(dated pkg/a_test.go 'package pkg
// date-safe: the clock is set to it.
var at = time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)')"
expect "a date-safe comment on the line itself: passes" pass "$(dated pkg/a_test.go 'package pkg
var at = "2026-11-19" // date-safe: a parsed field.')"
expect "a date-safe comment stops at an empty line: fails" fail "$(dated pkg/a_test.go 'package pkg
// date-safe: the clock is set to it.
var a = 1

var at = "2026-11-19T16:10:44Z"')"
expect "a date-safe comment without a reason: fails" fail "$(dated pkg/a_test.go 'package pkg
// date-safe:
var at = "2026-11-19"')"
expect "time.Unix of a 10-digit epoch: fails" fail "$(dated test/provimux/b_test.go 'package provimux
var at = time.Unix(1795710319, 0)')"
expect "a date in a comment line, a model id with a date, time.Unix(100, 0): passes" pass "$(dated pkg/a_test.go 'package pkg
// fetched on 2026-11-19
var id, at = "gpt-4o-2024-08-06", time.Unix(100, 0)')"
expect "a date in a non-test file: passes" pass "$(dated pkg/a.go 'package pkg
var at = time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)')"
expect "a dated test that a patch adds (below the layer): not the layer's, passes" pass "$(dated pkg/p_test.go 'package pkg
var at = time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)' patch)"
# On git objects only: a bare repository whose HEAD is the candidate, nothing checked out.
bare="$tmp/guard-bare.git"
git init -q --bare "$bare"
(cd "$pmx/.git/objects" && pwd) >"$bare/objects/info/alternates"
git --git-dir="$bare" update-ref --no-deref HEAD "$(git -C "$pmx" rev-parse HEAD)"
if (cd "$tmp" && GIT_DIR="$bare" PMX_UPSTREAM="$up" PMX_EXPECT_BASE=v1.1.0 PMX_EXPECT_BASE_COMMIT="$v110" bash "$here/guard.sh") >"$tmp/guard.out" 2>&1; then
  ok "guard on git objects only (bare repository, HEAD = candidate): passes"
else bad "guard on git objects only (bare repository, HEAD = candidate): passes ($(tail -n 1 "$tmp/guard.out"))"; fi
git -C "$pmx" tag v1.1.0 "$v110"
git -C "$up" tag -d v1.1.0 >/dev/null
expect "reachable base tag withdrawn upstream: fails" fail "$(guard env)"
contains "  ... says withdrawn" "$tmp/guard.out" "withdrawn"
expect "withdrawn, with the expected base: fails" fail "$(guard env PMX_EXPECT_BASE=v1.1.0 PMX_EXPECT_BASE_COMMIT="$v110")"
git -C "$up" tag v1.1.0 "$other"
expect "reachable base tag moved upstream: fails" fail "$(guard env)"
contains "  ... says moved" "$tmp/guard.out" "moved"
git -C "$up" tag -d v1.1.0 >/dev/null && git -C "$up" tag -a -m v1.1.0 v1.1.0 "$v110"

echo "# release-meta.sh"
git -C "$pmx" tag -d v1.1.0 >/dev/null
git -C "$pmx" tag v1.1.0-pmx.1 HEAD
meta() {
  : >"$tmp/meta.out"
  (cd "$pmx" && GITHUB_EVENT_NAME=push GITHUB_REF_NAME=v1.1.0-pmx.1 GITHUB_REF=refs/tags/v1.1.0-pmx.1 \
    GITHUB_OUTPUT="$tmp/meta.out" GITHUB_STEP_SUMMARY=/dev/null PMX_UPSTREAM="$up" \
    bash "$here/release-meta.sh") >"$tmp/meta.log" 2>&1 && echo pass || echo fail
}
expect "base tag only upstream: passes" pass "$(meta)"
expect "  ... base=1.1.0" "base=1.1.0" "$(grep '^base=' "$tmp/meta.out" || true)"
git -C "$pmx" tag v1.1.0 "$v110"
git -C "$up" tag -d v1.1.0 >/dev/null
expect "base tag withdrawn upstream: fails" fail "$(meta)"
git -C "$up" tag -a -m v1.1.0 v1.1.0 "$v110"

# --- the stub gh ------------------------------------------------------------------------------------
stub="$tmp/stub"
mkdir -p "$stub/bin" "$stub/api"
cat >"$stub/bin/gh" <<'EOF'
#!/usr/bin/env bash
# Stub gh: "gh api PATH [--jq EXPR]" prints $STUB_API/<PATH with / ? & = as _>.json (through
# jq -r EXPR), else a 404.
# "gh issue ..." is recorded in $STUB_API/../issue.log.
if [ "$1" = issue ]; then echo "$*" >>"$STUB_API/../issue.log"; exit 0; fi
[ "$1" = api ] || { echo "stub gh: $*" >&2; exit 1; }
shift
p='' q='' m=GET
while [ $# -gt 0 ]; do
  case "$1" in --jq) q=$2; shift ;; -X) m=$2; shift ;; -H | -f | -F) shift ;; -*) ;; *) [ -n "$p" ] || p=$1 ;; esac
  shift
done
f="$STUB_API/$(printf %s "$p" | tr '/?&=' '____').json"
# A write is recorded in $STUB_API/../calls.log; PATCH of a release makes it the latest one.
if [ "$m" != GET ]; then
  echo "$m $p" >>"$STUB_API/../calls.log"
  case "$p" in */releases/[0-9]*) cp "$f" "$(dirname "$f")/$(printf %s "${p%/releases/*}/releases/latest" | tr '/?&=' '____').json" ;; esac
  exit 0
fi
[ -f "$f" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
if [ "$(head -c 8 "$f")" = "HTTP 503" ]; then echo "gh: Service Unavailable (HTTP 503)" >&2; exit 1; fi
if [ -n "$q" ]; then jq -r "$q" "$f"; else cat "$f"; fi
EOF
chmod +x "$stub/bin/gh"
pmx_sha="$(git -C "$pmx" rev-parse HEAD)"
other_sha=0123456789012345678901234567890123456789
rwf="$here/../workflows/provimux-release.yml"
# shellcheck source=common.sh
. "$here/common.sh"

echo "# run_artifact: by id, run, name and digest"
ra_zip="$tmp/ra"; rm -rf "$ra_zip"; mkdir -p "$ra_zip"; echo 'class Provimux < Formula' >"$ra_zip/provimux.rb"
(cd "$ra_zip" && zip -q a.zip provimux.rb)
ra_d="$(sha256_of "$ra_zip/a.zip")"
cp "$ra_zip/a.zip" "$stub/api/repos_test_provimux_actions_artifacts_601_zip.json"
ra_meta() { jq -n --arg d "sha256:$ra_d" '{id: 601, name: "formula", expired: false, digest: $d, workflow_run: {id: 77}}' | jq "${1:-.}" >"$stub/api/repos_test_provimux_actions_artifacts_601.json"; }
# shellcheck disable=SC2016,SC2030,SC2031 # literal text for jq/eval; PATH only for that subshell
ra() { rm -rf "$tmp/ra.out"; (PATH="$stub/bin:$PATH" STUB_API="$stub/api" PMX_REPO=test/provimux; export PATH STUB_API PMX_REPO; run_artifact "$@" "$tmp/ra.out") >/dev/null 2>&1 && echo ok || echo refused; }
ra_meta
expect "the producing job's id and digest: downloaded" ok "$(ra 77 601 formula "$ra_d")"
if [[ -s "$tmp/ra.out/provimux.rb" ]]; then ok "  ... and unpacked"; else bad "  ... and unpacked"; fi
expect "an artifact of another run: refused" refused "$(ra 78 601 formula "$ra_d")"
expect "another name: refused" refused "$(ra 77 601 release "$ra_d")"
expect "another digest than the producing job's: refused" refused "$(ra 77 601 formula "$(printf '%064d' 0)")"
expect "no id (the job uploaded nothing): refused" refused "$(ra 77 '' formula "$ra_d")"
ra_meta '.expired = true'
expect "expired: refused" refused "$(ra 77 601 formula "$ra_d")"
ra_meta; printf 'other' >"$stub/api/repos_test_provimux_actions_artifacts_601_zip.json"
expect "the zip downloaded is not that digest (replaced bytes): refused" refused "$(ra 77 601 formula "$ra_d")"
cp "$ra_zip/a.zip" "$stub/api/repos_test_provimux_actions_artifacts_601_zip.json"

echo "# provimux-release.yml: tap-check downloads the formula by its id and digest"
sed -n '/- name: The formula artifact, by id$/,/^      - uses:/p' "$rwf" | sed -n '/^        run: |$/,$p' | sed '1d; $d; s/^          //' >"$tmp/formula-step.sh"
contains "the step's lines found in the workflow" "$tmp/formula-step.sh" "run_artifact"
fstep() { # fstep DIGEST: the step, in a checkout; the formula in $tmp/rt/formula
  rm -rf "$tmp/rt"
  (cd "$here/../.." && env PATH="$stub/bin:$PATH" STUB_API="$stub/api" PMX_REPO=test/provimux PMX_RUN_ID=77 ID=601 DIGEST="$1" RUNNER_TEMP="$tmp/rt" \
    bash -e "$tmp/formula-step.sh") >/dev/null 2>&1 && echo ok || echo refused
}
expect "the formula job's id and digest: downloaded" ok "$(fstep "$ra_d")"
if [[ -s "$tmp/rt/formula/provimux.rb" ]]; then ok "  ... and unpacked where the next step reads it"; else bad "  ... and unpacked where the next step reads it"; fi
expect "another digest: the step fails" refused "$(fstep "$(printf '%064d' 0)")"

# --- tap.sh: the Homebrew tap, prepared without a token ------------------------------------------
echo "# tap.sh: release, verify, prepare (only to the latest release)"
tapd="$tmp/tapfx"; rm -rf "$tapd"; mkdir -p "$tapd/assets"
# The release v1.3.0-pmx.1: every expected asset, checksums.txt, digests in the API.
TV=1.3.0-pmx.1
: >"$tapd/checksums.txt"
for f in $(expected_assets "$TV"); do
  [[ "$f" == checksums.txt ]] && continue
  echo "archive $f" >"$tapd/assets/$f"
  printf '%s  %s\n' "$(sha256_of "$tapd/assets/$f")" "$f" >>"$tapd/checksums.txt"
done
cp "$tapd/checksums.txt" "$stub/api/repos_test_provimux_releases_assets_900001.json"
tap_release() { # [JQ]: the release JSON of v$TV (JQ edits it)
  { for f in $(expected_assets "$TV"); do
      if [[ "$f" == checksums.txt ]]; then jq -n --arg d "sha256:$(sha256_of "$tapd/checksums.txt")" '{id: 900001, name: "checksums.txt", state: "uploaded", digest: $d}'
      else jq -n --arg n "$f" --arg d "sha256:$(sha256_of "$tapd/assets/$f")" '{id: 900002, name: $n, state: "uploaded", digest: $d}'; fi
    done; } | jq -s '{id: 77001, tag_name: "v'"$TV"'", draft: false, prerelease: false, immutable: true, published_at: "2026-11-19T00:00:00Z", assets: .}' | jq "${1:-.}" \
    >"$stub/api/repos_test_provimux_releases_tags_v$TV.json"
}
# The tap: a formula at 1.2.0-pmx.1 with two archive URLs.
tapr="$tmp/tap.git"; rm -rf "$tapr" "$tmp/tapw"; git init -q --bare -b main "$tapr"; git init -q -b main "$tmp/tapw"
mkdir -p "$tmp/tapw/Formula"
cat >"$tmp/tapw/Formula/provimux.rb" <<'RB'
class Provimux < Formula
  desc "test"
  version "1.2.0-pmx.1"
  on_macos do
    url "https://github.com/ngvoicu/provimux/releases/download/v1.2.0-pmx.1/provimux_1.2.0-pmx.1_darwin_aarch64.tar.gz"
    sha256 "0000000000000000000000000000000000000000000000000000000000000000"
  end
  on_linux do
    url "https://github.com/ngvoicu/provimux/releases/download/v1.2.0-pmx.1/provimux_1.2.0-pmx.1_linux_amd64.tar.gz"
    sha256 "1111111111111111111111111111111111111111111111111111111111111111"
  end
end
RB
(cd "$tmp/tapw" && git add -A && git commit -q -m tap && git push -q "$tapr" HEAD:main)
tapsh() { (cd "$tmp" && env PATH="$stub/bin:$PATH" STUB_API="$stub/api" PMX_REPO=test/provimux PMX_TAP_URL="$tapr" "$@") >"$tmp/tap.out" 2>"$tmp/tap.err" && echo ok || echo refused; }
tap_release
expect "release published, immutable, digests = checksums.txt: ok" ok "$(tapsh bash "$here/tap.sh" release "v$TV" "$tmp/tr")"
tap_release '.immutable = false'
expect "release not immutable: refused" refused "$(tapsh bash "$here/tap.sh" release "v$TV" "$tmp/tr")"
tap_release '.assets[1].digest = "sha256:'"$(printf '%064d' 0)"'"'
expect "an archive's digest is not checksums.txt's: refused" refused "$(tapsh bash "$here/tap.sh" release "v$TV" "$tmp/tr")"
tap_release 'del(.assets[2])'
expect "an asset missing: refused" refused "$(tapsh bash "$here/tap.sh" release "v$TV" "$tmp/tr")"
tap_release '.assets[0].digest = null'
expect "an asset without a digest: refused" refused "$(tapsh bash "$here/tap.sh" release "v$TV" "$tmp/tr")"
tap_release
# tlatest JSON|none: GitHub's "latest" release answer. v$TV is the newest release.
tlatest() { if [[ "$1" == none ]]; then rm -f "$stub/api/repos_test_provimux_releases_latest.json"; else printf '%s\n' "$1" >"$stub/api/repos_test_provimux_releases_latest.json"; fi; }
tlatest '{"tag_name": "v'"$TV"'"}'
rm -rf "$tmp/tp"
expect "prepare 1.2.0 -> $TV (formula from update-formula.sh): ok" ok "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp")"
contains "  ... action push" "$tmp/tap.out" "action=push"
contains "  ... the lease is the tap's main as read" "$tmp/tap.out" "lease=refs/heads/main:$(git --git-dir="$tapr" rev-parse main)"
if git --git-dir="$tmp/tp/tap/.git" show HEAD:Formula/provimux.rb | grep -qF "version \"$TV\""; then ok "  ... committed the new version locally"; else bad "  ... committed the new version locally"; fi
expect "  ... and pushed nothing" "$(cd "$tmp/tapw" && git rev-parse HEAD)" "$(git --git-dir="$tapr" rev-parse main)"
# verify on its own
sed -n 's/^.*$/&/p' "$tmp/tp/tap/Formula/provimux.rb" >"$tmp/new.rb"
expect "verify: the prepared formula: ok" ok "$(tapsh bash "$here/tap.sh" verify "$TV" "$tmp/tp/release/checksums.txt" "$tmp/tapw/Formula/provimux.rb" "$tmp/new.rb")"
sed 's/desc "test"/desc "other"/' "$tmp/new.rb" >"$tmp/bad.rb"
expect "verify: another line changed: refused" refused "$(tapsh bash "$here/tap.sh" verify "$TV" "$tmp/tp/release/checksums.txt" "$tmp/tapw/Formula/provimux.rb" "$tmp/bad.rb")"
awk '/sha256/ && !d {sub(/"[0-9a-f]*"/, "\"'"$(printf '%064d' 7)"'\""); d = 1} {print}' "$tmp/new.rb" >"$tmp/bad.rb"
expect "verify: a sha256 not checksums.txt's: refused" refused "$(tapsh bash "$here/tap.sh" verify "$TV" "$tmp/tp/release/checksums.txt" "$tmp/tapw/Formula/provimux.rb" "$tmp/bad.rb")"
sed "s/version \"$TV\"/version \"9.9.9-pmx.1\"/" "$tmp/new.rb" >"$tmp/bad.rb"
expect "verify: another version: refused" refused "$(tapsh bash "$here/tap.sh" verify "$TV" "$tmp/tp/release/checksums.txt" "$tmp/tapw/Formula/provimux.rb" "$tmp/bad.rb")"
# update-formula.sh accepts a line between an archive URL and its sha256; verify does not.
(cd "$tmp/tapw" && awk '{print} /^ *url / {print "    # a note"}' Formula/provimux.rb >x.rb && mv x.rb Formula/provimux.rb && git commit -qam note && git push -q "$tapr" HEAD:main)
expect "prepare: the updated formula does not pass verify: refused" refused "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp")"
contains "  ... says so" "$tmp/tap.err" "changes more than the version, url and sha256 lines"
(cd "$tmp/tapw" && git reset -q --hard HEAD~1 && git push -q -f "$tapr" HEAD:main)
# The tap moves only to GitHub's latest release, read strictly.
tlatest 'HTTP 503'
expect "latest unreadable (503): prepare stops" refused "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp")"
tlatest none
expect "no latest (404): prepare stops" refused "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp")"
tlatest '{"tag_name": "v1.3.0"}'
expect "latest is not a -pmx tag: prepare stops" refused "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp")"
tlatest '{"tag_name": "v1.2.0-pmx.1"}'
expect "the tag is newer than latest (latest not moved yet): prepare stops" refused "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp")"
tlatest '{"tag_name": "v'"$TV"'"}'
# A tap at a higher version than the newest release: reported, never "ok" or "none".
(cd "$tmp/tapw" && sed -i.bak 's/version "1.2.0-pmx.1"/version "1.9.0-pmx.1"/' Formula/provimux.rb && rm -f Formula/provimux.rb.bak && git commit -qam newer && git push -q "$tapr" HEAD:main)
expect "the tap is at a higher version than the newest release: prepare refuses" refused "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp")"
contains "  ... says so" "$tmp/tap.err" "higher than the newest release $TV"
expect "  ... tap.sh check: wrong, not ok" refused "$(tapsh bash "$here/tap.sh" check "v$TV" "$tmp/tc")"
contains "  ... says so" "$tmp/tap.out" "wrong: the tap is at '1.9.0-pmx.1', not the newest release $TV"

echo "# tap.sh: the same version with other bytes is repaired, never \"none\"; tap.sh check"
# settap VERSION [SHA0]: the tap's formula at VERSION; the first sha256 SHA0 (default: the release's).
settap() {
  cp "$tmp/tapw/Formula/provimux.rb" "$tmp/tapw/Formula/old.rb" 2>/dev/null || true
  sed -E "s/(provimux_|v)1\.[0-9]+\.0-pmx\.1/\11.2.0-pmx.1/g; s/version \"[^\"]*\"/version \"1.2.0-pmx.1\"/" "$tmp/tapw/Formula/old.rb" >"$tmp/tapw/Formula/provimux.rb"
  rm -f "$tmp/tapw/Formula/old.rb"
  if [[ "$1" != 1.2.0-pmx.1 ]]; then
    bash "$here/update-formula.sh" "$1" "$tapd/checksums.txt" "$tmp/tapw/Formula/provimux.rb" >/dev/null 2>&1 || {
      sed -i.bak "s/version \"1.2.0-pmx.1\"/version \"$1\"/" "$tmp/tapw/Formula/provimux.rb"; rm -f "$tmp/tapw/Formula/provimux.rb.bak"; }
  fi
  if [[ -n "${2:-}" ]]; then
    awk -v z="$2" '/sha256/ && !d {sub(/"[0-9a-f]*"/, "\"" z "\""); d = 1} {print}' "$tmp/tapw/Formula/provimux.rb" >"$tmp/x.rb" && mv "$tmp/x.rb" "$tmp/tapw/Formula/provimux.rb"
  fi
  (cd "$tmp/tapw" && git add -A && git commit -q -m "tap $1" --allow-empty && git push -q -f "$tapr" HEAD:main)
}
wrong="$(printf '%064d' 5)"
settap "$TV" "$wrong"
rm -rf "$tmp/tp2"
expect "tap at $TV with a wrong sha256, formula from the release (owner's path): ok" ok "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp2")"
contains "  ... action push (repair), not none" "$tmp/tap.out" "action=push"
contains "  ... says it repairs" "$tmp/tap.err" "repairing it"
if git --git-dir="$tmp/tp2/tap/.git" show HEAD:Formula/provimux.rb | grep -qF "$wrong"; then bad "  ... the commit has the release's sha256"; else ok "  ... the commit has the release's sha256"; fi
expect "tap.sh check: the tap at $TV with a wrong sha256: wrong" refused "$(tapsh bash "$here/tap.sh" check "v$TV" "$tmp/tc")"
contains "  ... says so" "$tmp/tap.out" "wrong: the tap is at $TV but its urls or sha256 are not the release's"
settap "$TV"
expect "tap at $TV with the release's formula: prepare does nothing" ok "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp2")"
contains "  ... action none" "$tmp/tap.out" "action=none"
expect "tap.sh check: the tap serves $TV: ok" ok "$(tapsh bash "$here/tap.sh" check "v$TV" "$tmp/tc")"
settap 1.2.0-pmx.1
expect "tap.sh check: the tap at an older version: wrong" refused "$(tapsh bash "$here/tap.sh" check "v$TV" "$tmp/tc")"
settap 1.9.0-pmx.1 "$wrong"
expect "tap.sh check: a higher version with a wrong sha256: wrong, never ok" refused "$(tapsh bash "$here/tap.sh" check "v$TV" "$tmp/tc")"
lacks "  ... not ok" "$tmp/tap.out" "ok:"

echo "# tap.sh: a superseded release (-pmx.1 after -pmx.2 became latest) never moves the tap"
settap "$TV" "$wrong"
tlatest '{"tag_name": "v1.3.0-pmx.2"}'
rm -rf "$tmp/tp3"
expect "the owner's path (publish.sh --tap v$TV): ok, nothing to do" ok "$(tapsh bash "$here/tap.sh" prepare "v$TV" "$tmp/tp3")"
contains "  ... action none" "$tmp/tap.out" "action=none"
lacks "  ... no push" "$tmp/tap.out" "action=push"
contains "  ... says superseded, tap left alone" "$tmp/tap.err" "v$TV is superseded by v1.3.0-pmx.2; tap left alone"
if [[ -e "$tmp/tp3/tap" ]]; then bad "  ... nothing cloned or committed"; else ok "  ... nothing cloned or committed"; fi
settap "$TV"
expect "tap.sh check of the superseded tag, even with the tap byte-identical to it: wrong" refused "$(tapsh bash "$here/tap.sh" check "v$TV" "$tmp/tc")"
contains "  ... names the newest" "$tmp/tap.out" "is not the newest release (v1.3.0-pmx.2)"
tlatest '{"tag_name": "v'"$TV"'"}'

# --- provimux-release.yml: provenance (the owner's commit status) and release-latest ----------------
# inline NAME: the lines of the release workflow between "# >>> NAME" and "# <<< NAME".
inline() { sed -n "/^ *# >>> $1\$/,/^ *# <<< $1\$/p" "$rwf" | sed 's/^          //' >"$tmp/$1.sh"; [[ "$(grep -c '' "$tmp/$1.sh")" -gt 10 ]]; }
echo "# provimux-release.yml: provenance (commit status by the owner)"
if inline provenance; then ok "provenance lines found in the workflow"; else bad "provenance lines found in the workflow"; fi
mkdir -p "$stub/gitbin2"
cat >"$stub/gitbin2/git" <<'EOF'
#!/usr/bin/env bash
[ "$1" = ls-remote ] || exit 1
printf '%s\trefs/tags/%s\n' "$STUB_TAGSHA" "$TAG"
EOF
chmod +x "$stub/gitbin2/git"
# statuses JSON...: the commit statuses of $pmx_sha.
statuses() { jq -s '.' <<<"$*" >"$stub/api/repos_test_provimux_commits_${pmx_sha}_statuses_per_page_100.json"; }
st() { jq -nc --arg c "$1" --arg s "$2" --arg l "$3" --arg t "$4" --argjson id "$5" '{id: $id, context: $c, state: $s, creator: {login: $l, type: $t}}'; }
prov() {
  env PATH="$stub/gitbin2:$stub/bin:$PATH" STUB_API="$stub/api" GH_REPO=test/provimux OWNER=ngvoicu TAG=v1.3.0-pmx.1 SHA="$pmx_sha" \
    STUB_TAGSHA="$pmx_sha" GITHUB_REF=refs/tags/v1.3.0-pmx.1 GITHUB_STEP_SUMMARY=/dev/null PMX_NO_WAIT=1 "$@" \
    bash "$tmp/provenance.sh" >"$tmp/prov.out" 2>&1 && echo pass || echo refused
}
statuses "$(st provimux-release/v1.3.0-pmx.1 success ngvoicu User 1)"
expect "the owner's success status for this tag: released" pass "$(prov env)"
statuses "$(st provimux-release/v1.3.0-pmx.1 success github-actions[bot] Bot 1)"
expect "the same status by github-actions[bot] (GITHUB_TOKEN of any workflow): refused" refused "$(prov env)"
statuses "$(st provimux-release/v1.3.0-pmx.1 success ngvoicu User 1)" "$(st provimux-release/v1.3.0-pmx.1 failure ngvoicu User 2)"
expect "the owner's newest status is failure: refused" refused "$(prov env)"
statuses "$(st provimux-release/v1.3.0-pmx.2 success ngvoicu User 1)"
expect "a status for another tag only: refused" refused "$(prov env)"
contains "  ... says there is none" "$tmp/prov.out" "has no commit status provimux-release/v1.3.0-pmx.1"
statuses "$(st provimux-release/v1.3.0-pmx.1 success ngvoicu User 1)"
expect "the tag on the remote is another commit: refused" refused "$(prov STUB_TAGSHA="$other_sha")"
echo 'HTTP 503' >"$stub/api/repos_test_provimux_commits_${pmx_sha}_statuses_per_page_100.json"
expect "the statuses cannot be read: refused, as a read error" refused "$(prov env)"
contains "  ... says it cannot read them (not 'none')" "$tmp/prov.out" "cannot read the commit statuses"

echo "# provimux-release.yml: release-latest promotes only its own release"
if inline latest; then ok "latest lines found in the workflow"; else bad "latest lines found in the workflow"; fi
rel() { jq -n --argjson id "$1" --arg t "$2" '{id: $id, tag_name: $t, draft: false, prerelease: false, immutable: true}' | jq "${3:-.}" >"$stub/api/repos_test_provimux_releases_$1.json"; }
latest() { if [[ "$1" == none ]]; then rm -f "$stub/api/repos_test_provimux_releases_latest.json"; else printf '%s\n' "$1" >"$stub/api/repos_test_provimux_releases_latest.json"; fi; }
lrun() {
  : >"$stub/calls.log"
  env PATH="$stub/bin:$PATH" STUB_API="$stub/api" GH_REPO=test/provimux "$@" bash "$tmp/latest.sh" >"$tmp/latest.out" 2>&1 && echo pass || echo refused
}
rel 301 v1.3.0-pmx.1; rel 299 v1.2.0-pmx.1
latest '{"tag_name": "v1.2.0-pmx.1"}'
expect "latest is older: this run's release 301 is promoted" pass "$(lrun TAG=v1.3.0-pmx.1 ID=301)"
contains "  ... by its own id" "$stub/calls.log" "PATCH repos/test/provimux/releases/301"
latest '{"tag_name": "v1.3.0-pmx.1"}'
expect "an older run (v1.2.0-pmx.1) while latest is newer: left as it is" pass "$(lrun TAG=v1.2.0-pmx.1 ID=299)"
if [[ -s "$stub/calls.log" ]]; then bad "  ... and nothing written"; else ok "  ... and nothing written"; fi
latest none
expect "no latest yet (404): promoted" pass "$(lrun TAG=v1.2.0-pmx.1 ID=299)"
latest 'HTTP 503'
expect "latest unreadable (503): stops" refused "$(lrun TAG=v1.3.0-pmx.1 ID=301)"
if [[ -s "$stub/calls.log" ]]; then bad "  ... and nothing written"; else ok "  ... and nothing written"; fi
latest '{}'
expect "latest answers 200 without a tag: stops" refused "$(lrun TAG=v1.3.0-pmx.1 ID=301)"
latest '{"tag_name": "v1.2.0-pmx.1"}'
expect "the id is another tag's release: refused (never another release)" refused "$(lrun TAG=v1.3.0-pmx.1 ID=299)"
rel 301 v1.3.0-pmx.1 '.immutable = false'
expect "this run's release is not immutable: refused" refused "$(lrun TAG=v1.3.0-pmx.1 ID=301)"
rel 301 v1.3.0-pmx.1
cp "$stub/api/repos_test_provimux_releases_299.json" "$tmp/r299"; rel 301 v1.3.0-pmx.1
# From here the PATCH changes nothing by itself: the read-back shows what the test puts there.
# shellcheck disable=SC2016 # literal text for sed
sed -i.bak 's|cp "\$f" "\$(dirname|true "$(dirname|' "$stub/bin/gh" && rm -f "$stub/bin/gh.bak"
# A stub sleep: records each wait in $STUB_SLEEPS and runs $STUB_ON_SLEEP (the write becoming
# visible), without waiting.
mkdir -p "$stub/sleepbin"
# shellcheck disable=SC2016 # expanded by the stub
printf '#!/bin/sh\necho "$1" >>"$STUB_SLEEPS"\n[ -z "$STUB_ON_SLEEP" ] || sh -c "$STUB_ON_SLEEP"\n' >"$stub/sleepbin/sleep"
chmod +x "$stub/sleepbin/sleep"
sleeps() { tr '\n' ' ' <"$tmp/sleeps" | sed 's/ $//'; }
lwait() { : >"$tmp/sleeps"; lrun PATH="$stub/sleepbin:$stub/bin:$PATH" STUB_SLEEPS="$tmp/sleeps" "$@"; }
lf="$stub/api/repos_test_provimux_releases_latest.json"
latest '{"tag_name": "v1.2.0-pmx.1"}'
expect "latest still reads as before the change: read again, then fails" refused "$(lwait TAG=v1.3.0-pmx.1 ID=301)"
expect "  ... 6 reads, 2 4 8 16 32 s apart" "2 4 8 16 32" "$(sleeps)"
contains "  ... says what it reads" "$tmp/latest.out" "reads back as 'v1.2.0-pmx.1'"
expect "latest shows the change after the first wait: promoted" pass \
  "$(lwait TAG=v1.3.0-pmx.1 ID=301 STUB_ON_SLEEP="echo '{\"tag_name\": \"v1.3.0-pmx.1\"}' >'$lf'")"
expect "  ... after one wait" "2" "$(sleeps)"
latest none
expect "no latest before: a 404 right after the change is read again; promoted" pass \
  "$(lwait TAG=v1.2.0-pmx.1 ID=299 STUB_ON_SLEEP="echo '{\"tag_name\": \"v1.2.0-pmx.1\"}' >'$lf'")"
expect "  ... after one wait" "2" "$(sleeps)"
latest '{"tag_name": "v1.2.0-pmx.1"}'
expect "latest then reads as a third release: fails at that read" refused \
  "$(lwait TAG=v1.3.0-pmx.1 ID=301 STUB_ON_SLEEP="echo '{\"tag_name\": \"v1.1.0-pmx.1\"}' >'$lf'")"
expect "  ... no further wait" "2" "$(sleeps)"
contains "  ... says what it reads" "$tmp/latest.out" "reads back as 'v1.1.0-pmx.1'"
latest '{"tag_name": "v1.2.0-pmx.1"}'

echo "# provimux-release.yml: publish-release reads the published release back"
if inline published; then ok "published lines found in the workflow"; else bad "published lines found in the workflow"; fi
pf="$stub/api/repos_test_provimux_releases_tags_v1.3.0-pmx.1.json"
pubrel() { jq -n --argjson d "$1" --argjson i "$2" '{id: 301, draft: $d, prerelease: false, immutable: $i, assets: []}'; }
prun() { # prun [ENV...]: the published lines with the stub gh and sleep; pub in $tmp/pub-rb.out
  : >"$tmp/sleeps"
  # shellcheck disable=SC2016 # expanded by the harness shell
  env PATH="$stub/sleepbin:$stub/bin:$PATH" STUB_API="$stub/api" STUB_SLEEPS="$tmp/sleeps" GH_REPO=test/provimux TAG=v1.3.0-pmx.1 "$@" \
    bash -c 'set -euo pipefail; fail() { echo "::error::$*"; exit 1; }; . "$1"; jq -c ".[0] | {draft, immutable}" <<<"$pub"' _ "$tmp/published.sh" \
    >"$tmp/pub-rb.out" 2>&1 && echo pass || echo failed
}
pubrel false true >"$pf"
expect "published and immutable at the first read: no wait" pass "$(prun)"
expect "  ... no wait" "" "$(sleeps)"
rm -f "$pf"
expect "not found by its tag (404) right after publishing, found after a wait: ok" pass "$(prun STUB_ON_SLEEP="jq -n '{id: 301, draft: false, prerelease: false, immutable: true, assets: []}' >'$pf'")"
expect "  ... after one wait" "2" "$(sleeps)"
pubrel true false >"$pf"
expect "still a draft right after publishing, published after a wait: ok" pass "$(prun STUB_ON_SLEEP="jq -n '{id: 301, draft: false, prerelease: false, immutable: true, assets: []}' >'$pf'")"
expect "  ... after one wait" "2" "$(sleeps)"
rm -f "$pf"
expect "never found by its tag: fails after 6 reads" failed "$(prun)"
expect "  ... 2 4 8 16 32 s apart" "2 4 8 16 32" "$(sleeps)"
contains "  ... says so" "$tmp/pub-rb.out" "not found by its tag after publishing it"
echo 'HTTP 503' >"$pf"
expect "the release cannot be read (503): fails at once" failed "$(prun)"
expect "  ... no wait" "" "$(sleeps)"
pubrel false false >"$pf"
expect "published but never immutable: read 6 times, the check after it refuses" pass "$(prun)"
contains "  ... hands on immutable=false" "$tmp/pub-rb.out" '"immutable":false'
expect "  ... 2 4 8 16 32 s apart" "2 4 8 16 32" "$(sleeps)"
rm -f "$pf"

echo "# provimux-release.yml: image-push reads a manifest back (put_manifest), no registry"
if inline readback; then ok "readback lines found in the workflow"; else bad "readback lines found in the workflow"; fi
# A stub curl for a registry: a PUT stores the body's digest under its ref; a HEAD answers
# 404 for the first $REG/lag reads after the PUT, then 200 with the stored digest ($REG/wrong
# instead when it exists); $REG/err makes every HEAD a 500. Requests are logged in $REG/log.
reg="$tmp/reg"; mkdir -p "$stub/regbin"
cat >"$stub/regbin/curl" <<'EOF'
#!/usr/bin/env bash
m=GET head='' hdr='' data='' url=''
while [ $# -gt 0 ]; do
  case "$1" in -I) head=1 ;; -X) m=$2; shift ;; -D) hdr=$2; shift ;; --data-binary) data=${2#@}; shift ;; -o | -H | -u | -w | -T) shift ;; http*) url=$1 ;; esac
  shift
done
ref=${url##*/manifests/}; f="$REG/m-$ref"
if [ "$m" = PUT ]; then
  echo "PUT $ref" >>"$REG/log"
  { sha256sum "$data" 2>/dev/null || shasum -a 256 "$data"; } | awk '{print "sha256:" $1}' >"$f"
  cp "$REG/lag" "$f.lag"; exit 0
fi
[ -n "$head" ] || exit 22
echo "HEAD $ref" >>"$REG/log"
if [ -f "$REG/err" ]; then printf 500; exit 0; fi
if [ ! -f "$f" ]; then printf 404; exit 0; fi
n=$(cat "$f.lag"); if [ "$n" -gt 0 ]; then echo $((n - 1)) >"$f.lag"; printf 404; exit 0; fi
printf 'HTTP/1.1 200 OK\r\nDocker-Content-Digest: %s\r\n\r\n' "$(cat "$REG/wrong" 2>/dev/null || cat "$f")" >"$hdr"
printf 200
EOF
chmod +x "$stub/regbin/curl"
# shellcheck disable=SC2016 # expanded by the harness shell
{ echo 'set -euo pipefail'; echo 'fail() { echo "::error::$*"; exit 1; }'
  echo 'name=test/provimux; api=http://registry.invalid/v2/test/provimux; accept=x'
  echo "auth=(-H 'Authorization: Bearer test')"
  command -v sha256sum >/dev/null 2>&1 || echo 'sha256sum() { shasum -a 256 "$@"; }'
  cat "$tmp/readback.sh"
  echo 'put_manifest "$1" "$2" application/vnd.oci.image.index.v1+json'; echo 'echo "ok: $1"'; } >"$tmp/rb-harness.sh"
echo '{"schemaVersion": 2}' >"$tmp/rb-index.json"
rb() { # rb LAG [wrong|err]: put_manifest 1.3.0-pmx.1 with LAG absent reads after the PUT
  rm -rf "$reg"; mkdir -p "$reg"; echo "$1" >"$reg/lag"; : >"$tmp/sleeps"
  case "${2:-}" in wrong) echo "sha256:$(printf '%064d' 0)" >"$reg/wrong" ;; err) : >"$reg/err" ;; esac
  env PATH="$stub/regbin:$stub/sleepbin:$PATH" REG="$reg" STUB_SLEEPS="$tmp/sleeps" \
    bash "$tmp/rb-harness.sh" 1.3.0-pmx.1 "$tmp/rb-index.json" >"$tmp/rb.out" 2>&1 && echo pass || echo failed
}
heads() { grep -c '^HEAD ' "$reg/log"; }
expect "the tag reads back at once: ok, no wait" pass "$(rb 0)"
expect "  ... one read, no wait" "1 " "$(heads) $(sleeps)"
expect "absent (404) twice right after the PUT, as ghcr.io did for 8.1.3-pmx.1: ok" pass "$(rb 2)"
expect "  ... 3 reads, waits 2 4" "3 2 4" "$(heads) $(sleeps)"
expect "never appears: fails after 6 reads" failed "$(rb 9)"
expect "  ... waits 2 4 8 16 32" "6 2 4 8 16 32" "$(heads) $(sleeps)"
contains "  ... says the tag never appeared" "$tmp/rb.out" "test/provimux:1.3.0-pmx.1 never appeared after the push"
expect "another digest after the PUT: fails at once" failed "$(rb 0 wrong)"
expect "  ... one read, no wait" "1 " "$(heads) $(sleeps)"
contains "  ... names both digests" "$tmp/rb.out" "is sha256:$(printf '%064d' 0) after the push, expected sha256:"
expect "another digest after an absent read: fails at that read" failed "$(rb 1 wrong)"
expect "  ... 2 reads, one wait" "2 2" "$(heads) $(sleeps)"
expect "the registry answers 500 to the read: fails at once" failed "$(rb 0 err)"
expect "  ... one read, no wait" "1 " "$(heads) $(sleeps)"
contains "  ... says HTTP 500" "$tmp/rb.out" "HTTP 500"

# --- the owner's steps: tap.sh still, publish.sh ----------------------------------------------------
echo "# tap.sh still: GitHub's latest again, right before a tap push"
tlatest '{"tag_name": "v'"$TV"'"}'
expect "latest is still the tag: ok" ok "$(tapsh bash "$here/tap.sh" still "v$TV")"
contains "  ... still=yes" "$tmp/tap.out" "still=yes"
tlatest '{"tag_name": "v1.3.0-pmx.2"}'
expect "a newer release became latest: ok (no push)" ok "$(tapsh bash "$here/tap.sh" still "v$TV")"
contains "  ... still=no" "$tmp/tap.out" "still=no"
contains "  ... superseded, tap left alone" "$tmp/tap.err" "v$TV is superseded by v1.3.0-pmx.2; tap left alone"
tlatest 'HTTP 503'
expect "latest unreadable: refused" refused "$(tapsh bash "$here/tap.sh" still "v$TV")"
tlatest '{"tag_name": "v1.2.0-pmx.1"}'
expect "latest went back to an older release: refused" refused "$(tapsh bash "$here/tap.sh" still "v$TV")"

echo "# publish.sh: --authorize and --tap"
# publish.sh and common.sh as shipped, beside a fake tap.sh ($FAKE_PREPARE is prepare's answer,
# "fail" a refusal), a git that only records a push ($FAKE_PUSH its exit status) and a gh
# that records its call; all calls in $tmp/pub.log.
fake="$tmp/fakepub"; mkdir -p "$fake/bin"
cp "$here/publish.sh" "$here/common.sh" "$fake/"
# shellcheck disable=SC2016 # expanded by the git wrapper
printf '#!/usr/bin/env bash\nfor a in "$@"; do [ "$a" = push ] && { echo "git $*" >>"$FAKE_LOG"; exit "${FAKE_PUSH:-0}"; }; done\nexec %q "$@"\n' "$(command -v git)" >"$fake/bin/git"
cat >"$fake/tap.sh" <<'EOS'
#!/usr/bin/env bash
echo "tap.sh $*" >>"$FAKE_LOG"
case "$1" in
  prepare) [ "$FAKE_PREPARE" != fail ] || exit 1; printf '%b\n' "$FAKE_PREPARE" ;;
  still) exec bash "$REAL_HERE/tap.sh" still "$2" ;;
esac
EOS
cat >"$fake/bin/gh" <<'EOS'
#!/usr/bin/env bash
echo "gh $*" >>"$FAKE_LOG"
exec "$STUB_GH" "$@"
EOS
chmod +x "$fake/bin/git" "$fake/bin/gh"
publish() { # publish ARG...: publish.sh; its output in $tmp/pub.out
  : >"$tmp/pub.log"
  env PATH="$fake/bin:$stub/bin:$PATH" STUB_GH="$stub/bin/gh" STUB_API="$stub/api" PMX_REPO=test/provimux REAL_HERE="$here" \
    FAKE_LOG="$tmp/pub.log" FAKE_PREPARE="${FAKE_PREPARE:-action=none}" bash "$fake/publish.sh" "$@" >"$tmp/pub.out" 2>&1 && echo "exit 0" || echo "exit $?"
}
echo '{"login": "test"}' >"$stub/api/user.json"
expect "--authorize as the repository owner: ok" "exit 0" "$(publish --authorize "v$TV" "$pmx_sha")"
contains "  ... the success status for exactly this tag, on the commit" "$tmp/pub.log" "gh api -X POST repos/test/provimux/statuses/$pmx_sha -f state=success -f context=provimux-release/v$TV "
expect "--authorize with a short commit id: refused" "exit 1" "$(publish --authorize "v$TV" "${pmx_sha:0:12}")"
expect "--authorize of a tag that is not v<base>-pmx.<n>: refused" "exit 1" "$(publish --authorize v1.3.0 "$pmx_sha")"
expect "  ... and nothing called" "" "$(cat "$tmp/pub.log")"
echo '{"login": "someone"}' >"$stub/api/user.json"
expect "--authorize as someone else: refused" "exit 1" "$(publish --authorize "v$TV" "$pmx_sha")"
contains "  ... says why" "$tmp/pub.out" "not the repository owner test"
lacks "  ... and no status set" "$tmp/pub.log" "statuses"
for args in "v1.3.0" "--authorize v$TV" "--tap" ""; do
  # shellcheck disable=SC2086 # split on purpose
  expect "publish.sh ${args:-without arguments}: the usage text" "exit 2" "$(publish $args)"
  expect "  ... and nothing called" "" "$(cat "$tmp/pub.log")"
done
prep="action=push\nrepo=$tmp/no-such.git\nlease=refs/heads/main:$pmx_sha\nref=$pmx_sha:refs/heads/main\nfrom=1.2.0-pmx.1"
tlatest '{"tag_name": "v1.3.0-pmx.2"}'
expect "--tap: latest moved after prepare: exit 0" "exit 0" "$(FAKE_PREPARE="$prep" publish --tap "v$TV")"
lacks "  ... no push" "$tmp/pub.log" "git "
contains "  ... superseded, tap left alone" "$tmp/pub.out" "superseded by v1.3.0-pmx.2; tap left alone"
tlatest '{"tag_name": "v'"$TV"'"}'
expect "--tap: latest unchanged: exit 0" "exit 0" "$(FAKE_PREPARE="$prep" publish --tap "v$TV")"
contains "  ... pushes with the lease on the tap's main" "$tmp/pub.log" "--force-with-lease=refs/heads/main:$pmx_sha"
expect "--tap: the tap has the formula already: exit 0" "exit 0" "$(publish --tap "v$TV")"
lacks "  ... no push" "$tmp/pub.log" "git "
# A failure: the tap's own issue, opened or commented on once per reason; no other issue.
issues="$stub/api/repos_test_provimux_issues_state_open_per_page_100.json"
echo '[{"number": 5, "title": "sync: v1.3.0 — release v1.3.0-pmx.1 failed, owner needed"}]' >"$issues"
expect "--tap: prepare refuses, no tap issue yet: exit 1" "exit 1" "$(FAKE_PREPARE=fail publish --tap "v$TV")"
contains "  ... opens the tap issue" "$tmp/pub.log" "gh issue create -R test/provimux --title homebrew tap: v$TV needs the owner"
contains "  ... which gives the owner's tap command" "$tmp/pub.log" "publish.sh --tap v$TV"
contains "  ... and the read-only check" "$tmp/pub.log" "tap.sh check v$TV"
contains "  ... and the reason" "$tmp/pub.log" "publish: the tap update for v$TV was refused"
lacks "  ... never the sync issue" "$tmp/pub.log" " 5 "
marker="$(grep -o '<!-- provimux-tap-issue [0-9a-f]* -->' "$tmp/pub.log")"
echo '[{"number": 5, "title": "sync: v1.3.0 — release v1.3.0-pmx.1 failed, owner needed"}, {"number": 9, "title": "homebrew tap: v'"$TV"' needs the owner"}]' >"$issues"
expect "--tap: the push fails, the tap issue open: exit 1" "exit 1" "$(FAKE_PREPARE="$prep" FAKE_PUSH=1 publish --tap "v$TV")"
contains "  ... comments on it" "$tmp/pub.log" "gh issue comment 9 -R test/provimux"
contains "  ... with the reason" "$tmp/pub.log" "publish: the push of v$TV to ngvoicu/homebrew-tap failed"
lacks "  ... not retitled" "$tmp/pub.log" "issue edit"
lacks "  ... not closed" "$tmp/pub.log" "issue close"
jq -n --arg b "$marker" '{body: $b}' >"$stub/api/repos_test_provimux_issues_9.json"
expect "--tap: prepare refuses again for the same reason: exit 1" "exit 1" "$(FAKE_PREPARE=fail publish --tap "v$TV")"
lacks "  ... no second comment" "$tmp/pub.log" "issue comment"
echo '[]' >"$issues"

echo "# provimux-release.yml: a failed tap-check opens the tap issue too"
if inline report; then ok "report lines found in the workflow"; else bad "report lines found in the workflow"; fi
rrep() { # rrep FAILED-JOB [jobs-api-503]: the report step with that job failed (needs.tap-check.result
  # follows it); with a second argument the jobs API answers 503. The gh issue commands in $stub/issue.log
  : >"$stub/issue.log"
  local jobs="$stub/api/repos_test_provimux_actions_runs_66_attempts_1_jobs_per_page_100.json" tcr=success
  if [[ $# -gt 1 ]]; then
    echo "HTTP 503" >"$jobs"
  else
    jq -n --arg j "$1" '{jobs: [{name: "formula", conclusion: "success"}, {name: $j, conclusion: "failure"}]}' >"$jobs"
  fi
  [[ "$1" != tap-check ]] || tcr=failure
  env PATH="$stub/bin:$PATH" STUB_API="$stub/api" GH_REPO=test/provimux TAG="v$TV" SHA="$pmx_sha" RUN_URL=https://example.invalid/run \
    ATTEMPT=1 GITHUB_RUN_ID=66 TAP_CHECK_RESULT="$tcr" bash "$tmp/report.sh" >"$tmp/rrep.out" 2>&1 && echo "exit 0" || echo "exit $?"
}
expect "tap-check failed: the report step runs" "exit 0" "$(rrep tap-check)"
contains "  ... the sync issue" "$stub/issue.log" "issue create -R test/provimux --title sync: v1.3.0 — release v$TV failed, owner needed"
contains "  ... and the tap issue" "$stub/issue.log" "issue create -R test/provimux --title homebrew tap: v$TV needs the owner"
echo '[{"number": 31, "title": "homebrew tap: v'"$TV"' needs the owner"}]' >"$stub/api/repos_test_provimux_issues_state_open_per_page_100.json"
rrep tap-check >/dev/null
contains "tap-check failed, the tap issue open: commented on" "$stub/issue.log" "issue comment 31 "
lacks "  ... never retitled or closed" "$stub/issue.log" "issue edit 31"
echo '[]' >"$stub/api/repos_test_provimux_issues_state_open_per_page_100.json"
expect "another job failed: the report step runs" "exit 0" "$(rrep image-push)"
lacks "  ... no tap issue" "$stub/issue.log" "homebrew tap:"
expect "tap-check failed and the jobs API answers 503: the report step runs" "exit 0" "$(rrep tap-check 503)"
contains "  ... the sync issue, without the job list" "$stub/issue.log" "issue create -R test/provimux --title sync: v1.3.0 — release v$TV failed, owner needed"
contains "  ... and still the tap issue (from needs.tap-check.result)" "$stub/issue.log" "issue create -R test/provimux --title homebrew tap: v$TV needs the owner"
expect "another job failed and the jobs API answers 503: the report step runs" "exit 0" "$(rrep image-push 503)"
lacks "  ... no tap issue" "$stub/issue.log" "homebrew tap:"

# --- the README commit (guard.sh rule 5; design/root-readme.md) ---------------------------------------
# ru: an upstream with README.md, README_CN.md, README_JA.md, LICENSE and patch.txt at v1.0.0.
# rp: the stack on it: an owner patch (P), a layer commit (L1), the README commit (R), a layer
# commit that edits the pointer (E), a layer commit (L2).
echo "# guard.sh rule 5: the README commit (on git objects only)"
ru="$tmp/ru"
git init -q -b main "$ru"
(
  cd "$ru"
  echo en >README.md; echo cn >README_CN.md; echo ja >README_JA.md
  echo 'MIT' >LICENSE; echo p0 >patch.txt
  git add -A && git commit -q -m v1 && git tag v1.0.0
)
rp="$tmp/rp"
git clone -q "$ru" "$rp"
pointer='# Provimux

A pointer (fixture).
Its README is .github/README.md.
'
(
  cd "$rp"
  git checkout -q --detach v1.0.0
  echo p1 >patch.txt && git commit -q -am 'owner patch'
  echo l1 >layer1.txt
  git add -A && git commit -q -m 'layer one' -m 'Provimux-Layer: branding'
  printf '%s' "$pointer" >README.md && git rm -q README_CN.md README_JA.md
  git add -A && git commit -q -m 'docs(provimux): root README points to the Provimux README' -m 'Provimux-Layer: branding
Provimux-Readme: root'
  sed -i.bak '1s/.*/# Provimux, edited/' README.md && rm -f README.md.bak
  git commit -q -am 'edit the pointer' -m 'Provimux-Layer: branding'
  echo l2 >layer2.txt && git add -A && git commit -q -m 'layer two' -m 'Provimux-Layer: branding'
  git branch -q -f main HEAD && git checkout -q main
)
rg() { git -C "$rp" "$@"; }
OB="$(rg rev-parse 'v1.0.0^{commit}')"
OM="$(rg rev-parse main)"
P="$(rg rev-parse main~4)" L1="$(rg rev-parse main~3)" R="$(rg rev-parse main~2)" E="$(rg rev-parse main~1)" L2="$OM"
bw="$tmp/bw"
rg worktree add -q --detach "$bw" "$OB"
bg() { git -C "$bw" "$@"; }
# build BASE STEP...: a candidate on BASE in the worktree $bw; prints its tip. A STEP is
# "pick:<commit>" (cherry-pick) or a shell command run in $bw.
build() {
  local s
  # Forced: a commit with both README.md and readme.md leaves a case-insensitive work tree dirty.
  bg checkout -q -f --detach "$1"; bg clean -q -f -d; shift
  for s in "$@"; do
    case "$s" in
      pick:*) bg cherry-pick --allow-empty "${s#pick:}" >/dev/null ;;
      *) (cd "$bw" && eval "$s") ;;
    esac
  done
  bg rev-parse HEAD
}
etree="$(rg hash-object -t tree -w /dev/null)"
# mkreadme PARENT TREE: a commit of TREE on PARENT with R's author line and message.
mkreadme() {
  (cd "$bw" && GIT_AUTHOR_NAME="$(git log -1 --format=%an "$R")" GIT_AUTHOR_EMAIL="$(git log -1 --format=%ae "$R")" \
    GIT_AUTHOR_DATE="$(git log -1 --format=%ad --date=raw "$R")" git commit-tree "$2" -p "$1" -F <(git cat-file commit "$R" | sed '1,/^$/d'))
}
# treewith TREE LINE...: TREE with the root entries given (ls-tree lines) added or replacing those of that name.
treewith() {
  local t=$1 l n x; shift
  { rg ls-tree "$t" | while IFS= read -r l; do
      n="${l#*$'\t'}"; for x in "$@"; do [[ "${x#*$'\t'}" == "$n" ]] && continue 2; done; printf '%s\n' "$l"; done
    printf '%s\n' "$@"; } | rg mktree
}
if grep -qE '^require_readme=1$' "$here/guard.sh"; then ok "guard.sh requires the README commit (require_readme=1)"; else bad "guard.sh requires the README commit (require_readme=1)"; fi
gbare="$tmp/rguard.git"
git init -q --bare "$gbare"
(cd "$rp/.git/objects" && pwd) >"$gbare/objects/info/alternates"
# Both values of the switch, explicitly, whatever the shipped guard.sh says.
sed 's/^require_readme=[01]$/require_readme=0/' "$here/guard.sh" >"$tmp/guard-req0.sh"
sed 's/^require_readme=[01]$/require_readme=1/' "$here/guard.sh" >"$tmp/guard-req.sh"
# gd COMMIT [GUARD]: the guard on a bare repository whose HEAD is COMMIT; pass | fail, output in $tmp/gd.out
gd() {
  git --git-dir="$gbare" update-ref --no-deref HEAD "$1"
  (cd "$tmp" && GIT_DIR="$gbare" PMX_UPSTREAM="$ru" bash "${2:-$here/guard.sh}") >"$tmp/gd.out" 2>&1 && echo pass || echo fail
}
expect "the stack with the README commit: passes" pass "$(gd "$OM")"
expect "  ... also with require_readme=1" pass "$(gd "$OM" "$tmp/guard-req.sh")"
expect "two README commits: fails" fail "$(gd "$(build "$OM" 'echo z >z.txt && git add z.txt && git commit -q -m another -m "Provimux-Layer: branding
Provimux-Readme: root"')")"
contains "  ... says so" "$tmp/gd.out" "There are 2 README commits"
# shellcheck disable=SC2016 # run by build in the work tree
nlt="$(build "$OB" pick:"$P" pick:"$L1" 'printf "%s" "$pointer" >README.md; git rm -q README_CN.md README_JA.md; git add -A; git commit -q -m readme -m "Provimux-Readme: root"' pick:"$E" pick:"$L2")"
expect "a README commit without the layer trailer: fails" fail "$(gd "$nlt")"
contains "  ... says so" "$tmp/gd.out" "has no 'Provimux-Layer: branding' trailer."
expect "a README commit that also changes LICENSE: fails" fail "$(gd "$(build "$OB" pick:"$P" pick:"$L1" pick:"$R" 'echo GPL >LICENSE && git commit -q -a --amend -C HEAD' pick:"$E" pick:"$L2")")"
contains "  ... names LICENSE" "$tmp/gd.out" "changes the root entries LICENSE"
expect "a README commit that keeps README_JA.md: fails" fail "$(gd "$(build "$OB" pick:"$P" pick:"$L1" pick:"$R" "git checkout -q $OB -- README_JA.md && git commit -q --amend -C HEAD" pick:"$E" pick:"$L2")")"
contains "  ... says absent" "$tmp/gd.out" "must leave README_JA.md absent"
for n in README_KO.md readme.md README README.md.bak; do
  # By the index, not the file system (macOS's is case-insensitive: readme.md would be README.md).
  expect "a root $n at HEAD: fails" fail "$(gd "$(build "$OM" "git update-index --add --cacheinfo 100644,\$(echo k | git hash-object -w --stdin),'$n' && git commit -q -m 'add $n' -m 'Provimux-Layer: branding'")")"
  contains "  ... names it" "$tmp/gd.out" "root entry $n;"
done
expect "README.md a symlink at HEAD: fails" fail "$(gd "$(build "$OM" 'rm README.md && ln -s LICENSE README.md && git add -A && git commit -q -m link -m "Provimux-Layer: branding"')")"
contains "  ... says so" "$tmp/gd.out" "README.md at HEAD must be a regular file"
expect "a README commit that leaves README.md a symlink: fails" fail "$(gd "$(build "$OB" pick:"$P" pick:"$L1" pick:"$R" 'rm README.md && ln -s LICENSE README.md && git add -A && git commit -q --amend -C HEAD')")"
# README review, blocker 2: an extra root tree entry outside the set that a recursive diff-tree
# does not show (an empty directory), and a directory at a path of the set.
gb="$(build "$OB" pick:"$P" pick:"$L1")"
rx_tree="$(treewith "$(rg rev-parse "$R^{tree}")" "040000 tree $etree	emptydir")"
rx="$(mkreadme "$gb" "$rx_tree")"
expect "README review: a README commit that adds an empty directory (recursive diff-tree shows nothing): fails" fail "$(gd "$rx")"
contains "  ... names it" "$tmp/gd.out" "changes the root entries emptydir"
gdir="$(build "$gb" 'git rm -q README_CN.md && mkdir README_CN.md && echo x >README_CN.md/x && git add -A && git commit -q -m dir -m "Provimux-Layer: branding"')"
rdir_tree="$(rg ls-tree "$gdir^{tree}" | grep -v -E $'\t''(README_CN.md|README_JA.md|README.md)$' | { cat; rg ls-tree "$R^{tree}" | grep -E $'\t''README.md$'; } | rg mktree)"
expect "README review: a README commit whose parent has a directory at README_CN.md (it removes it): fails" fail "$(gd "$(mkreadme "$gdir" "$rdir_tree")")"
contains "  ... says so" "$tmp/gd.out" "the parent has a directory at README_CN.md"
nor_stack="$(rg rev-parse main~3)"
expect "no README commit, require_readme=0: passes" pass "$(gd "$nor_stack" "$tmp/guard-req0.sh")"
expect "no README commit, require_readme=1: fails" fail "$(gd "$nor_stack" "$tmp/guard-req.sh")"
expect "no README commit, the shipped guard.sh: fails" fail "$(gd "$nor_stack")"
contains "  ... says so" "$tmp/gd.out" "No README commit"
expect "no README commit, upstream's three root READMEs at HEAD: passes (dormant)" pass "$(gd "$(build "$nor_stack" 'echo k >README_KO.md && git add -A && git commit -q -m ko -m "Provimux-Layer: branding"')" "$tmp/guard-req0.sh")"

rg worktree remove --force "$bw"

# --- archive-readmes.sh: the READMEs of a release archive, with links that work there ------
ar="$tmp/ar" && mkdir -p "$ar/.github/provimux/media" "$ar/.github/provimux/design" && git -C "$ar" init -q
printf 'Its README is [`.github/README.md`](.github/README.md). [LICENSE](LICENSE)\n' >"$ar/README.md"
cat >"$ar/.github/README.md" <<'MD'
<img alt="logo" src="provimux/media/logo.svg"> <source srcset="provimux/media/dark.png 2x, provimux/media/dark1.png">
![a figure](provimux/media/fig.png) [the design](provimux/design/d.md#part) [license](../LICENSE) [a section](#install)
[out](https://example.com/x) <a href="provimux/SYNC.md">sync</a>
MD
for f in LICENSE .github/provimux/media/logo.svg .github/provimux/media/dark.png .github/provimux/media/dark1.png .github/provimux/media/fig.png .github/provimux/design/d.md .github/provimux/SYNC.md; do echo x >"$ar/$f"; done
git -C "$ar" add -A && git -C "$ar" commit -q -m fixture
expect "archive-readmes: every link resolves" "exit 0" "$(cd "$ar" && bash "$here/archive-readmes.sh" "$tmp/ar-out" o/r v1.0.0-pmx.1 >"$tmp/ar.out" 2>&1; echo "exit $?")"
contains "  ... .github/README.md is README_PROVIMUX.md" "$tmp/ar-out/README.md" "](README_PROVIMUX.md)"
contains "  ... LICENSE stays the shipped LICENSE" "$tmp/ar-out/README.md" "[LICENSE](LICENSE)"
contains "  ... ../LICENSE becomes the shipped LICENSE" "$tmp/ar-out/README_PROVIMUX.md" "[license](LICENSE)"
contains "  ... an image is a raw URL at the tag" "$tmp/ar-out/README_PROVIMUX.md" "](https://raw.githubusercontent.com/o/r/v1.0.0-pmx.1/.github/provimux/media/fig.png)"
contains "  ... src too" "$tmp/ar-out/README_PROVIMUX.md" 'src="https://raw.githubusercontent.com/o/r/v1.0.0-pmx.1/.github/provimux/media/logo.svg"'
contains "  ... each srcset entry, its descriptor kept" "$tmp/ar-out/README_PROVIMUX.md" 'srcset="https://raw.githubusercontent.com/o/r/v1.0.0-pmx.1/.github/provimux/media/dark.png 2x, https://raw.githubusercontent.com/o/r/v1.0.0-pmx.1/.github/provimux/media/dark1.png"'
contains "  ... a document is a blob URL, its anchor kept" "$tmp/ar-out/README_PROVIMUX.md" "](https://github.com/o/r/blob/v1.0.0-pmx.1/.github/provimux/design/d.md#part)"
contains "  ... href too" "$tmp/ar-out/README_PROVIMUX.md" 'href="https://github.com/o/r/blob/v1.0.0-pmx.1/.github/provimux/SYNC.md"'
contains "  ... an anchor stays" "$tmp/ar-out/README_PROVIMUX.md" "[a section](#install)"
contains "  ... an absolute URL stays" "$tmp/ar-out/README_PROVIMUX.md" "[out](https://example.com/x)"
echo '[gone](provimux/design/gone.md)' >>"$ar/.github/README.md"
expect "archive-readmes: a link to a file the commit lacks fails the run" "exit 1" "$(cd "$ar" && bash "$here/archive-readmes.sh" "$tmp/ar-out2" o/r v1.0.0-pmx.1 >"$tmp/ar2.out" 2>&1; echo "exit $?")"
contains "  ... and names it" "$tmp/ar2.out" "provimux/design/gone.md names no file of HEAD"
echo
echo "$pass passed, $failed failed"
[[ $failed -eq 0 ]]
