#!/usr/bin/env bash
# Runs the Edge acceptance tests against an Edge.
#
# It loads a host and a variable on the tenant, rotates the host's API key, waits
# for the Edge to serve the variable, and runs the Go tests with the Edge URL and
# the host's credentials. The API key is never printed.
#
# Required environment:
#   CONJUR_TENANT_URL   tenant URL, without /api
#   CONJUR_TENANT_TOKEN base64 access token of a user that can load policy
#   CONJUR_TENANT_LOGIN login of that user
#   CONJUR_EDGE_URL     Edge URL, without /api, reachable from this script
#   TEST_IMAGE          image that runs `go test`
# Optional:
#   EDGE_DOCKER_NETWORK network the Edge container is on
#   EDGE_CONTAINER      Edge container name (default edge-test)
set -euo pipefail

readonly here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly account="conjur"
readonly host_id="data/edge-test-host"
readonly variable_id="data/edge-test-secret"

# Set by main.
work=""
network_args=()

main() {
  : "${CONJUR_TENANT_URL:?}" "${CONJUR_TENANT_TOKEN:?}" "${CONJUR_TENANT_LOGIN:?}" "${CONJUR_EDGE_URL:?}" "${TEST_IMAGE:?}"
  [[ -n "${EDGE_DOCKER_NETWORK:-}" ]] && network_args=(--network "${EDGE_DOCKER_NETWORK}")

  umask 077
  work="$(mktemp -d)"
  trap 'rm -rf "${work}"' EXIT

  local value="edge-$(date +%s)"
  load_policy "${value}"
  rotate_host_key "${work}/api-key"
  fetch_edge_certificate "${work}/edge-ca.pem"
  run_tests "${value}" "${work}/api-key" "${work}/edge-ca.pem"
}

# Runs the Conjur CLI against the tenant, with policy.yml mounted at /tmp/policy.yml.
# The token goes to docker by name, so it stays out of the process arguments that
# other users on the agent can list.
cli() {
  CONJUR_AUTHN_TOKEN="$(echo "${CONJUR_TENANT_TOKEN}" | base64 -d)" \
  docker run --rm -i \
    -v "${here}/policy.yml:/tmp/policy.yml:ro" \
    -e CONJUR_APPLIANCE_URL="${CONJUR_TENANT_URL}" \
    -e CONJUR_AUTHN_TOKEN \
    -e CONJUR_AUTHN_LOGIN="${CONJUR_TENANT_LOGIN}" \
    -e CONJUR_ACCOUNT="${account}" \
    -e CONJUR_AUTHN_TYPE=authn \
    cyberark/conjur-cli:latest "$@"
}

# Loads the test host and variable on the tenant and sets the variable to $1.
load_policy() {
  local value="$1"
  echo "Loading the test policy on the tenant"
  cli policy load -b data -f /tmp/policy.yml > /dev/null
  cli variable set -i "${variable_id}" -v "${value}" > /dev/null
}

# Rotates the test host's API key and writes it to $1.
rotate_host_key() {
  local key_file="$1" api_key
  echo "Rotating the test host's API key"
  cli host rotate-api-key --id "${host_id}" > "${work}/rotate.out"
  api_key="$(jq -r '.api_key // empty' "${work}/rotate.out" 2>/dev/null || true)"
  [[ -n "${api_key}" ]] || api_key="$(tr -d '[:space:]' < "${work}/rotate.out")"
  [[ -n "${api_key}" ]] || { echo "No API key came back from rotate-api-key" >&2; return 1; }
  printf '%s' "${api_key}" > "${key_file}"
}

# Writes the certificate of Edge host $1 (host:port) and its /api/info response
# to $2. The Edge's name resolves only on its Docker network, so this looks at it
# from a container there.
inspect_edge() {
  local edge_host="$1" out="$2"
  docker run --rm ${network_args[@]+"${network_args[@]}"} alpine:3 sh -c '
    apk add --no-cache -q openssl curl >/dev/null 2>&1 || exit 1
    openssl s_client -showcerts -connect "$1" < /dev/null 2>/dev/null | sed -ne "/-BEGIN CERTIFICATE-/,/-END CERTIFICATE-/p"
    echo "=====INFO====="
    curl -sS -k --max-time 15 "https://$1/api/info" 2>&1 | head -c 600
  ' _ "${edge_host}" > "${out}"
}

# Writes the Edge's PEM certificate to $1, and prints which Edge build answered so
# a result can be tied to a version.
fetch_edge_certificate() {
  local ca_file="$1" edge_host="${CONJUR_EDGE_URL#https://}" look="${work}/edge-look.out"
  local container="${EDGE_CONTAINER:-edge-test}"
  echo "Fetching the Edge's TLS certificate"
  # apk fails now and then when the Alpine mirror drops a connection, so retry.
  for _ in 1 2 3 4 5; do
    inspect_edge "${edge_host}" "${look}" || true
    sed -n '1,/=====INFO=====/p' "${look}" | sed '$d' > "${ca_file}"
    [[ -s "${ca_file}" ]] && break
    sleep 10
  done
  [[ -s "${ca_file}" ]] || { echo "Could not read the Edge's certificate from ${edge_host}" >&2; return 1; }

  echo "Edge container image: $(docker inspect --format '{{.Config.Image}} {{.Image}}' "${container}" 2>/dev/null || echo unknown)"
  echo "Edge image labels: $(docker inspect --format '{{json .Config.Labels}}' "${container}" 2>/dev/null || echo unknown)"
  echo "Edge /info: $(sed -n '/=====INFO=====/,$p' "${look}" | sed '1d')"
}

# Runs the Edge acceptance tests, retrying while the Edge receives the policy from
# the tenant. $1 is the variable's value, $2 the API key file, $3 the CA file.
run_tests() {
  local value="$1" key_file="$2" ca_file="$3"
  echo "Running the Edge acceptance tests against ${CONJUR_EDGE_URL}"
  for attempt in 1 2 3 4 5 6; do
    # TEST_IMAGE bundles the repo and its modules, and its entrypoint is `go test -v`.
    # The key goes to docker by name, so it stays out of the process arguments.
    if EDGE_HOST_KEY="$(cat "${key_file}")" \
       docker run --rm ${network_args[@]+"${network_args[@]}"} \
        -e EDGE_URL="${CONJUR_EDGE_URL}/api" \
        -e EDGE_ACCOUNT="${account}" \
        -e EDGE_CA_CERT="$(cat "${ca_file}")" \
        -e EDGE_HOST_LOGIN="host/${host_id}" \
        -e EDGE_HOST_KEY \
        -e EDGE_VARIABLE="${variable_id}" \
        -e EDGE_VALUE="${value}" \
        "${TEST_IMAGE}" \
        -tags edge -count=1 -run '^TestEdge' ./pkg/secrets/clients/conjur/; then
      echo "Edge acceptance tests passed on attempt ${attempt}"
      return 0
    fi
    echo "Attempt ${attempt} failed, waiting for the Edge to catch up"
    sleep 20
  done
  echo "Edge acceptance tests failed" >&2
  return 1
}

main "$@"
