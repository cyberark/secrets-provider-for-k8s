#!/bin/bash
set -euo pipefail

# Resolve deploy directory for use by functions (e.g. load_policy)
DEPLOY_DIR="$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")" && pwd)"

export KEY_VALUE_NOT_EXIST=" "
mkdir -p output

export PLATFORM="${PLATFORM:-kubernetes}"
export KIND="${KIND:-false}"

if [ "${PLATFORM}" = "kubernetes" ]; then
    cli_with_timeout="wait_for_it 300 kubectl"
    cli_without_timeout=kubectl
elif [ "${PLATFORM}" = "openshift" ]; then
    cli_with_timeout="wait_for_it 300 oc"
    cli_without_timeout=oc
fi

wait_for_it() {
  local timeout=$1
  local spacer=5
  shift
  if ! [ "${timeout}" = '-1' ]; then
    local times_to_run=$((timeout / spacer))

  for attempt in $(seq $times_to_run); do
      if cmd_output=$(eval "$@") ;
      then
        echo "$cmd_output"
        return 0
      fi
      sleep $spacer
    done

    # Last run evaluated. If this fails we return an error exit code to caller
    eval "$@"
  else
    echo "Waiting for '$*' forever"

    while ! eval "$@" > /dev/null; do
      sleep "${spacer}"
    done
    echo 'Success!'
  fi
}

# retry_command retries a transient/flaky command (e.g. a network call to an
# external chart repository) a few times with a delay between attempts,
# instead of failing the whole test run on the first blip.
retry_command() {
  local attempts=3
  local delay=10
  local n=1
  until "$@"; do
    if [[ $n -ge $attempts ]]; then
      echo "ERROR: command failed after ${attempts} attempts: $*" >&2
      return 1
    fi
    echo "WARN: command failed (attempt ${n}/${attempts}), retrying in ${delay}s: $*" >&2
    n=$((n + 1))
    sleep "$delay"
  done
}

check_env_var() {
  # If running KinD tests, registry variables are optional; do not fail on them.
  local var_name="$1"
  
  if [[ "${KIND}" = "true" ]]; then
    case "${var_name}" in
      DOCKER_REGISTRY_PATH|DOCKER_REGISTRY_URL|PULL_DOCKER_REGISTRY_PATH|IMAGE_PULL_SECRET)
        return 0
        ;;
    esac
  fi

  if [[ -z "${!var_name:-}" ]]; then
    echo "You must set $1 before running these scripts with the current options."
    exit 1
  fi
}

announce() {
  echo "++++++++++++++++++++++++++++++++++++++"
  echo ""
  echo "$@"
  echo ""
  echo "++++++++++++++++++++++++++++++++++++++"
}

has_namespace() {
  # We don't need a timeout here as false is a valid output.
  # Running with a timeout will run this command repeatedly for no reason, ending with the same result
  if $cli_without_timeout get namespace "$1" > /dev/null 2>&1; then
    true
  else
    false
  fi
}

set_namespace() {
  if [[ $# != 1 ]]; then
    printf "Error in %s/%s - expecting 1 arg.\n" "$(pwd)" $0
    exit 1
  fi
  $cli_with_timeout config set-context "$($cli_with_timeout config current-context)" --namespace="$1" > /dev/null
}

get_master_pod_name() {
  app_name=conjur-node
  if [ "$CONJUR_DEPLOYMENT" = "oss" ]; then
      app_name=conjur-oss
  fi
  get_pod_name "$CONJUR_NAMESPACE_NAME" app=$app_name,role=master
}

get_conjur_cli_pod_name() {
  get_pod_name "$CONJUR_NAMESPACE_NAME" 'app=conjur-cli'
}

runDockerCommand() {
  local cmd="$1"
  local interactive="${2:-}"
  local host_repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

  local docker_args
  if [[ "$interactive" == "true" ]]; then
    docker_args=(-it --rm)
  else
    docker_args=(--rm -i)
  fi
  
  # Network configuration for Kind
  if [[ "${KIND}" = "true" ]]; then
    if [[ "${E2E_AUTHN_IAM:-false}" = "true" || "${E2E_AUTHN_AZURE:-false}" = "true" ]]; then
      docker_args+=(--network host)
    else
      docker_args+=(--network "${KIND_DOCKER_NETWORK:-kind-network}")
    fi
    docker_args+=(-e CONTAINERIZED=true)
  fi
  
  # Environment variables (with defaults for optional registry vars)
  docker_args+=(
    -e KIND_DOCKER_NETWORK
    -e KIND_CLUSTER_NAME
    -e KIND_FORCE_CLEAN
    -e SKIP_KIND_CREATE
    -e E2E_AUTHN_IAM
    -e E2E_AUTHN_AZURE
    -e UNIQUE_TEST_ID
    -e CONJUR_APPLIANCE_IMAGE
    -e "SECRETS_PROVIDER_SOURCE_IMAGE=${SECRETS_PROVIDER_SOURCE_IMAGE:-}"
    -e CONJUR_LOG_LEVEL
    -e CONJUR_FOLLOWER_COUNT
    -e CONJUR_ACCOUNT
    -e AUTHENTICATOR_ID
    -e CONJUR_AUTHENTICATORS
    -e CONJUR_ADMIN_PASSWORD
    -e CONJUR_AUTHN_TYPE
    -e CONJUR_AUTHN_LOGIN
    -e SERVICE_ACCOUNT
    -e DEPLOY_MASTER_CLUSTER
    -e CONJUR_NAMESPACE_NAME
    -e CONJUR_START_TIMEOUT
    -e PLATFORM
    -e TEST_PLATFORM
    -e LOCAL_AUTHENTICATOR
    -e APP_NAMESPACE_NAME
    -e OPENSHIFT_URL
    -e OPENSHIFT_VERSION
    -e OPENSHIFT_USERNAME
    -e OPENSHIFT_PASSWORD
    -e "DOCKER_REGISTRY_PATH=${DOCKER_REGISTRY_PATH:-}"
    -e "DOCKER_REGISTRY_URL=${DOCKER_REGISTRY_URL:-}"
    -e "PULL_DOCKER_REGISTRY_PATH=${PULL_DOCKER_REGISTRY_PATH:-}"
    -e "PULL_DOCKER_REGISTRY_URL=${PULL_DOCKER_REGISTRY_URL:-}"
    -e GCLOUD_CLUSTER_NAME
    -e GCLOUD_ZONE
    -e GCLOUD_PROJECT_NAME
    -e AZURE_SUBSCRIPTION_ID
    -e AZURE_RESOURCE_GROUP
    -e MINIKUBE
    -e MINISHIFT
    -e DEV
    -e KIND
    -e TEST_NAME_PREFIX
    -e CONJUR_DEPLOYMENT
    -e RUN_IN_DOCKER
    -e LOAD_TEST
    -e SUMMON_ENV
    -e "HOST_REPO_ROOT=$host_repo_root"
    -e "IMAGE_PULL_SECRET=${IMAGE_PULL_SECRET:-}"
    -e INFRAPOOL_CONJUR_APPLIANCE_URL
    -e INFRAPOOL_CONJUR_AUTHN_TOKEN
    -e INFRAPOOL_CONJUR_AUTHN_LOGIN
    -e "TENANT_ID=${TENANT_ID:-}"
    -e "TENANT_NAME=${TENANT_NAME:-}"
    -e "TENANT_USER=${TENANT_USER:-}"
    -e "TENANT_PASSWORD=${TENANT_PASSWORD:-}"
    -e SECRETS_MODE
    -e LABELED_SECRETS
    -e SECRETS_REFRESH_INTERVAL
    -e DEV_HELM
    -e RELOADER_ENABLED
    -e RELOADER_DEPLOYMENT_REPLICAS
    -e RELOADER_ENABLE_HA
    -e RELOADER_WATCH_GLOBALLY
    -e LOG_LEVEL
    -e STOP_RUNNING_ENV
    -e TEMPLATE_OVERRIDE
    -e "HELM_TEST_APP_IMAGE=${HELM_TEST_APP_IMAGE:-busybox:latest}"
  )
  
  # Optional gcloud credentials
  if [[ -n "${GCLOUD_SERVICE_KEY:-}" && -f "${GCLOUD_SERVICE_KEY}" ]]; then
    docker_args+=(-e "GCLOUD_SERVICE_KEY=/tmp${GCLOUD_SERVICE_KEY}")
    docker_args+=(-v "${GCLOUD_SERVICE_KEY}:/tmp${GCLOUD_SERVICE_KEY}")
  fi
  
  # Volume mounts
  docker_args+=(
    -v /var/run/docker.sock:/var/run/docker.sock
    -v /tmp:/tmp
    -v ~/.config:/root/.config
    -v "$PWD/../helm":/helm
    -v "$PWD/..":/src
    -w /src/deploy
    "$TEST_RUNNER_IMAGE:$CONJUR_NAMESPACE_NAME"
  )
  
  # Execute command based on platform
  if [[ "${KIND}" = "true" ]]; then
    docker run "${docker_args[@]}" bash /src/deploy/runner_entrypoint.sh bash -lc "$cmd"
  elif [[ "$interactive" == "true" ]]; then
    docker run "${docker_args[@]}" bash -lc "
      ./platform_login.sh
      $cmd
    "
  else
    docker run "${docker_args[@]}" bash -c "
      ./platform_login.sh
      $cmd
    "
  fi
}

# Use after deploy with DEV=true; set SKIP_KIND_CREATE=true so runner_entrypoint attaches to existing KinD.
runDockerInteractiveCommand() {
  runDockerCommand "${1:-exec bash -il}" true
}

configure_cli_pod() {
  announce "Configuring Conjur CLI."

  conjur_node_name="conjur-master"
  if [ "$CONJUR_DEPLOYMENT" = "oss" ]; then
      conjur_node_name="conjur-oss"
  fi
  conjur_url="https://$conjur_node_name.$CONJUR_NAMESPACE_NAME.svc.cluster.local"

  conjur_cli_pod=$(get_conjur_cli_pod_name)

  $cli_with_timeout "exec $conjur_cli_pod -- sh -c \"echo y | conjur init self-hosted -a $CONJUR_ACCOUNT -u $conjur_url --self-signed --force\""

  $cli_with_timeout exec $conjur_cli_pod -- conjur login -i admin -p $CONJUR_ADMIN_PASSWORD
}

configure_conjur_url() {
  conjur_node_name="conjur-follower"
  if [ "$CONJUR_DEPLOYMENT" = "oss" ]; then
      conjur_node_name="conjur-oss"
  fi

  conjur_appliance_url=https://$conjur_node_name.$CONJUR_NAMESPACE_NAME.svc.cluster.local
  if [ "$CONJUR_DEPLOYMENT" = "cloud" ]; then
      CONJUR_AUTHN_TYPE=jwt  # must override default k8s authn type for Cloud
      conjur_appliance_url="${INFRAPOOL_CONJUR_APPLIANCE_URL}/api"
  fi

  export CONJUR_APPLIANCE_URL=$conjur_appliance_url

  if [ -z "${CONJUR_AUTHN_URL:-}" ]; then
    authn_type=${CONJUR_AUTHN_TYPE:-k8s}
    # GCP authenticator doesn't use a service ID
    if [ "$authn_type" = "gcp" ]; then
      conjur_authenticator_url=$CONJUR_APPLIANCE_URL/authn-$authn_type
    else
      conjur_authenticator_url=$CONJUR_APPLIANCE_URL/authn-$authn_type/$AUTHENTICATOR_ID
    fi
    export CONJUR_AUTHN_URL=$conjur_authenticator_url
  fi
  set +x
}

fetch_ssl_from_conjur() {
  if [[ "$CONJUR_DEPLOYMENT" != "cloud" ]]; then
    selector="role=follower"
    cert_location="/opt/conjur/etc/ssl/conjur.pem"
    if [ "$CONJUR_DEPLOYMENT" = "oss" ]; then
        selector="app=conjur-cli"
        cert_location="/home/cli/conjur-server.pem"
    fi
    conjur_pod_name="$(get_pod_name "$CONJUR_NAMESPACE_NAME" "$selector")"
    ssl_cert=$($cli_with_timeout "exec ${conjur_pod_name} --namespace $CONJUR_NAMESPACE_NAME -- cat $cert_location")
  else
    if [[ -z "${INFRAPOOL_CONJUR_APPLIANCE_URL:-}" ]]; then
      export INFRAPOOL_CONJUR_APPLIANCE_URL="https://$TENANT_NAME.secretsmgr.integration-cyberark.cloud"
    fi
    conjur_host="${INFRAPOOL_CONJUR_APPLIANCE_URL#https://}"
    ssl_cert=$(openssl s_client -showcerts -connect "${conjur_host}:443" < /dev/null 2>/dev/null | sed -ne '/-BEGIN CERTIFICATE-/,/-END CERTIFICATE-/p')
  fi
  export CONJUR_SSL_CERTIFICATE=$ssl_cert
}

setup_helm_environment() {
  set_namespace $CONJUR_NAMESPACE_NAME

  if [[ "${CONJUR_DEPLOYMENT}" = "cloud" ]]; then
    cloud_login
  fi

  configure_conjur_url

  ssl_location="conjur-server.pem"
  if [ "${DEV}" = "true" ]; then
    ssl_location="../conjur-server.pem"
  fi

  if [[ "${CONJUR_DEPLOYMENT}" = "cloud" ]]; then
    fetch_ssl_from_conjur
    if [[ -z "${CONJUR_SSL_CERTIFICATE:-}" ]]; then
      echo "Failed to fetch Conjur Cloud certificate."
      return 1
    fi
    printf "%s\n" "$CONJUR_SSL_CERTIFICATE" > "$ssl_location"
  else
    fetch_ssl_from_conjur
    # Save cert for later setting in Helm
    $cli_with_timeout "exec --namespace $CONJUR_NAMESPACE_NAME ${conjur_pod_name} -- cat $cert_location" > "$ssl_location"
    i=0
    while [[ ! -f "$ssl_location" || ! -s "$ssl_location" && $i -le 5 ]]; do
      i=$(( $i + 1 ))
      fetch_ssl_from_conjur
      # Save cert for later setting in Helm
      $cli_with_timeout "exec --namespace $CONJUR_NAMESPACE_NAME ${conjur_pod_name} -- cat $cert_location" > "$ssl_location"
    done
  fi

  set_namespace $APP_NAMESPACE_NAME

  if [[ "${DEV}" = "true" && "${DEV_HELM}" = "true" && "${SECRETS_MODE}" = "standalone" ]]; then
    announce "Building Helm chart dependencies"
    if ! command -v helm >/dev/null 2>&1; then
      echo "ERROR: helm not found in PATH; cannot build chart dependencies" >&2
      exit 1
    fi
    helm repo add stakater https://stakater.github.io/stakater-charts 2>/dev/null || true
    retry_command helm repo update
    retry_command helm dependency build ../helm/secrets-provider

    announce "Creating test namespaces/deployments"
    num_namespaces=5
    export TEST_NAMESPACE_PREFIX="test-namespace"
    for namespace_index in $(seq 1 "$num_namespaces"); do
      $cli_without_timeout create namespace "${TEST_NAMESPACE_PREFIX}-${namespace_index}" || true
      create_k8s_secret_for_helm_deployment "${TEST_NAMESPACE_PREFIX}-${namespace_index}"
      # If RELOADER_ENABLED is set, also create a test app in each namespace with reloader enabled
      if [[ "${RELOADER_ENABLED:-}" = "true" ]]; then
        export RELOADER_DEPLOYMENT_REPLICAS="${RELOADER_DEPLOYMENT_REPLICAS:-1}"
        export RELOADER_ENABLE_HA="${RELOADER_ENABLE_HA:-false}"
        export RELOADER_WATCH_GLOBALLY="${RELOADER_WATCH_GLOBALLY:-true}"
        K8S_SECRET="another-test-k8s-secret" deploy_helm_app "${TEST_NAMESPACE_PREFIX}-${namespace_index}"
      fi
    done
  fi
}

set_image_path() {
  image_path="$APP_NAMESPACE_NAME"
  if [[ "${KIND}" = "true" ]]; then
    export image_path
    return 0
  fi
  if [[ "${PLATFORM}" = "openshift" && "${DEV}" = "false" ]]; then
    # Image path needs to point to internal registry path to access image
    image_path="${PULL_DOCKER_REGISTRY_PATH}/${APP_NAMESPACE_NAME}"
  elif [[ "${PLATFORM}" = "kubernetes" && "${DEV}" = "false" ]]; then
    image_path="${DOCKER_REGISTRY_PATH}/${APP_NAMESPACE_NAME}"
  fi
  export image_path
}

fill_helm_chart() {
  helm_path="."
  if [ "${DEV}" = "false" ]; then
    helm_path=".."
  fi

  rm -rf "$helm_path/helm/secrets-provider/ci/test-values-$UNIQUE_TEST_ID.yaml"

  set_image_path

  if [ "${SECRETS_MODE}" = "standalone" ]; then
    template_file="$helm_path/helm/secrets-provider/ci/test-values-standalone-template.yaml"
    if [[ "${DEV}" = "true" ]]; then
      namespace_allowlist="${APP_NAMESPACE_NAME}"
      namespace_prefix="${TEST_NAMESPACE_PREFIX:-test-namespace}"
      for i in $(seq 1 "${num_namespaces:-5}"); do
        namespace_allowlist="${namespace_allowlist},${namespace_prefix}-${i}"
      done
      export NAMESPACE_ALLOWLIST="${NAMESPACE_ALLOWLIST:-${namespace_allowlist}}"
    else
      export NAMESPACE_ALLOWLIST="${NAMESPACE_ALLOWLIST:-$APP_NAMESPACE_NAME}"
    fi
  else
    template_file="$helm_path/helm/secrets-provider/ci/test-values-template.yaml"
    LABELS="${LABELS:-app: test-helm}"
  fi

  local helm_authn_login="${CONJUR_AUTHN_LOGIN:-}"
  if [[ "${CONJUR_DEPLOYMENT}" != "cloud" || "${CONJUR_AUTHN_TYPE}" != "jwt" ]]; then
    # In Cloud + jwt flows we intentionally omit CONJUR_AUTHN_LOGIN to use token app-property mode.
    helm_authn_login="${helm_authn_login:-host/conjur/authn-k8s/${AUTHENTICATOR_ID}/apps/${APP_NAMESPACE_NAME}/*/*}"
  else
    helm_authn_login="${helm_authn_login:-null}"
  fi

  i=0
  while [[ ! -f "$helm_path/helm/secrets-provider/ci/test-values-$UNIQUE_TEST_ID.yaml" && $i -le 5 ]]; do
    i=$(( $i + 1 ))
    sed -e "s#{{ SECRETS_PROVIDER_ROLE }}#${SECRETS_PROVIDER_ROLE:-"secrets-provider-role"}#g" \
      -e "s#{{ SECRETS_PROVIDER_ROLE_BINDING }}#${SECRETS_PROVIDER_ROLE_BINDING:-"secrets-provider-role-binding"}#g" \
      -e "s#{{ CREATE_SERVICE_ACCOUNT }}#${CREATE_SERVICE_ACCOUNT:-"true"}#g" \
      -e "s#{{ SERVICE_ACCOUNT }}#${SERVICE_ACCOUNT:-"secrets-provider-service-account"}#g" \
      -e "s#{{ K8S_SECRETS }}#${K8S_SECRETS:-"test-k8s-secret"}#g" \
      -e "s#{{ CONJUR_ACCOUNT }}#${CONJUR_ACCOUNT:-"cucumber"}#g" \
      -e "s#{{ CONJUR_APPLIANCE_URL }}#${CONJUR_APPLIANCE_URL:-"https://conjur-follower.${CONJUR_NAMESPACE_NAME}.svc.cluster.local/api"}#g" \
      -e "s#{{ CONJUR_AUTHN_URL }}#${CONJUR_AUTHN_URL:-"https://conjur-follower.${CONJUR_NAMESPACE_NAME}.svc.cluster.local/api/authn-k8s/${AUTHENTICATOR_ID}"}#g" \
      -e "s#{{ CONJUR_AUTHN_LOGIN }}#${helm_authn_login}#g"  \
      -e "s#{{ SECRETS_PROVIDER_SSL_CONFIG_MAP }}# ${SECRETS_PROVIDER_SSL_CONFIG_MAP:-"secrets-provider-ssl-config-map"}#g" \
      -e "s#{{ IMAGE_PULL_POLICY }}# ${IMAGE_PULL_POLICY:-"IfNotPresent"}#g" \
      -e "s#{{ IMAGE }}# ${IMAGE:-"$image_path/secrets-provider"}#g" \
      -e "s#{{ TAG }}# ${TAG:-"latest"}#g" \
      -e "s#{{ LABELS }}# ${LABELS:-""}#g" \
      -e "s#{{ DEBUG }}# ${DEBUG:-"false"}#g" \
      -e "s#{{ LOG_LEVEL }}# ${LOG_LEVEL:-"info"}#g" \
      -e "s#{{ RETRY_COUNT_LIMIT }}# ${RETRY_COUNT_LIMIT:-"5"}#g" \
      -e "s#{{ RETRY_INTERVAL_SEC }}# ${RETRY_INTERVAL_SEC:-"5"}#g" \
      -e "s#{{ IMAGE_PULL_SECRET }}# ${IMAGE_PULL_SECRET:-""}#g" \
      -e "s#{{ NAMESPACE_ALLOWLIST }}#${NAMESPACE_ALLOWLIST:-"*"}#g" \
      -e "s#{{ SECRETS_REFRESH_ENABLED }}#${SECRETS_REFRESH_ENABLED:-"true"}#g" \
      -e "s#{{ SECRETS_REFRESH_INTERVAL }}#${SECRETS_REFRESH_INTERVAL:-"5m"}#g" \
      -e "s#{{ REMOVE_DELETED_SECRETS_ENABLED }}#${REMOVE_DELETED_SECRETS_ENABLED:-"true"}#g" \
      -e "s#{{ RELOADER_ENABLED }}#${RELOADER_ENABLED:-"false"}#g" \
      -e "s#{{ RELOADER_DEPLOYMENT_REPLICAS }}#${RELOADER_DEPLOYMENT_REPLICAS:-"1"}#g" \
      -e "s#{{ RELOADER_ENABLE_HA }}#${RELOADER_ENABLE_HA:-"false"}#g" \
      -e "s#{{ RELOADER_WATCH_GLOBALLY }}#${RELOADER_WATCH_GLOBALLY:-"false"}#g" \
      "$template_file" > "$helm_path/helm/secrets-provider/ci/test-values-$UNIQUE_TEST_ID.yaml"
  done
}

fill_helm_chart_no_override_defaults() {
  local helm_authn_login="${CONJUR_AUTHN_LOGIN:-}"
  if [[ "${CONJUR_DEPLOYMENT}" != "cloud" || "${CONJUR_AUTHN_TYPE}" != "jwt" ]]; then
    # In Cloud + jwt flows we intentionally omit CONJUR_AUTHN_LOGIN to use token app-property mode.
    helm_authn_login="${helm_authn_login:-host/conjur/authn-k8s/${AUTHENTICATOR_ID}/apps/${APP_NAMESPACE_NAME}/*/*}"
  else
    helm_authn_login="${helm_authn_login:-null}"
  fi

  rm -rf "../helm/secrets-provider/ci/take-default-test-values-$UNIQUE_TEST_ID.yaml"

  i=0
  while [[ ! -f "../helm/secrets-provider/ci/take-default-test-values-$UNIQUE_TEST_ID.yaml" && $i -le 5 ]]; do
    i=$(( $i + 1 ))
    sed -e "s#{{ K8S_SECRETS }}#${K8S_SECRETS}#g" \
      -e "s#{{ CONJUR_ACCOUNT }}#${CONJUR_ACCOUNT}#g" \
      -e "s#{{ LABELS }}# ${LABELS}#g" \
      -e "s#{{ CONJUR_APPLIANCE_URL }}#${CONJUR_APPLIANCE_URL}#g" \
      -e "s#{{ CONJUR_AUTHN_URL }}#${CONJUR_AUTHN_URL}#g" \
      -e "s#{{ CONJUR_AUTHN_LOGIN }}# ${helm_authn_login}#g"  \
      "../helm/secrets-provider/ci/take-default-test-values-template.yaml" > "../helm/secrets-provider/ci/take-default-test-values-$UNIQUE_TEST_ID.yaml"
  done
}

fill_helm_chart_test_image() {
  rm -rf "../helm/secrets-provider/ci/take-image-values-$UNIQUE_TEST_ID.yaml"

  i=0
  while [[ ! -f "../helm/secrets-provider/ci/take-image-values-$UNIQUE_TEST_ID.yaml" && $i -le 5 ]]; do
    i=$(( $i + 1 ))
    sed -e "s#{{ IMAGE }}#${IMAGE}#g" \
      -e "s#{{ TAG }}#${TAG}#g" \
      -e "s#{{ IMAGE_PULL_POLICY }}#${IMAGE_PULL_POLICY}#g" \
      "../helm/secrets-provider/ci/take-image-values-template.yaml" > "../helm/secrets-provider/ci/take-image-values-$UNIQUE_TEST_ID.yaml"
  done
}

deploy_chart() {
  pushd ../
    set -x
    fill_helm_chart
    helm install -f "helm/secrets-provider/ci/test-values-$UNIQUE_TEST_ID.yaml" \
      secrets-provider ./helm/secrets-provider \
      --set-file environment.conjur.sslCertificate.value="conjur-server.pem"
    set +x
  popd
}

set_config_directory_path() {
  export DEV_CONFIG_DIR="dev/config/k8s"
  export CONFIG_DIR="config/k8s"
  if [[ "$PLATFORM" = "openshift" ]]; then
    export CONFIG_DIR="config/openshift"
  fi
}

deploy_helm_app() {
  local namespace="${1:-$APP_NAMESPACE_NAME}"
  set_config_directory_path

  helm_app_path="../$CONFIG_DIR/helm-app.yaml"
  if [ "${DEV}" = "true" ]; then
      helm_app_path="test/$CONFIG_DIR/helm-app.yaml"
  fi

  sed -e "s#{{ SERVICE_ACCOUNT }}#${SERVICE_ACCOUNT:-"default"}#g" $helm_app_path |
  sed -e "s#{{ K8S_SECRET }}#${K8S_SECRET:-"test-k8s-secret"}#g" |
  sed -e "s#{{ TEST_APP_IMAGE }}#${HELM_TEST_APP_IMAGE:-busybox:latest}#g" |
  $cli_with_timeout apply -n "${namespace}" -f -
}

create_k8s_role() {
  CONFIG_DIR="config/k8s"
  if [[ "$PLATFORM" = "openshift" ]]; then
    CONFIG_DIR="config/openshift"
  fi

  id=${1:-""}
  sed -e "s#{{ ID }}#${id}#g" "../$CONFIG_DIR/secrets-access-role.yaml" |
  sed -e "s#{{ APP_NAMESPACE_NAME }}#${APP_NAMESPACE_NAME}#g" |
  $cli_with_timeout create -f -
}

create_k8s_secret_for_helm_deployment() {
  local namespace="${1:-$APP_NAMESPACE_NAME}"
  helm_app_path="../config/k8s_secret.yml"
  if [ "${DEV}" = "true" ]; then
    helm_app_path="test/config/k8s_secret.yml"
  fi

  $cli_with_timeout apply -n "${namespace}" -f "$helm_app_path"
}

create_secret_access_role() {
  echo "Creating secrets access role"
  wait_for_it 600  "$CONFIG_DIR/secrets-access-role.sh.yml | $cli_without_timeout apply -f -"
}

create_secret_access_role_binding() {
  echo "Creating secrets access role binding"
  wait_for_it 600  "$CONFIG_DIR/secrets-access-role-binding.sh.yml | $cli_without_timeout apply -f -"
}

set_conjur_secret() {
  SECRET_NAME=$1
  SECRET_VALUE=$2
  echo "Set secret '$SECRET_NAME' to '$SECRET_VALUE'"
  cli_exec variable set -i "$SECRET_NAME" -v "$SECRET_VALUE"
}

delete_test_secret() {
  load_policy "conjur-delete-secret" "root"
}

restore_test_secret() {
  load_policy "conjur-secrets" "root"
}

load_policy() {
  local filename=$1
  local branch=$2
  local policy_dir

  policy_dir="$DEPLOY_DIR/policy"
  mkdir -p "$policy_dir/generated"
  "$policy_dir/templates/$filename.template.sh.yml" > "$policy_dir/generated/$APP_NAMESPACE_NAME.$filename.yml"

  if [[ "$CONJUR_DEPLOYMENT" != "cloud" ]]; then
    set_namespace "$CONJUR_NAMESPACE_NAME"
    conjur_cli_pod=$(get_conjur_cli_pod_name)
    $cli_with_timeout "exec $conjur_cli_pod -- rm -rf /tmp/policy"
    $cli_with_timeout cp "$policy_dir" "$conjur_cli_pod:/tmp/policy"
    set_namespace "$APP_NAMESPACE_NAME"
  fi

  cli_exec policy load -b "$branch" -f "/tmp/policy/generated/$APP_NAMESPACE_NAME.$filename.yml"
}

yaml_print_key_name_value() {
  spaces=$1
  key_name=${2:-""}
  key_value=${3:-""}

  if [ -z "$key_name" ]
  then
     echo ""
  else
    printf "$spaces- name: $key_name\n"
    if [ -z "$key_value" ]
    then
       echo ""
    else
       echo "$spaces  value: $key_value"
    fi
  fi
}

test_secret_is_provided() {
  secret_value=$1
  variable_name="${2:-data/secrets/test_secret}"
  environment_variable_name="${3:-TEST_SECRET}"

  set_namespace "$CONJUR_NAMESPACE_NAME"
  conjur_cli_pod=$(get_conjur_cli_pod_name)
  $cli_with_timeout "exec $conjur_cli_pod -- conjur variable set -i \"$variable_name\" -v $secret_value"

  set_namespace "$APP_NAMESPACE_NAME"
  deploy_env

  echo "Verifying pod test_env has environment variable '$environment_variable_name' with value '$secret_value'"
  pod_name="$(get_pod_name "$APP_NAMESPACE_NAME" 'app=test-env')"
  verify_secret_value_in_pod "$pod_name" "$environment_variable_name" "$secret_value"
}

verify_secret_value_in_pod() {
  pod_name=$1
  environment_variable_name=$2
  expected_value=$3

  if [[ $expected_value == "" ]] ; then
    # Ensure that the secret is empty by using 'grep -v .'
    expected_value="-v ."
  fi

  actual_value=$($cli_with_timeout "exec -n $APP_NAMESPACE_NAME ${pod_name} -- \
      printenv | grep $environment_variable_name | cut -d '=' -f 2-")
  echo "Actual value: $actual_value"
      
  $cli_with_timeout "exec -n $APP_NAMESPACE_NAME ${pod_name} -- \
    printenv | grep $environment_variable_name | cut -d '=' -f 2- | grep $expected_value"
}

get_app_logs_container() {
    echo "Get logs from the Secrets Provider container"
    if ! has_namespace "$APP_NAMESPACE_NAME"; then
      echo "App namespace $APP_NAMESPACE_NAME not found. Secrets Provider logs were unable to be retrieved"
      return 0
    fi
    set_namespace "$APP_NAMESPACE_NAME"
    helm=$(helm ls -q)
    $cli_without_timeout get pods
    _out_stem="${UNIQUE_TEST_ID:+$UNIQUE_TEST_ID-}$SUMMON_ENV"

    if [[ -z "$helm" ]]; then
      pod_name=$($cli_without_timeout get pods --selector app=test-env --no-headers 2>/dev/null | awk '{print $1}' )
      echo "pod_name="$pod_name

      if [[ $pod_name != "" ]]; then
        $cli_without_timeout describe pod $pod_name
        $cli_without_timeout get events
        $cli_without_timeout logs $pod_name -c cyberark-secrets-provider-for-k8s --tail 1000
        $cli_without_timeout logs $pod_name -c cyberark-secrets-provider-for-k8s > "output/${_out_stem}-secrets-provider-logs.txt"
      fi
    else
      pod_name=$($cli_without_timeout get pods --selector app=test-helm --no-headers 2>/dev/null | awk '{print $1}' )
      echo "pod_name="$pod_name

      if [[ $pod_name != "" ]]; then
        $cli_without_timeout describe pod $pod_name
        $cli_without_timeout get events
        $cli_without_timeout logs $pod_name -c cyberark-secrets-provider-for-k8s --tail 1000
        $cli_without_timeout logs $pod_name  > "output/${_out_stem}-secrets-provider-logs-with-helm.txt"
      fi
    fi
}

get_conjur_logs_container() {
    echo "Get logs from the DAP Follower/Conjur container(s)"
    if ! has_namespace "$CONJUR_NAMESPACE_NAME"; then
      echo "Conjur namespace $CONJUR_NAMESPACE_NAME not found. DAP Follower/Conjur logs were unable to be retrieved"
      return 0
    fi
    set_namespace "$CONJUR_NAMESPACE_NAME"
    selector="role=follower"

    if [ "$CONJUR_DEPLOYMENT" = "oss" ]; then
      selector="app=conjur-oss"
    fi

    $cli_without_timeout get pods
    $cli_with_timeout get pods --selector=$selector --no-headers
    pod_list=$($cli_without_timeout get pods --selector=$selector --no-headers | awk '{ print $1 }')

    if [[ -z "$pod_list" ]]; then
      echo "Pod doesn't exist. DAP Follower/Conjur logs were unable to be retrieved"
    else
      _out_stem="${UNIQUE_TEST_ID:+$UNIQUE_TEST_ID-}$SUMMON_ENV"
      if [ "$CONJUR_DEPLOYMENT" = "oss" ]; then
        $cli_without_timeout logs $pod_list -c conjur > "output/${_out_stem}-$pod_list-logs.txt"
      else
        #Fetch multiple container logs for case where there are more than one DAP Follower
        for pod in $pod_list
        do
          $cli_without_timeout logs $pod  > "output/${_out_stem}-$pod-logs.txt"
        done
      fi
    fi
}

get_logs() {
    echo "Fetching all success / error logs"
    get_conjur_logs_container
    get_app_logs_container
}

# Return the pods information of the test-env without the headers
# For example: 'test-app-5-fab52b20-0 secret-provider-0 1/1 Running 1 20m'
get_pods_info() {
  $cli_with_timeout get pods \
    --namespace="$APP_NAMESPACE_NAME" \
    --selector app=test-env \
    --no-headers
}

# Return the pod name of a given namespace and app name
# For example: 'secret-provider-0'
get_pod_name() {
  local namespace=$1
  local selector=$2

  pod_name=$(
    $cli_with_timeout get pods \
      --namespace="${namespace}" \
      --selector "${selector}" \
      -o jsonpath='{.items[].metadata.name}'
  )

  if [[ -z $pod_name ]]; then
    echo "Unable to find ${selector} in namespace ${namespace} - aborting."
    $cli_with_timeout describe pods --namespace="${namespace}"
    exit 1
  fi

  echo "${pod_name}"
}

# Waits until the given job has completed its deployment
wait_for_job() {
  local job_name=$1

  echo "Waiting for job $job_name to complete"

  # we use $cli_without_timeout as we give the timeout as input to the 'wait' command
  # In case the job fails to complete we print the error
  if ! $cli_without_timeout wait --for=condition=complete --timeout=300s job/"$job_name" ; then
    pod_name="$(get_pod_name "$APP_NAMESPACE_NAME" "job-name=$job_name")"
    echo "Printing details on the failing job"
    $cli_without_timeout describe pod "$pod_name"
    echo "Printing logs of the failing pod"
    $cli_without_timeout logs "$pod_name"
  fi
}

deploy_env() {
  export SECRETS_MODE=${SECRETS_MODE:-"k8s"}
  export TEMPLATE_OVERRIDE=${TEMPLATE_OVERRIDE:-""}
  local yaml_template_name="test-env"

  case $SECRETS_MODE in
    "k8s")
      yaml_template_name="test-env"
      ;;
    "k8s-rotation")
      yaml_template_name="test-env-k8s-rotation"
      ;;
    "p2f")
      yaml_template_name="test-env-push-to-file"
      ;;
    "p2f-rotation")
      yaml_template_name="test-env-p2f-rotation"
      ;;
    *)
      echo "Invalid or missing SECRETS_MODE variable. Allowed values are: k8s, k8s-rotation, p2f, p2f-rotation, standalone."
      echo "Deploying with default config (k8s)."
      ;;
  esac

  if [ ! -z "$TEMPLATE_OVERRIDE" ]
  then
    yaml_template_name="$TEMPLATE_OVERRIDE"
  fi

  generate_manifest_and_deploy $yaml_template_name
}

generate_manifest_and_deploy() {
  local yaml_template_name=$1
  local deployment_name="test-env"

  configure_conjur_url

  if [[ "$DEV" = "true" ]]; then
    if [[ "$CONJUR_DEPLOYMENT" = "cloud" && "$CONJUR_AUTHN_TYPE" = "jwt" ]]; then
      # Unset when using JWT with token-app-property to avoid forcing a host identity.
      unset CONJUR_AUTHN_LOGIN
    else
      export CONJUR_AUTHN_LOGIN="${CONJUR_AUTHN_LOGIN:-host/conjur/authn-k8s/${AUTHENTICATOR_ID}/apps/${APP_NAMESPACE_NAME}/*/*}"
    fi
    echo "Generating manifest"
    mkdir -p $DEV_CONFIG_DIR/generated
    "$DEV_CONFIG_DIR/$yaml_template_name.sh.yml" > "$DEV_CONFIG_DIR/generated/$yaml_template_name.yml"
    $cli_with_timeout apply -f "$DEV_CONFIG_DIR/generated/$yaml_template_name.yml"

    $cli_with_timeout "get pods --namespace=$APP_NAMESPACE_NAME --selector app=$deployment_name --no-headers | wc -l"
  else
    wait_for_it 600 "$CONFIG_DIR/$yaml_template_name.sh.yml | $cli_without_timeout apply -f -" || true

    expected_num_replicas=`$CONFIG_DIR/$yaml_template_name.sh.yml |  awk '/replicas:/ {print $2}' `
    
    # Deployment (Deployment for k8s and DeploymentConfig for Openshift) might fail on error flows, even before creating the pods. If so, re-deploy.
    $cli_with_timeout "get deployment $deployment_name -o jsonpath={.status.replicas} | grep '^${expected_num_replicas}$'|| $cli_without_timeout rollout restart deployment $deployment_name"

    echo "Expecting $expected_num_replicas deployed pods"
    $cli_with_timeout "get pods --namespace=$APP_NAMESPACE_NAME --selector app=$deployment_name --no-headers | wc -l | grep $expected_num_replicas"
  fi
}

set_namespace_exp() {
  # Set the namespace label to expire in an hour. This tells the cleanup job
  # that it can safely delete this namespace after that time.
  local namespace=$1
  local fmt="+%Y-%m-%dT%H%M%SZ"
  local now_epoch
  local exp_epoch
  now_epoch=$(date -u +%s)
  exp_epoch=$((now_epoch + 3600))
  exp=$(date -u -d "@${exp_epoch}" $fmt 2>/dev/null || date -u -r "${exp_epoch}" $fmt)
  $cli_with_timeout "label namespace $namespace safely_delete_after=$exp"
}

cloud_login() {
  unset CONJUR_AUTHN_LOGIN

  if [[ -z "${INFRAPOOL_CONJUR_APPLIANCE_URL:-}" && -n "${TENANT_NAME:-}" ]]; then
    discovered_appliance_url=$(curl -sS "https://platform-discovery.integration-cyberark.cloud/api/public/tenant-discovery?bySubdomain=${TENANT_NAME}&allEndpoints=true" \
      | jq -r '.services[] | select(.service_name=="secrets_manager") | .endpoints[] | select(.type=="main" and .is_active == true) | .api' \
      | head -n 1 | sed -e 's#/api$##' -e 's#/$##')
    if [[ -z "${discovered_appliance_url}" || "${discovered_appliance_url}" == "null" ]]; then
      echo "Falling back to default tenant secrets manager host for ${TENANT_NAME}" >&2
      discovered_appliance_url="https://$TENANT_NAME.secretsmgr.integration-cyberark.cloud"
    fi
    INFRAPOOL_CONJUR_APPLIANCE_URL="$discovered_appliance_url"
  fi

  # Trim trailing slash and api from the appliance url
  if [[ -n "${INFRAPOOL_CONJUR_APPLIANCE_URL:-}" ]]; then
    INFRAPOOL_CONJUR_APPLIANCE_URL="${INFRAPOOL_CONJUR_APPLIANCE_URL%/api}"
    INFRAPOOL_CONJUR_APPLIANCE_URL="${INFRAPOOL_CONJUR_APPLIANCE_URL%/}"
  fi

  if [[ -n "${INFRAPOOL_CONJUR_APPLIANCE_URL:-}" ]]; then
    export INFRAPOOL_CONJUR_APPLIANCE_URL
  fi

  # If token is already set from CI, fetch the SSL certificate and exit
  if [[ -n "${INFRAPOOL_CONJUR_AUTHN_TOKEN:-}" ]]; then
    if [[ -z "${INFRAPOOL_CONJUR_APPLIANCE_URL:-}" ]]; then
      echo "Missing INFRAPOOL_CONJUR_APPLIANCE_URL for Conjur Cloud auth" >&2
      exit 1
    fi

    # Fetch the SSL certificate from Conjur Cloud
    conjur_host="${INFRAPOOL_CONJUR_APPLIANCE_URL#https://}"
    conjur_host="${conjur_host#http://}"
    ssl_cert=$(openssl s_client -showcerts -connect "${conjur_host}:443" < /dev/null 2>/dev/null | sed -ne '/-BEGIN CERTIFICATE-/,/-END CERTIFICATE-/p')
    export CONJUR_SSL_CERTIFICATE=$ssl_cert
    return
  fi

  check_env_var "TENANT_ID"
  check_env_var "TENANT_NAME"
  check_env_var "TENANT_USER"
  check_env_var "TENANT_PASSWORD"

  echo "StartAuthentication request..."
  resp=$(curl --request POST \
      --url https://$TENANT_ID.id.integration-cyberark.cloud/Security/StartAuthentication \
      --header 'Accept: application/json' \
      --header 'Content-Type: application/json' \
      --data "{ \"TenantId\": \"$TENANT_ID\", \"Version\": \"1.0\", \"User\": \"$TENANT_USER\" }")
  session_id=$(echo "$resp" | jq -r '.Result.SessionId')
  mech_id=$(echo "$resp" | jq -r '.Result.Challenges[0].Mechanisms[0].MechanismId')
  echo
  echo "AdvanceAuthentication request..."
  resp=$(curl --request POST \
    --url https://$TENANT_ID.id.integration-cyberark.cloud/Security/AdvanceAuthentication \
    --header 'Accept: application/json' \
    --header 'Content-Type: application/json' \
    --data "{
    \"Action\": \"Answer\",
    \"Answer\": \"$TENANT_PASSWORD\",
    \"MechanismId\": \"$mech_id\",
    \"SessionId\": \"$session_id\",
    \"TenantId\": \"$TENANT_ID\",
    \"PersistentLogin\": true
  }")
  identity_token=$(echo "$resp" | jq -r '.Result.Token')
  echo
  echo "Identity Token:\n$identity_token"
  echo
  echo "Authenticating to Conjur Cloud..."
  conjur_token=$(curl --request POST \
    --url "${INFRAPOOL_CONJUR_APPLIANCE_URL}/api/authn-oidc/cyberark/conjur/authenticate" \
    --header 'Accept-Encoding: base64' \
    --header 'Content-Type: application/x-www-form-urlencoded' \
    --data "id_token=$identity_token")
  echo "Conjur Token:\n$conjur_token"


  # Exit the token retrieval failed
  if [[ -z "$conjur_token" ]]; then
    echo "Failed to retrieve Conjur token"
    exit 1
  fi

  # Export the required variables
  export INFRAPOOL_CONJUR_AUTHN_TOKEN="$conjur_token"
  export INFRAPOOL_CONJUR_AUTHN_LOGIN="$TENANT_USER"
  # These are set in bootstrap.env but seem to get overridden currently
  export CONJUR_DEPLOYMENT=cloud
  export CONJUR_ACCOUNT=conjur
  export SERVICE_ACCOUNT=${APP_NAMESPACE_NAME}-sa
  unset CONJUR_AUTHN_LOGIN
  export CONJUR_AUTHN_TYPE=jwt

  # Fetch the SSL certificate from Conjur Cloud
  conjur_host="${INFRAPOOL_CONJUR_APPLIANCE_URL#https://}"
  conjur_host="${conjur_host#http://}"
  ssl_cert=$(openssl s_client -showcerts -connect "${conjur_host}:443" < /dev/null 2>/dev/null | sed -ne '/-BEGIN CERTIFICATE-/,/-END CERTIFICATE-/p')
  export CONJUR_SSL_CERTIFICATE=$ssl_cert
}

cli_exec() {
  if [[ "$CONJUR_DEPLOYMENT" = "cloud" ]]; then
    local policy_dir
    if [[ -n "${HOST_REPO_ROOT:-}" ]]; then
      policy_dir="${HOST_REPO_ROOT}/deploy/policy"
    else
      policy_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/deploy/policy"
    fi
    docker run --rm -i -v "$policy_dir:/tmp/policy:ro" \
      -e CONJUR_APPLIANCE_URL="$INFRAPOOL_CONJUR_APPLIANCE_URL" \
      -e CONJUR_AUTHN_TOKEN="$(echo "$INFRAPOOL_CONJUR_AUTHN_TOKEN" | base64 -d)" \
      -e CONJUR_AUTHN_LOGIN="$INFRAPOOL_CONJUR_AUTHN_LOGIN" \
      -e CONJUR_ACCOUNT \
      -e CONJUR_AUTHN_TYPE=authn \
      cyberark/conjur-cli:latest \
      "$@"
  else
    set_namespace "$CONJUR_NAMESPACE_NAME"
    configure_cli_pod
    $cli_with_timeout "exec $(get_conjur_cli_pod_name) -- conjur $*"
    set_namespace "$APP_NAMESPACE_NAME"
  fi
}
