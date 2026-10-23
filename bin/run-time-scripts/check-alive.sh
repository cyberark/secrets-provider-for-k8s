#!/bin/sh

# This script is for a standalone mode exec livenessProbe, as an alternative to
# an httpGet probe on '/healthz'. It returns an exit status of '0' when the
# Secrets Provider is healthy, and '1' otherwise.
#
# Usage: check-alive.sh [port]

exec "$(dirname "$0")/check-endpoint.sh" /healthz "$@"
