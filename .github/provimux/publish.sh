#!/usr/bin/env bash
# The owner's two steps of a Provimux release (.github/provimux/SYNC.md, "Release a new
# base"), with the owner's own git and gh credentials. It never asks for or stores a token.
#
#   publish.sh --authorize <v<base>-pmx.<n>> <commit>
#                Sets the commit status provimux-release/<tag> (state success) on <commit>
#                with the owner's gh: the durable authorization provimux-release.yml
#                requires before it publishes anything for <tag> (SYNC.md, "Release
#                provenance"). Refuses unless gh is logged in as the repository owner (the
#                release workflow counts only the owner's status).
#   publish.sh --tap <v<base>-pmx.<n>>
#                tap.sh prepare for the published release <tag>: only when <tag> is the
#                newest release (GitHub's latest), else "superseded by <newest>; tap left
#                alone" and nothing is pushed. The release verified (immutable, every
#                asset, digests = checksums.txt), the formula from the tap's own by
#                update-formula.sh, checked, committed; then one git push to
#                ngvoicu/homebrew-tap with the owner's git credentials and the lease on
#                the tap's main as read. A failure opens or comments on the issue
#                "homebrew tap: <tag> needs the owner" (tap_issue in common.sh); the owner
#                closes it after tap.sh check says ok.
#
# Needs bash 3.2+, git, gh (logged in as the owner), jq.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=common.sh
. "$here/common.sh"

usage() { sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
die() { echo "publish: $*" >&2; exit 1; }
log() { echo "==> $*" >&2; }
PMX_PMX_RE='^v[0-9]+\.[0-9]+\.[0-9]+-pmx\.[0-9]+$'

# authorize TAG COMMIT: the commit status provimux-release/TAG = success, as the owner.
authorize() {
  local t=$1 c=$2 me
  [[ "$t" =~ $PMX_PMX_RE && "$c" =~ $PMX_SHA_RE ]] || die "--authorize takes v<base>-pmx.<n> and a full commit SHA"
  me="$(gh api user --jq .login)" || die "cannot read the gh user"
  [[ "$me" == "${PMX_REPO%%/*}" ]] || die "gh is logged in as $me, not the repository owner ${PMX_REPO%%/*}: the release workflow would not count the status"
  gh api -X POST "repos/$PMX_REPO/statuses/$c" -f state=success -f "context=provimux-release/$t" \
    -f "description=authorized by the owner (publish.sh)" >/dev/null || die "cannot set the commit status provimux-release/$t on $c"
  log "authorized $t at $c (commit status provimux-release/$t)"
}
# hand_tap TAG: tap.sh prepare, then the owner's git push (hooks off, lease as read). A
# failure goes to the issue "homebrew tap: TAG needs the owner" (tap_issue), then stops.
hand_tap() {
  local t=$1 d o s action repo lease ref
  [[ "$t" =~ $PMX_PMX_RE ]] || die "--tap takes v<base>-pmx.<n>"
  d="$(mktemp -d "${TMPDIR:-/tmp}/provimux-tap.XXXXXX")"
  tap_fail() {
    rm -rf "${d:?}"
    tap_issue "$t" "publish: $1" || echo "publish: could not write the issue \"homebrew tap: $t needs the owner\"" >&2
    die "$1"
  }
  o="$(bash "$here/tap.sh" prepare "$t" "$d")" || tap_fail "the tap update for $t was refused (tap.sh prepare; see above)"
  action="$(sed -n 's/^action=//p' <<<"$o")" repo="$(sed -n 's/^repo=//p' <<<"$o")"
  lease="$(sed -n 's/^lease=//p' <<<"$o")" ref="$(sed -n 's/^ref=//p' <<<"$o")"
  if [[ "$action" == push ]]; then
    # GitHub's latest again, right before the push: a newer release since prepare leaves
    # the tap alone (the lease below only covers the tap's own main).
    s="$(bash "$here/tap.sh" still "$t")" || tap_fail "GitHub's latest could not be read again before the tap push for $t"
    if [[ "$s" != "still=yes" ]]; then rm -rf "${d:?}"; echo "Homebrew tap: left as it is"; return 0; fi
    git --git-dir="$repo" -c core.hooksPath=/dev/null push "--force-with-lease=$lease" https://github.com/ngvoicu/homebrew-tap.git "$ref" ||
      tap_fail "the push of $t to ngvoicu/homebrew-tap failed"
    echo "Homebrew tap: provimux $(sed -n 's/^from=//p' <<<"$o") -> ${t#v}"
  else
    echo "Homebrew tap: left as it is"
  fi
  rm -rf "${d:?}"
}

case "${1:-}" in
  --authorize) [[ $# -eq 3 ]] || usage; authorize "$2" "$3" ;;
  --tap) [[ $# -eq 2 ]] || usage; hand_tap "$2" ;;
  *) usage ;;
esac
