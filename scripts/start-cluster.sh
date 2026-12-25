#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Runs disposable Cluster and Sentinel nodes for the failover tests. See CONTRIBUTING.md.
set -eu
ports="7100 7101 7102 7103 7104 7105"
dir=$(mktemp -d /tmp/acor-cluster.XXXXXX)
pids=""
# shellcheck disable=SC2086 # one word per pid
trap 'kill $pids 2>/dev/null || true; wait; rm -rf "$dir"' EXIT
trap 'exit 1' HUP INT TERM

# The tests use DEBUG SLEEP to make a master stop answering.
start() {
  port=$1
  shift
  mkdir "$dir/$port"
  redis-server --port "$port" --bind 127.0.0.1 --dir "$dir/$port" --save "" --appendonly no \
    --enable-debug-command local --logfile "$dir/$port/log" "$@" &
  pids="$pids $!"
}

# Recent Redis refuses to start an unencrypted cluster bus without this option, and
# Valkey does not know it. It is safe here, on loopback.
bus="--cluster-bus-port-protected-mode no"
case $(redis-server --version) in Valkey*) bus="" ;; esac
nodes=""
for port in $ports; do
  # shellcheck disable=SC2086 # one word per argument
  start "$port" --cluster-enabled yes --cluster-node-timeout 3000 $bus
  nodes="$nodes 127.0.0.1:$port"
done
start 7200
start 7201 --replicaof 127.0.0.1 7200

retry() {
  tries=0
  until "$@" >/dev/null 2>&1; do
    tries=$((tries + 1))
    if [ "$tries" -ge 150 ]; then
      echo "timed out: $*" >&2
      tail -n 20 "$dir"/*/log >&2
      exit 1
    fi
    sleep 0.2
  done
}
answers() { [ "$(redis-cli -p "$1" ping)" = PONG ]; }
# A replica that has not synced yet cannot be promoted.
synced() { redis-cli -p "$1" info replication | grep -Eq 'master_link_status:up|state=online'; }
settled() { redis-cli -p "$1" cluster info | grep -q cluster_state:ok && synced "$1"; }
watching() {
  redis-cli -p "$1" sentinel ckquorum mymaster | grep -q '3 usable' &&
    redis-cli -p "$1" sentinel replicas mymaster | grep -q 7201
}

for port in $ports; do retry answers "$port"; done
# shellcheck disable=SC2086 # one word per node
redis-cli --cluster create $nodes --cluster-replicas 1 --cluster-yes
for port in $ports; do retry settled "$port"; done

retry synced 7201
for port in 7300 7301 7302; do
  mkdir "$dir/$port"
  cat >"$dir/$port/conf" <<EOF
port $port
bind 127.0.0.1
dir $dir/$port
logfile $dir/$port/log
sentinel monitor mymaster 127.0.0.1 7200 2
sentinel down-after-milliseconds mymaster 3000
sentinel failover-timeout mymaster 2000
EOF
  redis-server "$dir/$port/conf" --sentinel &
  pids="$pids $!"
done
for port in 7300 7301 7302; do retry watching "$port"; done
echo "cluster ready"
wait
