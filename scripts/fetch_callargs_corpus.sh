#!/bin/bash
# Fetch the corpus of the call argument harness into the directory of the
# first argument. test/callargs/pins.txt lists each repository at a pinned
# commit. The repository does not hold a copy. Point CALLARGS_CORPUS at the
# directory to run the harness.
set -euo pipefail

dir="${1:?usage: fetch_callargs_corpus.sh <dir>}"
pins="$(cd "$(dirname "$0")/.." && pwd)/test/callargs/pins.txt"
mkdir -p "$dir"
dir="$(cd "$dir" && pwd)"

while read -r language repository commit; do
	out="$dir/$language/$(basename "$repository")"
	if [ -d "$out" ]; then
		continue
	fi
	git init --quiet "$out"
	git -C "$out" fetch --quiet --depth 1 "https://github.com/$repository" "$commit"
	git -C "$out" checkout --quiet FETCH_HEAD
done <"$pins"
echo "$dir"
