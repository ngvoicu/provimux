#!/usr/bin/env bash
# Writes the two READMEs of a release archive into <dir>, with links that work there.
#
#   bash .github/provimux/archive-readmes.sh <dir> <owner/repo> <ref>
#
# README.md (the root pointer) and .github/README.md (as README_PROVIMUX.md) link to files by relative paths
# that only the repository has (images, design documents, ../LICENSE). An archive ships the binary, LICENSE,
# README.md, README_PROVIMUX.md and config.example.yaml, so each relative link becomes:
#   - a shipped file: its name in the archive (.github/README.md is README_PROVIMUX.md, ../LICENSE is LICENSE);
#   - an image (![..](..), src=, srcset=): https://raw.githubusercontent.com/<owner/repo>/<ref>/<path>;
#   - any other file: https://github.com/<owner/repo>/blob/<ref>/<path>.
# Anchors (#...) and absolute URLs are left as they are. <ref> is the release tag (or the commit of a dry run).
# Then it checks the result: every relative link names a file in <dir>, and every <ref> URL a file of HEAD
# (the commit being built); any other link fails the run.
set -euo pipefail

dir=${1:?usage: archive-readmes.sh <dir> <owner/repo> <ref>}
repo=${2:?usage: archive-readmes.sh <dir> <owner/repo> <ref>}
ref=${3:?usage: archive-readmes.sh <dir> <owner/repo> <ref>}
root=$(git rev-parse --show-toplevel)
mkdir -p "$dir"

# rewrite <source path in the repository> <destination file>
rewrite() {
  PMX_SRC="$1" PMX_REPO="$repo" PMX_REF="$ref" perl -0777 -pe '
    use strict; use warnings;
    my ($src, $repo, $ref) = @ENV{qw(PMX_SRC PMX_REPO PMX_REF)};
    (my $base = $src) =~ s{[^/]*$}{};
    my %shipped = ("LICENSE" => "LICENSE", "README.md" => "README.md", ".github/README.md" => "README_PROVIMUX.md",
                   "config.example.yaml" => "config.example.yaml");
    sub target {
      my ($t, $image) = @_;
      return $t if $t =~ m{^(?:[a-z][a-z0-9+.-]*:|#|/)}i;
      my ($path, $frag) = $t =~ m{^([^#]*)(#.*)?$};
      $frag //= "";
      my @parts;
      for my $p (split m{/}, $base . $path) {
        next if $p eq "" || $p eq ".";
        if ($p eq "..") { pop @parts; next }
        push @parts, $p;
      }
      my $full = join "/", @parts;
      return $shipped{$full} . $frag if exists $shipped{$full};
      return "https://raw.githubusercontent.com/$repo/$ref/$full" if $image;
      return "https://github.com/$repo/blob/$ref/$full$frag";
    }
    s{(!?)\[((?:[^\[\]]|\[[^\]]*\])*)\]\(([^)\s]+)((?:\s+"[^"]*")?)\)}{"$1\[$2\](" . target($3, $1 eq "!") . "$4)"}ge;
    s{\b(src|href)="([^"]+)"}{"$1=\"" . target($2, $1 eq "src") . "\""}ge;
    s{\bsrcset="([^"]+)"}{"srcset=\"" . join(", ", map { my ($u, @d) = split " ", $_; join " ", target($u, 1), @d } split /\s*,\s*/, $1) . "\""}ge;
  ' "$root/$1" >"$2"
}

rewrite README.md "$dir/README.md"
rewrite .github/README.md "$dir/README_PROVIMUX.md"

# The check: every link of the two files, as above.
fail=0
for f in README.md README_PROVIMUX.md; do
  while IFS= read -r t; do
    [[ -n "$t" ]] || continue
    case "$t" in
      '#'* | mailto:*) ;;
      "https://github.com/$repo/blob/$ref/"* | "https://raw.githubusercontent.com/$repo/$ref/"*)
        p=${t#https://github.com/"$repo"/blob/"$ref"/}
        p=${p#https://raw.githubusercontent.com/"$repo"/"$ref"/}
        p=${p%%#*}
        if ! git -C "$root" cat-file -e "HEAD:$p" 2>/dev/null; then echo "::error::$f: $t names no file of HEAD"; fail=1; fi ;;
      http://* | https://*) ;;
      *)
        p=${t%%#*}
        if [[ ! -e "$dir/$p" && "$p" != "README.md" && "$p" != "README_PROVIMUX.md" && "$p" != "LICENSE" && "$p" != "config.example.yaml" ]]; then
          echo "::error::$f: $t is not in the archive"; fail=1
        fi ;;
    esac
  done < <(perl -0777 -ne '
    while (/!?\[(?:[^\[\]]|\[[^\]]*\])*\]\(([^)\s]+)/g) { print "$1\n" }
    while (/\b(?:src|href)="([^"]+)"/g) { print "$1\n" }
    while (/\bsrcset="([^"]+)"/g) { print((split " ", $_)[0], "\n") for split /\s*,\s*/, $1 }
  ' "$dir/$f")
done
exit "$fail"
