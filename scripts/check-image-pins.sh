#!/usr/bin/env bash
# Asks each registry whether every image pinned by digest in this repository's compose files still
# exists. Exits non-zero if any does not: a pruned digest fails every install that has not cached it
# (V-1382, the bundled Whisper image, 21 Nov 2026). Needs docker and the network; release-check.sh
# runs it, and so should any release gate that does not run release-check.sh.
#
#   scripts/check-image-pins.sh [<repository or worktree>]   (default: the one this script is in)
#
# The pins are read by the parser the offline image guards use (helpers/imagePinGuard_test.go,
# TestEveryDigestPinStillResolves), so a compose image line has one reading, not two.
set -uo pipefail
dir="${1:-$(cd "$(dirname "$0")/.." && pwd)}"
cd "$dir/helpers" || exit 2
out="$(IMAGE_PINS_ONLINE=1 go test -count=1 -v -run '^TestEveryDigestPinStillResolves$' . 2>&1)"
printf '%s\n' "$out"
# A tree without the test runs nothing and reports ok, which is not an answer: only its PASS is.
grep -q -- '--- PASS: TestEveryDigestPinStillResolves' <<< "$out"
