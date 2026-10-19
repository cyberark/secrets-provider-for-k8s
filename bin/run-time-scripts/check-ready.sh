#!/bin/sh

# This script is for a standalone mode exec readinessProbe, as an alternative to
# an httpGet probe on '/readyz'. It returns an exit status of '0' when the
# Secrets Provider is ready, and '1' otherwise.
#
# Usage: check-ready.sh [port]

exec "$(dirname "$0")/check-endpoint.sh" /readyz "$@"
