#!/usr/bin/env bash
# Removes what start_edge.sh created: the Edge container, its network and its data
# directory. Safe to run when nothing was started.
#
# Optional environment:
#   EDGE_NAME           container name (default edge-test)
#   EDGE_DOCKER_NETWORK network to remove
set -uo pipefail

main() {
  local name="${EDGE_NAME:-edge-test}" data_dir
  data_dir="$(edge_data_dir "${name}")"

  docker rm -f "${name}" > /dev/null 2>&1 || true
  remove_work_dir "${data_dir}"
  if [[ -n "${EDGE_DOCKER_NETWORK:-}" ]]; then
    docker network rm "${EDGE_DOCKER_NETWORK}" > /dev/null 2>&1 || true
  fi
  echo "Removed ${name}"
}

# Prints the host directory that container $1 mounts at /opt/edge/data, if any.
edge_data_dir() {
  docker inspect \
    --format '{{range .Mounts}}{{if eq .Destination "/opt/edge/data"}}{{.Source}}{{end}}{{end}}' \
    "$1" 2>/dev/null || true
}

# Removes start_edge.sh's work directory, the parent of data directory $1. The
# data directory belongs to uid 5000, so a container deletes it. Only the
# <work>/data layout that start_edge.sh creates is removed.
remove_work_dir() {
  local data_dir="$1" work
  [[ "$(basename "${data_dir:-/}")" == "data" && -d "${data_dir}" ]] || return 0
  work="$(dirname "${data_dir}")"
  docker run --rm -v "${work}:/work" busybox:1 rm -rf /work/data || true
  rm -rf "${work}"
}

main "$@"
