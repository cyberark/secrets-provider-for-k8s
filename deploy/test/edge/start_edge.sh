#!/usr/bin/env bash
# Starts a given Edge release in a container, the way conjur-cloud-tools'
# edge.sh does, but from the release bundle in Artifactory instead of the
# registry's "latest" tag, so the test names the Edge version it ran against.
#
# Required environment:
#   EDGE_VERSION      release to run, for example 1.9.3
#   EDGE_TOKEN        Edge registration token from the tenant
#   CONJUR_TENANT_URL tenant URL, without /api
# Optional:
#   EDGE_NAME          container name and certificate name (default edge-test)
#   EDGE_DOCKER_NETWORK network to attach the Edge to
#   EDGE_REPO          Artifactory repo of the bundles
set -euo pipefail

main() {
  : "${EDGE_VERSION:?}" "${EDGE_TOKEN:?}" "${CONJUR_TENANT_URL:?}"
  local name="${EDGE_NAME:-edge-test}" work image

  work="$(mktemp -d)"
  trap 'rm -rf "${work}"' EXIT
  image="$(load_edge_image "${work}")"
  make_data_dir "${work}/data"
  run_edge "${name}" "${image}" "${work}/data"
  # The bind mount lives in ${work}, so keep it for the life of the container.
  # stop_edge.sh removes it.
  trap - EXIT

  wait_for_edge "${name}"
}

# Downloads the Edge bundle into directory $1, loads it, and prints the image name.
load_edge_image() {
  local dir="$1" repo="${EDGE_REPO:-conjur-cloud-edge-versions-dist-release-local}"
  local bundle="secrets-manager-edge-${EDGE_VERSION}.tar.gz" image
  echo "Downloading Edge ${EDGE_VERSION} from ${repo}" >&2
  jf rt download --flat "${repo}/${EDGE_VERSION}/${bundle}" "${dir}/" > /dev/null
  [[ -s "${dir}/${bundle}" ]] || { echo "No ${bundle} in ${repo}/${EDGE_VERSION}" >&2; return 1; }

  image="$(docker load -i "${dir}/${bundle}" | sed -n 's/^Loaded image: //p' | tail -1)"
  [[ -n "${image}" ]] || { echo "docker load reported no image for ${bundle}" >&2; return 1; }
  echo "Loaded Edge image ${image} ($(docker image inspect --format '{{.Id}}' "${image}"))" >&2
  echo "${image}"
}

# Creates the Edge's state directory $1, owned by uid 5000, which the Edge runs as.
# A container sets the owner, so the agent needs no sudo and the directory is not
# world-writable.
make_data_dir() {
  local data_dir="$1"
  mkdir -p "${data_dir}"
  docker run --rm -v "${data_dir}:/data" busybox:1 chown -R 5000:5000 /data
}

# Starts container $1 from image $2 with its state in directory $3. The token goes
# to docker by name, so it stays out of the process arguments. It remains in the
# container's config, which `docker inspect` shows, until stop_edge.sh removes it.
run_edge() {
  local name="$1" image="$2" data_dir="$3"
  docker rm -f "${name}" > /dev/null 2>&1 || true
  EDGE_INITIAL_CREDS="${EDGE_TOKEN}" \
  docker run -d \
    --name "${name}" \
    -e CONJUR_CLOUD_URL="${CONJUR_TENANT_URL}/api" \
    -e EDGE_INITIAL_CREDS \
    -e COMMON_NAME="${name}" \
    -e SAN="${name}" \
    --mount type=bind,source="${data_dir}",target=/opt/edge/data \
    ${EDGE_DOCKER_NETWORK:+--network "${EDGE_DOCKER_NETWORK}"} \
    "${image}" > /dev/null
}

# Waits until Edge container $1 listens on 8443. The Edge exits early on a bad URL
# or token, so a running container alone does not mean it started.
wait_for_edge() {
  local name="$1"
  for _ in $(seq 1 60); do
    if [[ "$(docker inspect --format '{{.State.Running}}' "${name}" 2>/dev/null)" != "true" ]]; then
      break
    fi
    # The image has no shell tools to test the port, so connect from a container
    # on the same network, the way the test reaches it.
    if docker run --rm ${EDGE_DOCKER_NETWORK:+--network "${EDGE_DOCKER_NETWORK}"} busybox:1 \
         nc -z -w 3 "${name}" 8443 > /dev/null 2>&1; then
      echo "${name} is up: $(docker logs "${name}" 2>&1 | grep -m1 '^Version:' || echo 'version line not found')"
      return 0
    fi
    sleep 5
  done
  echo "${name} did not start" >&2
  docker logs --tail 50 "${name}" >&2 || true
  return 1
}

main "$@"
