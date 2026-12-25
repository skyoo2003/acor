#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Start a disposable Redis Cluster on loopback ports 7100-7105: three masters, each
# with a replica. Stays in the foreground; stopping it stops the nodes. Then run
#   ACOR_INTEGRATION_CLUSTER_ADDRS=127.0.0.1:7100,127.0.0.1:7101,127.0.0.1:7102 \
#     go test -run TestCluster -count=1 -v ./pkg/acor
# The test shuts one master down, so start a new cluster for every run.
set -eu
ports="7100 7101 7102 7103 7104 7105"
dir=$(mktemp -d /tmp/acor-cluster.XXXXXX)
pids=""
# shellcheck disable=SC2086 # one word per pid
trap 'kill $pids 2>/dev/null || true; wait; rm -rf "$dir"' EXIT
trap 'exit 1' HUP INT TERM

# Recent Redis refuses to start an unencrypted cluster bus without
# cluster-bus-port-protected-mode no. It is safe here, on loopback.
nodes=""
for port in $ports; do
  mkdir "$dir/$port"
  redis-server --port "$port" --bind 127.0.0.1 --dir "$dir/$port" --save "" --appendonly no \
    --cluster-enabled yes --cluster-node-timeout 3000 \
    --cluster-bus-port-protected-mode no --logfile "$dir/$port/log" &
  pids="$pids $!"
  nodes="$nodes 127.0.0.1:$port"
done

# retry runs a check until it passes, for 30 seconds at most.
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
settled() {
  redis-cli -p "$1" cluster info | grep -q cluster_state:ok &&
    redis-cli -p "$1" info replication | grep -Eq 'master_link_status:up|state=online'
}

for port in $ports; do retry answers "$port"; done
# shellcheck disable=SC2086 # one word per node
redis-cli --cluster create $nodes --cluster-replicas 1 --cluster-yes
for port in $ports; do retry settled "$port"; done
echo "cluster ready"
wait
