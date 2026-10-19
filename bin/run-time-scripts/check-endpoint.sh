#!/bin/sh

# This script checks a standalone mode probe endpoint of the Secrets Provider
# over loopback. It's for clusters where the kubelet can't reach the Pod's
# probe port, or where policy only allows exec probes. The script returns an
# exit status of '0' if the endpoint returns a 2xx status, and '1' otherwise,
# so it reports exactly what the matching httpGet probe would.
#
# Usage: check-endpoint.sh <path> [port]
#
# The port defaults to the one in SERVER_ADDRESS, then to 8080. Pass it when
# the address is set with the 'conjur.org/server-address' annotation, since
# the probe can't see annotations.

path="$1"
address="${SERVER_ADDRESS:-:8080}"
host="${address%:*}"
port="${2:-${address##*:}}"

# Use loopback unless the server is bound to a specific address
case "$host" in
    "" | 0.0.0.0 | "[::]") host=127.0.0.1 ;;
esac
url="http://$host:$port$path"

if command -v curl > /dev/null 2>&1; then
    curl -sf -o /dev/null --max-time 5 "$url" || exit 1
else
    wget -q -O /dev/null -T 5 "$url" || exit 1
fi
