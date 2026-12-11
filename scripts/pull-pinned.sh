#!/usr/bin/env bash
# pull-pinned.sh <compose file> <VARIABLE> <command> [args...]
#
# Runs <command> (a `docker compose ... up` or `pull`) so that an image pinned
# by digest alone cannot fail it just because its publisher pruned the pin.
#
# The compose file names such an image as ${<VARIABLE>:-<repository>@sha256:<pin>}.
# Their publishers (scripts/floating-only-images.txt) keep only a floating tag
# and prune the manifests a new one replaces, so a pin that pulled yesterday can
# answer "manifest unknown" today on every host without a cached copy
# (hwdsl2/whisper-server did, twice). Then, and only then, this pulls the tag
# that file lists, says so in one plain line, and runs the command with
# <VARIABLE> set to that tag.
#
#   - <VARIABLE> already set by the operator (the environment, or the env file
#     compose reads): honoured as it is; nothing is pulled here.
#   - no ${<VARIABLE>:-...} line, or a tag rather than a digest: runs as before.
#   - the pin is cached, or pulls: silent, and the command runs as before.
#   - any other pull failure (network, TLS, login, disk): the command does not
#     run, and docker's reason is printed. A network fault is not a pruned image.
#
# Makefile-distribute, the Makefile customers run, carries the same steps inline
# (PULL_PINNED_SH): scripts/ is not in the release archive.
set -uo pipefail

if [ $# -lt 3 ]; then
  echo "usage: pull-pinned.sh <compose file> <VARIABLE> <command> [args...]" >&2
  exit 2
fi
compose=$1 var=$2
shift 2
if ! [[ $var =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; then
  echo "pull-pinned: \"$var\" is not a variable name" >&2
  exit 2
fi
registry=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/floating-only-images.txt

# The value compose would read for $var: the environment's, else the last
# env file's (each --env-file the command names, or .env beside the compose file).
env_value() {
  local files=() prev="" a f v="" out
  for a in "$@"; do
    case "$prev" in --env-file) files+=("$a") ;; esac
    case "$a" in --env-file=*) files+=("${a#--env-file=}") ;; esac
    prev=$a
  done
  [ ${#files[@]} -gt 0 ] || files=("$(dirname "$compose")/.env")
  for f in "${files[@]}"; do
    [ -r "$f" ] || continue
    out=$(awk -v k="$var" '
      { sub(/^[ \t]+/, ""); sub(/^export[ \t]+/, "") }
      index($0, k) == 1 && substr($0, length(k) + 1) ~ /^[ \t]*=/ {
        v = substr($0, length(k) + 1); sub(/^[ \t]*=[ \t]*/, "", v)
        q = substr(v, 1, 1)
        if (q == "\"" || q == "\047") { v = substr(v, 2); e = index(v, q); if (e) v = substr(v, 1, e - 1) }
        else { sub(/[ \t]+#.*$/, "", v); sub(/[ \t\r]+$/, "", v) }
        last = v; seen = 1
      }
      END { if (seen) print "=" last }' "$f")
    [ -z "$out" ] || v=${out#=} # a file that does not name it leaves the earlier one's value
  done
  printf '%s' "$v"
}

if [ -n "${!var+set}" ]; then
  chosen=${!var}
else
  chosen=$(env_value "$@")
fi
if [ -n "$chosen" ]; then
  exec "$@"
fi

pin=$(command grep -a -o -E "\\\$\{${var}:-[^}]+\}" "$compose" | head -1)
pin=${pin#*:-}
pin=${pin%\}}
# No ${VAR:-...} line (an operator's own compose file, or one from before this form), or a tag
# rather than a digest: there is nothing to fall back from, so the command runs as it always did.
case "$pin" in
  *@sha256:*) ;;
  *) exec "$@" ;;
esac

if docker image inspect "$pin" >/dev/null 2>&1; then
  exec "$@"
fi
if err=$(docker pull "$pin" 2>&1 >/dev/null); then
  exec "$@"
fi

repo=${pin%@*}
digest=${pin#*@}
case "$err" in
  *"manifest unknown"*) ;;
  *"$digest"*"not found"*) ;;
  *) printf '%s\n' "$err" >&2; exit 1 ;;
esac
tag=$(awk -v r="$repo" '{ sub(/#.*/, "") } NF == 2 && $1 == r { print $2; exit }' "$registry" 2>/dev/null)
if [ -z "$tag" ]; then
  printf '%s\n' "$err" >&2
  exit 1
fi
if ! err2=$(docker pull "$repo:$tag" 2>&1 >/dev/null); then
  printf '%s\n' "$err" >&2
  printf 'The pinned image %s is no longer published, and %s could not be pulled either: %s\n' \
    "$pin" "$repo:$tag" "$err2" >&2
  exit 1
fi
printf 'The pinned image %s is no longer published; using %s instead (set %s to choose another).\n' \
  "$pin" "$repo:$tag" "$var" >&2
export "$var=$repo:$tag"
exec "$@"
