#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Drives the real acor CLI against a Redis this script starts and owns.
# Usage: VERIFY_RUN_ID=<id> verify.sh up|doctor|acor|redis|seed-v1|down   (see SKILL.md)
set -euo pipefail

run_id=${VERIFY_RUN_ID:?set VERIFY_RUN_ID to a unique id, and reuse it for every call in the run}
case $run_id in *[!A-Za-z0-9_-]*) echo "VERIFY_RUN_ID: letters, digits, _ and - only" >&2; exit 64 ;; esac

root=$(cd "$(dirname "$0")/../../../.." && pwd)
tmp=${TMPDIR:-/tmp}
state=${tmp%/}/verify-acor-$run_id
evidence=$root/tmp/verify-acor/$run_id
bin=$state/acor

die() { echo "verify: $*" >&2; exit 70; }
port() { cat "$state/port" 2>/dev/null || die "run '$run_id' is not up"; }
rcli() { redis-cli -h 127.0.0.1 -p "$(port)" "$@"; }
build_id() {
  local id; id=$(git -C "$root" rev-parse --short HEAD)
  [ -z "$(git -C "$root" status --porcelain -- cmd internal pkg go.mod go.sum)" ] || id=$id-dirty
  echo "verify-$id"
}
# True only when the server on our port is the process we started.
owned() {
  [ -s "$state/redis.pid" ] || return 1
  local got; got=$(rcli info server 2>/dev/null | tr -d '\r' | sed -n 's/^process_id://p') || return 1
  [ -n "$got" ] && [ "$got" = "$(cat "$state/redis.pid")" ]
}

# record <label> <stdin-file|-> <command...>: stdout and exit code pass through;
# the full transcript lands in the evidence dir.
record() {
  local label=$1 input=$2; shift 2
  case $label in ''|*[!A-Za-z0-9_-]*) echo "label: letters, digits, _ and - only" >&2; exit 64 ;; esac
  mkdir -p "$evidence"
  local n file code=0
  n=$(find "$evidence" -name '*.txt' | wc -l)
  file=$evidence/$(printf '%03d' $((n + 1)))-$label.txt
  if [ "$input" = - ]; then input=/dev/null; fi
  "$@" <"$input" >"$state/out" 2>"$state/err" || code=$?
  {
    printf '$'; printf ' %q' "$@"; echo
    echo "--- stdin"; cat "$input"
    echo "--- stdout"; cat "$state/out"
    echo "--- stderr"; cat "$state/err"
    echo "--- exit $code"
  } >"$file"
  cat "$state/out"; cat "$state/err" >&2
  echo "[exit $code] $file" >&2
  return "$code"
}

cmd=${1:-}; [ $# -eq 0 ] || shift
case $cmd in
up)
  [ ! -e "$state" ] || die "run '$run_id' already exists at $state; run down first or pick another id"
  command -v redis-server >/dev/null && command -v redis-cli >/dev/null || die "redis-server and redis-cli must be on PATH"
  mkdir -p "$state" "$evidence"
  trap 'echo "verify: up failed; run down to clean up $state" >&2' ERR
  (cd "$root" && go build -ldflags "-X main.version=$(build_id)" -o "$bin" ./cmd/acor)
  for _ in 1 2 3 4 5; do
    p=$((20000 + RANDOM % 20000)); echo "$p" >"$state/port"; rm -f "$state/redis.pid"
    redis-server --port "$p" --bind 127.0.0.1 --save "" --appendonly no --dir "$state" \
      --daemonize yes --pidfile "$state/redis.pid" --logfile "$state/redis.log" >/dev/null
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      if owned; then echo "ready: acor $("$bin" version), redis 127.0.0.1:$p, evidence $evidence"; exit 0; fi
      sleep 0.2
    done
  done
  die "redis did not become ready; see $state/redis.log" ;;
doctor)
  [ -x "$bin" ] || die "no binary; run up"
  owned || die "the server on port $(port) is not the one this run started"
  [ "$("$bin" version)" = "$(build_id)" ] || die "stale build: binary $("$bin" version), checkout $(build_id)"
  [ -z "$(cd "$root" && find cmd internal pkg go.mod go.sum -newer "$bin" -type f ! -name '*_test.go')" ] ||
    die "stale build: sources changed since up; run down, then up"
  echo "ok: acor $("$bin" version), redis pid $(cat "$state/redis.pid") port $(port), keys $(rcli dbsize)" ;;
acor)
  owned || die "not up, or the port is not ours; run doctor"
  input=-
  if [ "${1:-}" = -i ]; then shift; input=$state/in; cat >"$input"; fi
  label=${1:?label required}; shift
  # A later -addr would win over ours and reach a Redis this run does not own.
  for a in "$@"; do case $a in -addr|-addr=*|--addr|--addr=*|-addrs*|--addrs*|-ring-addrs*|--ring-addrs*) die "address flags are set by the harness" ;; esac; done
  record "$label" "$input" "$bin" -addr "127.0.0.1:$(port)" "$@" ;;
redis)
  owned || die "not up, or the port is not ours; run doctor"
  label=${1:?label required}; shift
  record "$label" - redis-cli -h 127.0.0.1 -p "$(port)" "$@" ;;
seed-v1)
  # Scaffolding: no current command writes V1, so lay down what an old release left for {he, she}.
  owned || die "not up, or the port is not ours; run doctor"
  k="{${1:?collection name required}}"
  {
    rcli sadd "$k:keyword" he she
    rcli zadd "$k:prefix" 0 "" 0 h 0 he 0 s 0 sh 0 she
    rcli zadd "$k:suffix" 0 "" 0 h 0 eh 0 s 0 hs 0 ehs
    rcli sadd "$k:output:he" he
    rcli sadd "$k:output:she" she he
    rcli sadd "$k:node:he" h he
    rcli sadd "$k:node:she" s sh she
  } >/dev/null
  echo "seeded V1 collection $1 (he, she)" ;;
down)
  [ -d "$state" ] || die "run '$run_id' is not up"
  if owned; then rcli shutdown nosave || true; else echo "verify: no server of ours is running; removing state only" >&2; fi
  rm -rf "$state"
  echo "down; evidence kept in $evidence" ;;
*) echo "usage: VERIFY_RUN_ID=<id> $0 up|doctor|acor [-i] <label> <args...>|redis <label> <args...>|seed-v1 <name>|down" >&2; exit 64 ;;
esac
