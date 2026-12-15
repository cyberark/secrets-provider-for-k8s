#!/usr/bin/env groovy
@Library("product-pipelines-shared-library") _

def productName = 'Secrets Provider for Kubernetes'
def productTypeName = 'Conjur Enterprise'

// Runs body, retrying twice after a 30 second wait. An abort is not retried.
// The shared tenant job fails intermittently while it gets its own token, and
// deletes the tenant when it does. The token steps build an image on the agent,
// which fails when the Alpine mirror drops a connection.
def withRetries(String what, Closure body) {
  def attempts = 3
  for (int attempt = 1; attempt <= attempts; attempt++) {
    try {
      return body()
    } catch (org.jenkinsci.plugins.workflow.steps.FlowInterruptedException e) {
      throw e
    } catch (e) {
      if (attempt == attempts) {
        throw e
      }
      echo "${what} failed (attempt ${attempt} of ${attempts}): ${e.message}"
      sleep(time: 30, unit: 'SECONDS')
    }
  }
}

// Set by the Edge stage. They are bound here so the post block can read them
// when an earlier stage failed before the Edge stage ran.
TENANT = null
CLOUD_CONJUR_TOKEN = null

// Automated release, promotion and dependencies
properties([
  // Include the automated release parameters for the build
  release.addParams(),
  // Dependencies of the project that should trigger builds
  dependencies([
    'conjur-enterprise/conjur-opentelemetry-tracer',
    'conjur-enterprise/conjur-authn-k8s-client',
    'conjur-enterprise/conjur-api-go',
    'conjur-enterprise/conjur'
  ])
])

// Performs release promotion.  No other stages will be run
if (params.MODE == "PROMOTE") {
  release.promote(params.VERSION_TO_PROMOTE) { infrapool, sourceVersion, targetVersion, assetDirectory ->
    // Any assets from sourceVersion Github release are available in assetDirectory
    // Any version number updates from sourceVersion to targetVersion occur here
    // Any publishing of targetVersion artifacts occur here
    // Anything added to assetDirectory will be attached to the Github Release

    env.INFRAPOOL_PRODUCT_NAME = "${productName}"
    env.INFRAPOOL_DD_PRODUCT_TYPE_NAME = "${productTypeName}"

    def scans = [:]

    scans["Scan main Docker image"] = {
      runSecurityScans(infrapool,
        image: "registry.tld/secrets-provider-for-k8s:${sourceVersion}",
        buildMode: params.MODE,
        branch: env.BRANCH_NAME)
    }

    scans["Scan redhat Docker image"] = {
      runSecurityScans(infrapool,
      image: "registry.tld/secrets-provider-for-k8s-redhat:${sourceVersion}",
      buildMode: params.MODE,
      branch: env.BRANCH_NAME)
    }

    parallel(scans)

    // Pull existing images from internal registry in order to promote
    infrapool.agentSh """
      export PATH="release-tools/bin:${PATH}"
      docker pull registry.tld/secrets-provider-for-k8s:${sourceVersion}
      docker pull registry.tld/secrets-provider-for-k8s-redhat:${sourceVersion}
      # Promote source version to target version.
      summon ./bin/publish --promote --source ${sourceVersion} --target ${targetVersion}
    """

    dockerImages = "docker-image*.tar"
    // Place the Docker image(s) onto the Jenkins agent and sign them
    infrapool.agentGet from: "${assetDirectory}/${dockerImages}", to: "./"
    signArtifacts patterns: ["${dockerImages}"]
    // Copy the docker images and signed artifacts (.sig) back to
    // infrapool and into the assetDirectory for release promotion
    dockerImageLocation = pwd() + "/docker-image*.tar*"
    infrapool.agentPut from: "${dockerImageLocation}", to: "${assetDirectory}"
    // Resolve ownership issue before promotion
    sh 'git config --global --add safe.directory ${PWD}'
  }

  // Copy Github Enterprise release to Github
  release.copyEnterpriseRelease(params.VERSION_TO_PROMOTE)
  return
}

pipeline {
  agent { label 'conjur-enterprise-common-agent' }

  options {
    timestamps()
    // We want to avoid running in parallel.
    // When we have 2 build running on the same environment (gke env only) in parallel,
    // we get the error "gcloud crashed : database is locked"
    disableConcurrentBuilds()
    buildDiscarder(logRotator(numToKeepStr: '30'))
    timeout(time: 3, unit: 'HOURS')
  }

  environment {
    // Sets the MODE to the specified or autocalculated value as appropriate
    MODE = release.canonicalizeMode()

    // Values to direct scan results to the right place in DefectDojo
    INFRAPOOL_PRODUCT_NAME = "${productName}"
    INFRAPOOL_PRODUCT_TYPE_NAME = "${productTypeName}"

    // Allow Go to switch to the toolchain version required by go.mod (1.27.4).
    // The shared CI agent image ships Go 1.27.2 with GOTOOLCHAIN=local; 'auto'
    // lets the toolchain manager satisfy the go.mod minimum without a DevOps
    // agent-image rebuild.
    GOTOOLCHAIN = 'auto'
  }

  triggers {
    cron(getDailyCronString())
    parameterizedCron(getWeeklyCronString("H(1-5)","%MODE=RELEASE;TEST_KIND_AUTHN_IAM=true;TEST_KIND_AUTHN_AZURE=true"))
  }

  parameters {
    booleanParam(name: 'TEST_E2E', defaultValue: true, description: 'Run KinD-based e2e tests on a branch (OSS and Enterprise)')

    booleanParam(name: 'TEST_GKE', defaultValue: false, description: 'Run e2e tests on GKE (OSS and Enterprise)')

    booleanParam(name: 'TEST_OCP_NEXT', defaultValue: false, description: 'Run Enterprise tests against our running "next version" of Openshift')

    booleanParam(name: 'TEST_OCP_OLDEST', defaultValue: false, description: 'Run Enterprise tests against our running "oldest version" of Openshift')

    booleanParam(name: 'TEST_KIND_AUTHN_IAM', defaultValue: false, description: 'Run KinD-based authn-iam e2e tests (requires AWS-capable Jenkins executor/IMDS)')

    booleanParam(name: 'TEST_KIND_AUTHN_AZURE', defaultValue: false, description: 'Run KinD-based authn-azure e2e tests (requires Azure-capable Jenkins executor/IMDS)')

    booleanParam(name: 'TEST_LOAD', defaultValue: false, description: 'Run KinD resource-profiling load tests for resource sizing')

    booleanParam(name: 'TEST_EDGE', defaultValue: false, description: 'Run V2 batch retrieval against an Edge connected to a new Conjur Cloud tenant. Creates and deletes a tenant.')
    string(name: 'EDGE_VERSION', defaultValue: '1.9.3', description: 'Edge release from conjur-cloud-edge-versions-dist-release-local to test against when TEST_EDGE is set.')
  }

  stages {
    stage('Scan for internal URLs') {
      steps {
        script {
          detectInternalUrls()
        }
      }
    }

    stage('Get InfraPool ExecutorV2 Agent') {
      steps {
        script {
          // Must outlive the 3 hour build timeout above: the previous 2 hour lease
          // expired mid-stage, failing green builds with "closed by remote host".
          INFRAPOOL_EXECUTORV2_AGENT_0 = getInfraPoolAgent.connected(type: "ExecutorV2", quantity: 1, duration: 3)[0]

          // Request additional executors for cloud specific tests
          if (params.TEST_KIND_AUTHN_AZURE) {
            INFRAPOOL_AZURE_EXECUTORV2_AGENT_0 = getInfraPoolAgent.connected(type: "AzureExecutorV2", quantity: 1, duration: 2)[0]
          }
        }
      }
    }

    // Aborts any builds triggered by another project that wouldn't include any changes
    stage ("Skip build if triggering job didn't create a release") {
      when {
        expression {
          MODE == "SKIP"
        }
      }
      steps {
        script {
          currentBuild.result = 'ABORTED'
          error("Aborting build because this build was triggered from upstream, but no release was built")
        }
      }
    }

    stage('Validate') {
      parallel {
        stage('Log messages') {
          steps {
            validateLogMessages()
          }
        }
      }
    }


    // Generates a VERSION file based on the current build number and latest version in CHANGELOG.md
    stage('Validate Changelog and set version') {
      steps {
        script {
          updateVersion(INFRAPOOL_EXECUTORV2_AGENT_0, "CHANGELOG.md", "${BUILD_NUMBER}")
          if (params.TEST_KIND_AUTHN_AZURE) {
            updateVersion(INFRAPOOL_AZURE_EXECUTORV2_AGENT_0, "CHANGELOG.md", "${BUILD_NUMBER}")
          }
        }
      }
    }

    stage('Get latest upstream dependencies') {
      steps {
        script {
          updatePrivateGoDependencies("${WORKSPACE}/go.mod")
          // Copy the vendor directory onto infrapool
          INFRAPOOL_EXECUTORV2_AGENT_0.agentPut from: "vendor", to: "${WORKSPACE}"
          INFRAPOOL_EXECUTORV2_AGENT_0.agentPut from: "go.*", to: "${WORKSPACE}"
          INFRAPOOL_EXECUTORV2_AGENT_0.agentPut from: "/root/go", to: "/var/lib/jenkins/"
          if (params.TEST_KIND_AUTHN_AZURE) {
            INFRAPOOL_AZURE_EXECUTORV2_AGENT_0.agentPut from: "vendor", to: "${WORKSPACE}"
            INFRAPOOL_AZURE_EXECUTORV2_AGENT_0.agentPut from: "go.*", to: "${WORKSPACE}"
            INFRAPOOL_AZURE_EXECUTORV2_AGENT_0.agentPut from: "/root/go", to: "/var/lib/jenkins/"
          }
        }
      }
    }

    stage('Build and test Secrets Provider') {
      when {
        // Run tests only when EITHER of the following is true:
        // 1. A non-markdown file has changed.
        // 2. It's the main branch.
        // 3. It's a version tag, typically created during a release
        anyOf {
          // Note: You cannot use "when"'s changeset condition here because it's
          // not powerful enough to express "_only_ md files have changed".
          // Dropping down to a git script was the easiest alternative.
          expression {
            0 == sh(
              returnStatus: true,
              // A non-markdown file has changed.
              script: '''
                git diff  origin/main --name-only |
                grep -v "^.*\\.md$" > /dev/null
              '''
            )
          }

          // Always run the full pipeline on main branch
          branch 'main'

          // Always run the full pipeline on a version tag created during release
          buildingTag()
        }
      }
      stages {
        stage('Build client Docker image') {
          steps {
            script {
              INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/build'
            }
          }
        }

        stage('Helm chart tests') {
          steps {
            script {
              INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/test_helm'
            }
          }
        }

        // Ensures values.yaml digest matches the registry for the locked Reloader chart. Relies on
        // helm/secrets-provider/charts/* from the preceding Helm chart tests stage (helm dependency update there).
        // RELEASE: fail the build on mismatch. Non-RELEASE: stage UNSTABLE on mismatch; overall build stays SUCCESS (green).
        stage('Verify Reloader image digest') {
          steps {
            script {
              if (MODE == "RELEASE") {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/reloader-image-digest.sh verify'
              } else {
                catchError(buildResult: 'SUCCESS', stageResult: 'UNSTABLE') {
                  def rc = INFRAPOOL_EXECUTORV2_AGENT_0.agentSh(
                    returnStatus: true,
                    script: './bin/reloader-image-digest.sh verify'
                  )
                  if (rc != 0) {
                    echo "Reloader image digest verify failed (exit ${rc}). Stage UNSTABLE; overall build SUCCESS. Run ./bin/reloader-image-digest.sh sync before release."
                    error("Reloader image digest verify failed (exit ${rc})")
                  }
                }
              }
            }
          }
        }

        stage('Package helm chart') {
          steps {
            script {
              INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './ci/jenkins_build'
              INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'helm-artifacts', includes: 'helm-artifacts/*.tgz'
              unstash 'helm-artifacts'
              archiveArtifacts artifacts: "helm-artifacts/*.tgz", fingerprint: true
            }
          }
        }

        // Allows for the promotion of images. Need to push before we do security scans
        // since the Snyk scans pull from artifactory on a seprate executor node
        stage('Push images to internal registry') {
          steps {
            script {
              INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/publish --internal'
            }
          }
        }

        stage('Scan Docker Image') {
          parallel {
            stage("Scan main image") {
              steps {
                script {
                  VERSION = INFRAPOOL_EXECUTORV2_AGENT_0.agentSh(returnStdout: true, script: 'cat VERSION')
                }
                runSecurityScans(INFRAPOOL_EXECUTORV2_AGENT_0,
                  image: "registry.tld/secrets-provider-for-k8s:${VERSION}",
                  buildMode: params.MODE,
                  branch: env.BRANCH_NAME)
              }
            }
           stage('Scan RedHat image') {
              steps {
                script {
                  VERSION = INFRAPOOL_EXECUTORV2_AGENT_0.agentSh(returnStdout: true, script: 'cat VERSION')
                }
                runSecurityScans(INFRAPOOL_EXECUTORV2_AGENT_0,
                  image: "registry.tld/secrets-provider-for-k8s-redhat:${VERSION}",
                  buildMode: params.MODE,
                  branch: env.BRANCH_NAME)
              }
           }
          }
        }

        stage('Lint') {
          steps {
            script {
              INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/lint'
            }
          }
        }

        stage('Run Unit Tests') {
          steps {
            script {
              INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/test_unit'
            }
          }
          post {
            always {
              script {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/coverage'
                INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'coverage', includes: '*.xml'
                unstash 'coverage'
                junit 'junit.xml'
                recordCoverage(
                  tools: [[parser: 'COBERTURA', pattern: 'coverage.xml']],
                  sourceCodeEncoding: 'ASCII',
                  qualityGates: [
                      [threshold: 70.0, metric: 'LINE', baseline: 'PROJECT', unstable: true],
                      [threshold: 70.0, metric: 'BRANCH', baseline: 'PROJECT', unstable: true],
                      [threshold: 70.0, metric: 'METHOD', baseline: 'PROJECT', unstable: true]
                  ],
                  skipPublishingChecks: false
                )
                codacy action: 'reportCoverage', filePath: "coverage.xml"
              }
            }
          }
        }

        // Same DAP + OSS flows as GKE, on KinD inside the e2e runner (no cloud cluster).
        stage('KinD E2E (default suite)') {
          when { anyOf {
            branch 'main'
            expression { params.TEST_E2E == true }
          } }
          steps {
            script {
              def tasks = [:]
              tasks['KinD, DAP'] = {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/start --docker --dap --kind'
              }
              tasks['KinD, OSS'] = {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentSh './bin/start --docker --oss --kind'
              }
              parallel tasks
            }
          }
          post {
            always {
              script {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentSh 'ls -la deploy/output/ 2>&1 || echo "no deploy/output dir"'
                INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'logs-oss-dap-kind', includes: 'deploy/output/*.txt,deploy/output/*.log,deploy/output/*.json'
              }
            }
          }
        }

        stage('Edge') {
          when { expression { params.TEST_EDGE == true } }
          stages {
            stage('Create Conjur Cloud tenant') {
              steps {
                script {
                  TENANT = withRetries('Tenant creation') { getConjurCloudTenant() }
                  def idToken = withRetries('Identity token') {
                    getConjurCloudTenant.tokens(
                      infrapool: INFRAPOOL_EXECUTORV2_AGENT_0,
                      identity_url: "${TENANT.identity_information.idaptive_tenant_fqdn}",
                      username: "${TENANT.login_name}"
                    )
                  }
                  CLOUD_CONJUR_TOKEN = withRetries('Conjur token') {
                    getConjurCloudTenant.tokens(
                      infrapool: INFRAPOOL_EXECUTORV2_AGENT_0,
                      conjur_url: "${TENANT.conjur_cloud_url}",
                      identity_token: "${idToken}"
                    )
                  }
                }
              }
            }

            stage('Edge acceptance test') {
              steps {
                script {
                  // The version is interpolated into a script on an agent that holds
                  // credentials, so accept only what a release number can contain.
                  if (!(params.EDGE_VERSION ==~ /^[0-9A-Za-z._-]+$/)) {
                    error "EDGE_VERSION must contain only letters, digits, '.', '_' and '-'"
                  }
                  def edgeName = "edge-test"
                  def edgeToken = withRetries('Edge token') {
                    getConjurCloudTenant.tokens(
                      infrapool: INFRAPOOL_EXECUTORV2_AGENT_0,
                      conjur_url: "${TENANT.conjur_cloud_url}",
                      edge_name: "${TENANT.conjur_edge_name}",
                      conjur_token: "${CLOUD_CONJUR_TOKEN}"
                    )
                  }

                  // The tokens reach the agent as INFRAPOOL_* variables, which agentSh forwards
                  // over ssh. The script text only names them, so the console never shows them.
                  withEnv(["INFRAPOOL_EDGE_TOKEN=${edgeToken}", "INFRAPOOL_TENANT_TOKEN=${CLOUD_CONJUR_TOKEN}"]) {
                    try {
                      // Run the requested Edge release, not the registry's "latest" tag.
                      conjEntArtifactory.jfCliLoginInfrapool(INFRAPOOL_EXECUTORV2_AGENT_0)
                      INFRAPOOL_EXECUTORV2_AGENT_0.agentSh """
                        docker network create edge-test-net || true
                        export EDGE_VERSION="${params.EDGE_VERSION}"
                        export EDGE_TOKEN="\$INFRAPOOL_EDGE_TOKEN"
                        export EDGE_NAME="${edgeName}"
                        export EDGE_DOCKER_NETWORK=edge-test-net
                        export CONJUR_TENANT_URL="${TENANT.conjur_cloud_url}"
                        ./deploy/test/edge/start_edge.sh
                      """

                      // The test container joins the Edge's network to reach https://edge-test:8443.
                      INFRAPOOL_EXECUTORV2_AGENT_0.agentSh """
                        docker build -f Dockerfile.test -t secrets-provider-for-k8s-test-runner:latest .
                        export TEST_IMAGE=secrets-provider-for-k8s-test-runner:latest
                        export EDGE_DOCKER_NETWORK=edge-test-net
                        export EDGE_CONTAINER=${edgeName}
                        export CONJUR_TENANT_URL="${TENANT.conjur_cloud_url}"
                        export CONJUR_TENANT_LOGIN="${TENANT.login_name}"
                        export CONJUR_TENANT_TOKEN="\$INFRAPOOL_TENANT_TOKEN"
                        export CONJUR_EDGE_URL="https://${edgeName}:8443"
                        ./deploy/test/edge/run.sh
                      """
                    } finally {
                      try {
                        INFRAPOOL_EXECUTORV2_AGENT_0.agentSh """
                          export EDGE_NAME="${edgeName}"
                          export EDGE_DOCKER_NETWORK=edge-test-net
                          ./deploy/test/edge/stop_edge.sh
                        """
                      } catch (e) {
                        echo "Could not remove the Edge: ${e}"
                      }
                    }
                  }
                }
              }
            }
          }
        }

        stage('KinD Load Tests') {
          when { expression { params.TEST_LOAD == true } }
          steps {
            script {
              INFRAPOOL_EXECUTORV2_AGENT_0.agentSh 'LOAD_TEST=true ./bin/start --docker --oss --kind'
            }
          }
          post {
            always {
              script {
                try {
                  INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'logs-load-test',
                    includes: 'deploy/output/load-test-results*.json'
                } catch (e) {
                  echo "No load-test results to stash (likely an early test failure): ${e}"
                }
              }
            }
          }
        }

        stage ("DAP Integration Tests on GKE/Openshift") {
          when { anyOf {
            branch 'main'
            expression { params.TEST_GKE == true }
          } }
          steps {
            script {
              def tasks = [:]
              tasks["Kubernetes GKE, DAP"] = {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "./bin/start --docker --dap --gke"
              }
            //   TODO: Re-enable OpenShift tests once the flakiness is resolved
            //   tasks["Openshift (Current), DAP"] = {
            //     INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "./bin/start --docker --dap --current"
            //   }
              parallel tasks
            }
          }
          post {
            always {
              script {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'logs-dap-gke-ocp', includes: 'deploy/output/*.txt,deploy/output/*.log,deploy/output/*.json'
              }
            }
          }
        }


        stage ("KinD E2E (authn-iam/authn-azure)") {
          when {
            anyOf {
              expression { params.TEST_KIND_AUTHN_IAM == true }
              expression { params.TEST_KIND_AUTHN_AZURE == true }
            }
          }
          steps {
            script {
              def tasks = [:]

              if (params.TEST_KIND_AUTHN_IAM) {
                tasks["KinD authn-iam"] = {
                  INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "E2E_AUTHN_IAM=true ./bin/start --docker --dap --kind"
                }
              }
              if (params.TEST_KIND_AUTHN_AZURE) {
                tasks["KinD authn-azure"] = {
                  retry(2) {
                    // Reacquire Azure executor for each attempt to avoid sticky failures on a bad host.
                    INFRAPOOL_AZURE_EXECUTORV2_AGENT_0 = getInfraPoolAgent.connected(type: "AzureExecutorV2", quantity: 1, duration: 2)[0]
                    INFRAPOOL_AZURE_EXECUTORV2_AGENT_0.agentSh "./bin/build"
                    INFRAPOOL_AZURE_EXECUTORV2_AGENT_0.agentSh "E2E_AUTHN_AZURE=true ./bin/start --docker --oss --kind"
                  }
                }
              }
              parallel tasks
            }
          }
          post {
            always {
              script {
                if (params.TEST_KIND_AUTHN_IAM) {
                  INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'logs-kind-iam', includes: 'deploy/output/*.txt,deploy/output/*.log,deploy/output/*.json'
                }
                if (params.TEST_KIND_AUTHN_AZURE) {
                  INFRAPOOL_AZURE_EXECUTORV2_AGENT_0.agentStash name: 'logs-kind-azure', includes: 'deploy/output/*.txt,deploy/output/*.log,deploy/output/*.json'
                }
              }
            }
          }
        }

        stage ("DAP Integration Tests on OpenShift oldest/next") {
          steps {
            script {
              def tasks = [:]
              if ( params.TEST_OCP_OLDEST ) {
                tasks["Openshift (Oldest), DAP"] = {
                  INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "./bin/start --docker --dap --oldest"
                }
              }
              if ( params.TEST_OCP_NEXT ) {
                tasks["Openshift (Next), DAP"] = {
                  INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "./bin/start --docker --dap --next"
                }
              }
              parallel tasks
            }
          }
          post {
            always {
              script {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'logs-ocp-oldest-next', includes: 'deploy/output/*.txt,deploy/output/*.log,deploy/output/*.json'
              }
            }
          }
        }

        // We want to avoid running in parallel.
        // When we have 2 build running on the same environment (gke env only) in parallel,
        // we get the error "gcloud crashed : database is locked"
        stage ("OSS Integration Tests on GKE") {
          when { anyOf {
            branch 'main'
            expression { params.TEST_GKE == true }
          } }
          steps {
            script {
              def tasks = [:]
                tasks["Kubernetes GKE, oss"] = {
                  INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "./bin/start --docker --oss --gke"
                }
              parallel tasks
            }
          }
          post {
            always {
              script {
                INFRAPOOL_EXECUTORV2_AGENT_0.agentStash name: 'logs-oss-gke', includes: 'deploy/output/*.txt,deploy/output/*.log,deploy/output/*.json'
              }
            }
          }
        }

        stage('Release') {
          when {
            expression {
              MODE == "RELEASE"
            }
          }
          stages {
          stage('Release') {
              steps {
                script {
                  release(INFRAPOOL_EXECUTORV2_AGENT_0) { billOfMaterialsDirectory, assetDirectory, toolsDirectory ->
                    // Publish release artifacts to all the appropriate locations
                    // Copy any artifacts to assetDirectory to attach them to the Github release

                    // Copy helm chart to assetDirectory
                    INFRAPOOL_EXECUTORV2_AGENT_0.agentUnstash name: 'helm-artifacts'
                    INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "cp -a helm-artifacts/*.tgz ${assetDirectory}"
                    // Create Go application SBOM using the go.mod version for the golang container image
                    INFRAPOOL_EXECUTORV2_AGENT_0.agentSh """export PATH="${toolsDirectory}/bin:${PATH}" && go-bom --tools "${toolsDirectory}" --go-mod ./go.mod --image "golang" --main "cmd/secrets-provider/" --output "${billOfMaterialsDirectory}/go-app-bom.json" """
                    // Create Go module SBOM
                    INFRAPOOL_EXECUTORV2_AGENT_0.agentSh """export PATH="${toolsDirectory}/bin:${PATH}" && go-bom --tools "${toolsDirectory}" --go-mod ./go.mod --image "golang" --output "${billOfMaterialsDirectory}/go-mod-bom.json" """
                    // Copy the docker images into the assetDirectory for signing in the promote step
                    INFRAPOOL_EXECUTORV2_AGENT_0.agentSh "cp -a docker-image*.tar ${assetDirectory}"
                  }
                }
              }
            }
          }
        }
      }
    }
  }

  post {
    always {
      script {
        try {
          unstash 'logs-oss-dap-kind'
        } catch (e) {}
        if (params.TEST_LOAD) {
          try {
            unstash 'logs-load-test'
          } catch (e) {}
        }
        try {
          unstash 'logs-dap-gke-ocp'
        } catch (e) {}
        try {
          unstash 'logs-oss-gke'
        } catch (e) {}
        try {
          unstash 'logs-ocp-oldest-next'
        } catch (e) {}
        try {
          unstash 'logs-kind-iam'
        } catch (e) {}
        try {
          unstash 'logs-kind-azure'
        } catch (e) {}
        if (params.TEST_EDGE && TENANT?.id) {
          try {
            deleteConjurCloudTenant("${TENANT.id}")
          } catch (e) {
            echo "Could not delete tenant ${TENANT.id}: ${e}"
          }
        }
        sh '''
          set +e
          for summary in deploy/output/**/e2e-analysis-summary.txt deploy/output/e2e-analysis-summary.txt; do
            if [ -f "$summary" ]; then
              echo "=== E2E analysis summary: $summary ==="
              cat "$summary"
              echo ""
            fi
          done
        '''
        archiveArtifacts artifacts: "deploy/output/**/*.txt,deploy/output/**/*.log,deploy/output/**/*.json", fingerprint: false, allowEmptyArchive: true
        releaseInfraPoolAgent(".infrapool/release_agents")

        // Resolve ownership issue before running infra post hook
        sh 'git config --global --add safe.directory ${PWD}'

        // TODO: Remove try-catch once the Slack plugin is fixed on the Jenkins
        // controller. The Slack plugin currently crashes with:
        //   java.lang.ClassNotFoundException: net.sf.json.groovy.JsonSlurper
        // because it depends on json-lib which is no longer on the classpath
        // after a recent plugin upgrade. Wrapping here prevents the Slack
        // plugin bug from masking real build failures.
        // See: CNJR-13102
        try {
          infraPostHook()
        } catch (Throwable err) {
          echo "WARNING: infraPostHook() failed — likely a Slack plugin issue: ${err}"
        }
      }
    }
  }
}
