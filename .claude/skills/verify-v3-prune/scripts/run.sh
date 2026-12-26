#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Usage: run.sh [check|sync|variants|accept]   (default: check). See ../SKILL.md.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
out=$root/tmp/verify-v3-prune
snapshot=$here/model/covered.txt
mkdir -p "$out"
cd "$root"

TLC_VERSION=1.7.4
TLC_SHA=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
export TLC_JAR=$out/tla2tools-$TLC_VERSION.jar OUT=$out MODEL=$here/model

fetch() {
  command -v java >/dev/null || { echo "needs java 11 or later on PATH" >&2; exit 2; }
  [ -f "$TLC_JAR" ] || curl -fsSL -o "$TLC_JAR" \
    "https://github.com/tlaplus/tlaplus/releases/download/v$TLC_VERSION/tla2tools.jar"
  echo "$TLC_SHA  $TLC_JAR" | shasum -a 256 -c - >/dev/null || { echo "bad checksum: $TLC_JAR" >&2; exit 2; }
}

# tlc <run name> <config file>: writes $out/<name>.out and $out/<name>.rc
tlc() {
  local rc=0
  rm -rf "$OUT/states-$1"
  # From the model folder: given a spec path with a folder, TLC looks for the config there.
  (cd "$MODEL" && java -Xmx2g -XX:+UseParallelGC -cp "$TLC_JAR" tlc2.TLC -workers 2 \
    -metadir "$OUT/states-$1" -config "$2" V3Prune.tla) >"$OUT/$1.out" 2>&1 || rc=$?
  rm -rf "$OUT/states-$1"
  echo "$rc" >"$OUT/$1.rc"
}
export -f tlc

# verdict <run name> <holds|breaks>: TLC exits 0 when all rules hold, 12 on a broken one.
verdict() {
  local rc want=0 got
  rc=$(cat "$out/$1.rc"); [ "$2" = holds ] || want=12
  case $rc in
    0) got="holds ($(sed -n 's/.* \([0-9]*\) distinct states found, 0 states left.*/\1/p' "$out/$1.out" | tail -1) states)" ;;
    12) got="BREAKS $(sed -n 's/^Error: Invariant \(.*\) is violated.*/\1/p' "$out/$1.out" | head -1)" ;;
    *) echo "  $1: TLC failed ($rc), see $out/$1.out"; return 2 ;;
  esac
  if [ "$rc" = "$want" ]; then echo "  ok   $1: $got"; else echo "  FAIL $1: $got, expected: $2. See $out/$1.out"; return 1; fi
}

# The text of one top-level func or const, without its doc comment.
symbol() {
  awk -v name="$1" '
    /^(func|const|var|type|\/\/)/ { on = 0 }
    $0 ~ "^func (\\([^)]*\\) )?" name "\\(" || $0 ~ "^const " name "[ =]" { on = 1 }
    on && NF'
}

# Prints every symbol of the coverage table as it is in the working tree.
covered() {
  local file name text
  while read -r file name; do
    text=$( { [ ! -f "$file" ] || cat "$file"; } | symbol "$name")
    [ -n "$text" ] || { echo "coverage table names $name, but $file has no such symbol" >&2; return 2; }
    printf '== %s %s\n%s\n' "$file" "$name" "$text"
  done < <(sed -n 's/^| `\([^`]*\.go\)` | `\([^`]*\)` |.*/\1 \2/p' "$here/SKILL.md")
}

# Compares the covered code in the working tree with the code the model describes.
sync() {
  local since other
  covered >"$out/covered.txt" || return 2
  if ! diff -U3 -F '^== ' "$snapshot" "$out/covered.txt" >"$out/covered.diff"; then
    echo "COVERED CODE CHANGED since the model was last accepted:"
    sed -n '3,$p' "$out/covered.diff"
    return 3
  fi
  echo "covered code unchanged"
  since=$(git log -1 --format=%H -- "$snapshot")
  [ -n "$since" ] || return 0
  other=$( { git diff --name-only "$since" -- 'pkg/acor/versioned*.go'; git ls-files -o --exclude-standard -- 'pkg/acor/versioned*.go'; } | grep -v _test.go | sort -u || true)
  [ -z "$other" ] || echo "  other V3 code changed; look for new writes or deletes of V3 keys in:" $other
}

accept() {
  covered >"$out/covered.txt" || exit 2
  cp "$out/covered.txt" "$snapshot"
  echo "accepted: the model describes the covered code in the working tree"
}

check() {
  local rc=0 drift=0 name
  sync || drift=$?
  [ $drift != 2 ] || exit 2
  fetch
  printf '%s\n' snapshot late legacy sharded prunes |
    xargs -P 3 -I{} bash -c 'tlc "$1" "$MODEL/$1.cfg"' _ {}
  echo "model:"
  for name in snapshot legacy sharded prunes late; do verdict $name holds || rc=$?; done
  if [ $rc != 0 ]; then echo "RESULT: the model does not behave as recorded in SKILL.md"; exit $rc; fi
  if [ $drift != 0 ]; then
    echo "RESULT: NOT VERIFIED. The model above still describes the old code. Follow 'When covered code changed' in SKILL.md"
    exit $drift
  fi
  echo "RESULT: verified in the model's scope"
}

variants() {
  local rc=0 v
  fetch
  # <guard to remove>:<config that shows it>
  local all="commit-lease:sharded delete-token:legacy prune-waits-for-writers:legacy keep-leased:prunes writer-outranks-old-prunes:late"
  for v in $all; do sed "s/Break = .*/Break = \"${v%%:*}\"/" "$MODEL/${v##*:}.cfg" >"$out/without-${v%%:*}.cfg"; done
  for v in $all; do echo "${v%%:*}"; done | xargs -P 3 -I{} bash -c 'tlc "without-$1" "$OUT/without-$1.cfg"' _ {}
  echo "each guard removed in turn; every one must break the property:"
  for v in $all; do verdict "without-${v%%:*}" breaks || rc=$?; done
  exit $rc
}

case ${1:-check} in
  check|sync|variants|accept) "${1:-check}" ;;
  *) echo "usage: run.sh [check|sync|variants|accept]" >&2; exit 2 ;;
esac
