# shellcheck shell=bash
# Shared by publish.sh, tap.sh, release-meta.sh and provimux-release.yml (.github/provimux/SYNC.md). Sourced, not run.
# Needs git, jq, and gh (authenticated with at least read access) for the API helpers.

PMX_UPSTREAM_REPO="${PMX_UPSTREAM_REPO:-router-for-me/CLIProxyAPI}"
PMX_UPSTREAM_URL="${PMX_UPSTREAM_URL:-https://github.com/$PMX_UPSTREAM_REPO}"
PMX_REPO="${PMX_REPO:-ngvoicu/provimux}"
PMX_STABLE_RE='^v[0-9]+\.[0-9]+\.[0-9]+$'
# shellcheck disable=SC2034 # used by the scripts that source this file
PMX_SHA_RE='^[0-9a-f]{40}$'

# ls_remote_tag LS-REMOTE-OUTPUT TAG: the commit TAG points to (peeled when annotated), or "".
ls_remote_tag() {
  local peeled plain
  peeled="$(awk -v r="refs/tags/$2^{}" '$2==r {print $1}' <<<"$1")"
  plain="$(awk -v r="refs/tags/$2" '$2==r {print $1}' <<<"$1")"
  echo "${peeled:-$plain}"
}

# expected_assets VERSION (<base>-pmx.<n>): the files provimux-release.yml publishes.
expected_assets() {
  local p="provimux_$1"
  printf '%s\n' checksums.txt \
    "${p}_darwin_aarch64.tar.gz" "${p}_darwin_amd64.tar.gz" \
    "${p}_freebsd_aarch64_no-plugin.tar.gz" "${p}_freebsd_amd64.tar.gz" \
    "${p}_linux_aarch64.tar.gz" "${p}_linux_aarch64_no-plugin.tar.gz" \
    "${p}_linux_amd64.tar.gz" "${p}_linux_amd64_no-plugin.tar.gz" \
    "${p}_windows_aarch64.zip" "${p}_windows_amd64.zip"
}

# tap_issue TAG WHY: a Homebrew tap failure (prepare, verify or push) for the release TAG,
# in its own issue "homebrew tap: TAG needs the owner": opened, or commented on once per
# distinct WHY. Separate from "sync: v<base>"; no script edits its title or closes it: the
# owner closes it after publish.sh --tap and tap.sh check pass (SYNC.md, "The Homebrew tap").
tap_issue() {
  local t=$1 why=$2 title n body mk seen
  [[ "$t" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-pmx\.[0-9]+$ ]] || { echo "tap_issue: '$t' is not v<base>-pmx.<n>" >&2; return 1; }
  title="homebrew tap: $t needs the owner"
  mk="<!-- provimux-tap-issue $(printf '%s\n%s\n' "$t" "$why" | git hash-object --stdin) -->"
  body="$mk
**The Homebrew tap was not updated to \`$t\`.** No automation closes or retitles this issue. The tap only ever moves to the newest release; if a newer \`-pmx\` release exists by now, use that tag below instead (\`publish.sh --tap\` of an older tag leaves the tap alone). The owner, with their own credentials (SYNC.md, \"The Homebrew tap\"):

\`\`\`sh
bash .github/provimux/publish.sh --tap $t
bash .github/provimux/tap.sh check $t \"\$(mktemp -d)\"
\`\`\`

and closes this issue once \`tap.sh check\` prints \`ok\`.

Why:
~~~~text
$(printf '%s\n' "$why" | sed 's/~~~/~ ~ ~/g' | cut -c1-400 | tail -n 40)
~~~~"
  n="$(gh api --paginate "repos/$PMX_REPO/issues?state=open&per_page=100" \
    --jq ".[] | select(.pull_request == null) | select(.title == \"$title\") | .number" | sort -n | head -n 1)" || return 1
  if [[ -z "$n" ]]; then
    gh issue create -R "$PMX_REPO" --title "$title" --body "$body" >/dev/null || return 1
    echo "Opened \"$title\""
    return 0
  fi
  seen="$({ gh api "repos/$PMX_REPO/issues/$n" --jq '.body'; gh api --paginate "repos/$PMX_REPO/issues/$n/comments?per_page=100" --jq '.[].body'; } 2>/dev/null || true)"
  if grep -qF -- "$mk" <<<"$seen"; then
    echo "#$n already says this"
  else
    gh issue comment "$n" -R "$PMX_REPO" --body "$body" >/dev/null || return 1
    echo "Commented on #$n ($title)"
  fi
}

# sha256_of FILE: the file's SHA-256 (hex).
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

# run_artifact RUN ID NAME DIGEST DIR: downloads artifact ID and unpacks it into DIR, only
# when it is an unexpired artifact of RUN named NAME whose digest is DIGEST (hex, as
# upload-artifact's output artifact-digest gives it) and the zip downloaded has exactly
# that digest. The id and digest come from the producing job's own upload step (a job
# output), never from a lookup by name: an artifact of the same name that another job of
# the run uploads (or replaces, which gives a new id) is never read. Fails (status 1, the
# reason on stderr) otherwise. Needs gh with actions: read, and unzip.
run_artifact() {
  local run=$1 id=$2 name=$3 digest=$4 dir=$5 meta
  [[ "$run" =~ ^[0-9]+$ && "$id" =~ ^[0-9]+$ && "$digest" =~ ^[0-9a-f]{64}$ ]] ||
    { echo "no artifact id and digest for $name (id '$id', digest '$digest')" >&2; return 1; }
  meta="$(gh api "repos/$PMX_REPO/actions/artifacts/$id")" || { echo "cannot read artifact $id ($name)" >&2; return 1; }
  jq -e --arg run "$run" --arg name "$name" --arg d "sha256:$digest" \
    '(.workflow_run.id | tostring) == $run and .name == $name and (.expired | not) and .digest == $d' <<<"$meta" >/dev/null ||
    { echo "artifact $id is not $name of run $run with digest $digest (or it expired)" >&2; return 1; }
  mkdir -p "$dir"
  gh api "repos/$PMX_REPO/actions/artifacts/$id/zip" >"$dir/.artifact.zip" || { echo "cannot download artifact $id ($name)" >&2; return 1; }
  [[ "$(sha256_of "$dir/.artifact.zip")" == "$digest" ]] ||
    { echo "artifact $id ($name) downloaded is not digest $digest" >&2; rm -f "$dir/.artifact.zip"; return 1; }
  unzip -q -o "$dir/.artifact.zip" -d "$dir" || { echo "artifact $id ($name) is not a zip" >&2; return 1; }
  rm -f "$dir/.artifact.zip"
}

# ver_ge A B: version A >= version B (vX.Y.Z).
ver_ge() { [[ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -n 1)" == "$1" ]]; }

# upstream_base REV LS-REMOTE-OUTPUT: the base of REV, printed "<tag> <commit>": the newest
# vX.Y.Z tag of upstream (from LS-REMOTE-OUTPUT, upstream's own refs, not local tags) whose
# commit is an ancestor of REV. Fails (status 1, the reason on stderr) when there is none,
# or when a vX.Y.Z tag reachable from REV here, as new as that base or newer, is missing
# upstream (withdrawn) or points at another commit there (moved): never falls back.
# Same rule as guard.sh and release-meta.sh.
upstream_base() {
  local rev=$1 refs=$2 t c lc base='' base_commit=''
  while IFS= read -r t; do
    c="$(ls_remote_tag "$refs" "$t")"
    git cat-file -e "$c^{commit}" 2>/dev/null || continue
    if git merge-base --is-ancestor "$c" "$rev"; then base=$t base_commit=$c; break; fi
  done < <(awk '{print $2}' <<<"$refs" | sed 's|^refs/tags/||; s/\^{}$//' | grep -E "$PMX_STABLE_RE" | sort -u | sort -r -V)
  if [[ -z "$base" ]]; then
    echo "no vX.Y.Z tag of $PMX_UPSTREAM_REPO is an ancestor of $(git rev-parse --short "$rev")" >&2; return 1
  fi
  for t in $(git tag --merged "$rev" --list 'v*' | grep -E "$PMX_STABLE_RE" || true); do
    ver_ge "$t" "$base" || continue
    lc="$(git rev-parse "$t^{commit}")"
    c="$(ls_remote_tag "$refs" "$t")"
    if [[ -z "$c" ]]; then
      echo "tag $t (${lc:0:8}), reachable from $(git rev-parse --short "$rev"), is no longer a tag of $PMX_UPSTREAM_REPO (withdrawn); refusing to fall back to $base" >&2; return 1
    elif [[ "$c" != "$lc" ]]; then
      echo "tag $t is ${lc:0:8} here but ${c:0:8} in $PMX_UPSTREAM_REPO (moved); refusing to fall back to $base" >&2; return 1
    fi
  done
  echo "$base $base_commit"
}
