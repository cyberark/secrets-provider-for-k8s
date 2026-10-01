//go:build e2e
// +build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// loadTestConfig configures a single load-test scenario.
type loadTestConfig struct {
	RunID            string
	K8sSecrets       int
	Namespaces       []string // defaults to []string{SecretsProviderNamespace()}
	RefreshIntervalS int      // defaults to 10
}

// applyLoadTestDefaults fills in zero-value fields with their defaults.
func applyLoadTestDefaults(cfg *loadTestConfig) {
	if cfg.RefreshIntervalS == 0 {
		cfg.RefreshIntervalS = 10
	}
	if len(cfg.Namespaces) == 0 {
		cfg.Namespaces = []string{SecretsProviderNamespace()}
	}
}

// runStandaloneLoad runs a standalone-mode (Deployment) resource-profiling load test.
//
// Flow:
//  1. Load Conjur policy + seed variables
//  2. Create K8s secrets (n/len(namespaces) per namespace)
//  3. Fill Helm values for standalone mode
//  4. Start background metrics collector
//  5. Deploy SP (standalone Deployment)
//  6. Wait for the first full refresh cycle ("initial sync")
//  7. Collect steady-state metrics for 3 more refresh cycles
//  8. Cancel collector; compute summary; record result
//  9. Deferred teardown: Helm release + K8s secrets
func runStandaloneLoad(t *testing.T, cfg loadTestConfig) {
	t.Helper()

	applyLoadTestDefaults(&cfg)

	ctx := context.Background()
	envConfig := testenv.EnvConf()
	kubeconfig := envConfig.KubeconfigFile()

	secretsPerNS := cfg.K8sSecrets / len(cfg.Namespaces)
	id := cfg.RunID + "-"
	releaseName := id + "secrets-provider"
	spLabelSelector := fmt.Sprintf("app=%s", releaseName)

	// 1. Load Conjur policy.
	// Pre-cleanup: silently wipe any stale load-test Conjur state left by a
	// previous interrupted run so the policy load starts from a clean slate.
	_ = deleteLoadTestConjurPolicy(k8sClient)
	// In multi-namespace scenarios all namespaces share the same secretsPerNS
	// Conjur variables (v1…vN).  Each namespace creates secretsPerNS K8s
	// secrets numbered 1…N that each map one distinct Conjur variable, so N
	// unique variables are sufficient regardless of namespace count.
	policy := generateLoadTestPolicy(secretsPerNS)
	if err := loadConjurPolicy(k8sClient, policy, "data/secrets"); err != nil {
		t.Fatalf("loadConjurPolicy: %v", err)
	}
	// Deferred cleanup of Conjur policy — registered here (before K8s secrets
	// and Helm defers) so it runs last in teardown, after the SP is stopped and
	// K8s secrets are removed, leaving no load-test state for subsequent runs.
	defer func() {
		if err := deleteLoadTestConjurPolicy(k8sClient); err != nil {
			t.Logf("deleteLoadTestConjurPolicy: %v", err)
		}
	}()

	// 2. Seed Conjur variables.
	if err := seedLoadTestVariables(k8sClient, secretsPerNS); err != nil {
		t.Fatalf("seedLoadTestVariables: %v", err)
	}

	// 2b. Wait for Conjur to recover after the seeding burst before deploying
	// the SP. The burst of sequential API calls can temporarily overwhelm
	// Conjur's Puma backend; if the SP starts its authn-k8s login loop while
	// Puma is recovering, every login fails (CAKC015) and the SP exhausts its
	// retry budget (CSPFK038E) before Conjur comes back, causing the pod to
	// crash-loop and WaitResourceScaled to time out.
	t.Logf("waiting for Conjur to be healthy after seeding %d variables...", secretsPerNS)
	if err := waitForConjurHealthy(k8sClient, 2*time.Minute); err != nil {
		t.Fatalf("waitForConjurHealthy: %v", err)
	}
	t.Logf("Conjur is healthy — deploying SP")

	// 3. Create K8s secrets (secretsPerNS in each namespace).
	// Pre-cleanup: use the label-based deleter so stale secrets from a previous
	// interrupted run are removed regardless of how many were created.
	_ = deleteAllLoadTestK8sSecrets(ctx, k8sClient, cfg.Namespaces)
	if err := createLoadTestK8sSecrets(ctx, k8sClient, cfg.Namespaces, secretsPerNS); err != nil {
		t.Fatalf("createLoadTestK8sSecrets: %v", err)
	}
	// Teardown: label-based delete handles partial-create scenarios (e.g. if
	// createLoadTestK8sSecrets fataled after creating only some secrets) without
	// returning spurious IsNotFound errors for the ones never created.
	defer func() {
		if err := deleteAllLoadTestK8sSecrets(ctx, k8sClient, cfg.Namespaces); err != nil {
			t.Logf("deleteAllLoadTestK8sSecrets: %v", err)
		}
	}()

	// 4. Render Helm values for standalone mode.
	// Use a run-specific SERVICE_ACCOUNT name to avoid ownership conflicts between
	// concurrent or back-to-back test runs that all default to "secrets-provider-service-account".
	//
	// CONJUR_AUTHN_URL / CONJUR_APPLIANCE_URL must be set explicitly here.
	// FillHelmChartStandalone's defaults hard-code "conjur-follower" which does
	// not exist in KinD/OSS deployments (the real service is "conjur-oss").
	// ConjurAuthnURL() / ConjurApplianceURL() use CONJUR_DEPLOYMENT=oss to
	// return the correct service name, so we pass them as overrides.
	chartPath, err := FillHelmChartStandalone(k8sClient, id, map[string]string{
		"NAMESPACE_ALLOWLIST":      strings.Join(cfg.Namespaces, ","),
		"SECRETS_REFRESH_INTERVAL": fmt.Sprintf("%ds", cfg.RefreshIntervalS),
		"SERVICE_ACCOUNT":          id + "sa",
		"CONJUR_APPLIANCE_URL":     ConjurApplianceURL(),
		"CONJUR_AUTHN_URL":         ConjurAuthnURL(),
	})
	if err != nil {
		t.Fatalf("FillHelmChartStandalone: %v", err)
	}

	// 5. Start background metrics goroutine (polls every 5 s).
	metricsCtx, metricsCancel := context.WithCancel(ctx)
	var allSamples []ResourceSample
	var samplesMu sync.Mutex
	var metricsWg sync.WaitGroup
	metricsWg.Add(1)
	go func() {
		defer metricsWg.Done()
		for {
			select {
			case <-metricsCtx.Done():
				return
			case <-time.After(5 * time.Second):
				s, err := samplePodMetrics(kubeconfig, SecretsProviderNamespace(), spLabelSelector)
				if err == nil {
					samplesMu.Lock()
					allSamples = append(allSamples, s)
					samplesMu.Unlock()
				}
			}
		}
	}()

	// 6. Deploy SP in standalone (Deployment) mode.
	if err := DeployStandaloneSecretsProviderWithHelm(envConfig, id, chartPath); err != nil {
		metricsCancel()
		metricsWg.Wait()
		dumpLoadTestPodDiagnostics(t, SecretsProviderNamespace(), spLabelSelector)
		t.Fatalf("DeployStandaloneSecretsProviderWithHelm: %v", err)
	}
	defer func() {
		if err := RemoveHelmRelease(envConfig, releaseName); err != nil {
			t.Logf("RemoveHelmRelease %s: %v", releaseName, err)
		}
	}()

	// 7. Wait for the initial sync (first full refresh cycle).
	syncTimeout := time.Duration(60+3*cfg.RefreshIntervalS) * time.Second
	syncStart := time.Now()
	if err := waitForInitialSync(k8sClient, SecretsProviderNamespace(), syncTimeout); err != nil {
		metricsCancel()
		metricsWg.Wait()
		t.Fatalf("waitForInitialSync: %v", err)
	}
	syncTimeS := time.Since(syncStart).Seconds()
	t.Logf("initial sync completed in %.1fs", syncTimeS)

	// 7b. Rotate all Conjur variables and confirm the SP propagates the new
	// values within the next refresh cycle.  A single rotation pass is enough
	// to validate that the standing SP responds correctly to secret changes
	// under load.
	const rotatedValue = "load-test-rotated"
	var rotationTimeS float64
	t.Logf("rotating %d Conjur variables to %q...", secretsPerNS, rotatedValue)
	if err := rotateLoadTestVariables(k8sClient, secretsPerNS, rotatedValue); err != nil {
		metricsCancel()
		metricsWg.Wait()
		t.Fatalf("rotateLoadTestVariables: %v", err)
	}
	// Start the propagation timer after all Conjur writes complete so that
	// rotationTimeS measures SP propagation latency only (last write visible in
	// Conjur → new value visible in K8s secret), not O(N) sequential write time.
	rotateStart := time.Now()
	rotationTimeout := time.Duration(3*cfg.RefreshIntervalS) * time.Second
	// Check first and last secret in the primary namespace (secrets 1…secretsPerNS).
	// secretsPerNS (not cfg.K8sSecrets) is the correct bound: all namespaces
	// share the same variable range v1…vN, so load-test-secret-N is the highest-
	// numbered secret in any given namespace.
	if err := waitForLoadTestRotation(k8sClient, cfg.Namespaces[0], rotatedValue, secretsPerNS, rotationTimeout); err != nil {
		metricsCancel()
		metricsWg.Wait()
		t.Fatalf("waitForLoadTestRotation: %v", err)
	}
	rotationTimeS = time.Since(rotateStart).Seconds()
	t.Logf("rotation propagated in %.1fs (SP propagation latency for %d variables)", rotationTimeS, secretsPerNS)

	// 8. Collect steady-state for 3 more refresh cycles.
	time.Sleep(time.Duration(3*cfg.RefreshIntervalS) * time.Second)

	// 9. Stop collector and compute summary.
	metricsCancel()
	metricsWg.Wait()

	samplesMu.Lock()
	samples := make([]ResourceSample, len(allSamples))
	copy(samples, allSamples)
	samplesMu.Unlock()

	summary := computeMetricsSummary(samples)
	t.Logf("RunID=%s samples=%d peak_cpu=%dm peak_mem=%dMiB ss_cpu=%dm ss_mem=%dMiB",
		cfg.RunID, len(samples),
		summary.PeakCPUMillicores, summary.PeakMemoryMiB,
		summary.SteadyStateCPUMillicores, summary.SteadyStateMemoryMiB)

	result := LoadTestResult{
		RunID:                    cfg.RunID,
		Mode:                     "standalone",
		K8sSecrets:               cfg.K8sSecrets,
		ConjurVarsPerSecret:      1,
		RefreshIntervalS:         cfg.RefreshIntervalS,
		Namespaces:               len(cfg.Namespaces),
		Timestamp:                time.Now(),
		PeakCPUMillicores:        summary.PeakCPUMillicores,
		PeakMemoryMiB:            summary.PeakMemoryMiB,
		SteadyStateCPUMillicores: summary.SteadyStateCPUMillicores,
		SteadyStateMemoryMiB:     summary.SteadyStateMemoryMiB,
		TimeToReadyS:             &syncTimeS,
		RotationTimeS:            &rotationTimeS,
	}

	outputDir := filepath.Join("..", "deploy", "output")
	if err := appendLoadTestResult(result, outputDir); err != nil {
		t.Logf("appendLoadTestResult: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Test functions
// ---------------------------------------------------------------------------

// skipUnlessLoadTest skips t unless LOAD_TEST=true is set in the environment.
//
// Call this at the top of every TestLoad* function. Without this guard, the
// regular E2E test runner (run_tests.sh, which uses `go test ./e2e/...` with
// no -run filter) would execute the load tests inside the main suite:
//   • 150 Conjur variables land in data/secrets/lt/ — the pre-deployed SP
//     tries to sync them, causing "request too large" errors and wrong counts.
//   • The load test deploys a second SP Helm release into the same namespace,
//     conflicting with the pre-deployed one and timing out.
//
// The load-test runner (run_with_summon.sh / bin/load_test) already passes
// -run 'TestLoad' so these skip calls are transparent there.
func skipUnlessLoadTest(t *testing.T) {
	t.Helper()
	if os.Getenv("LOAD_TEST") != "true" {
		t.Skip("skipping load test: set LOAD_TEST=true to enable")
	}
}

// TestLoadStandalone150 profiles standalone SP managing 150 K8s secrets.
func TestLoadStandalone150(t *testing.T) {
	skipUnlessLoadTest(t)
	runStandaloneLoad(t, loadTestConfig{
		RunID:            "s-150",
		K8sSecrets:       150,
		RefreshIntervalS: 10,
	})
}

// TestLoadStandalone150MultiNS profiles standalone SP managing 150 K8s secrets
// distributed evenly across 5 namespaces (20 per namespace).
//
// NOTE: The SP ClusterRole/ClusterRoleBinding for cross-namespace secret access
// must be provisioned by the Helm chart (standalone mode with NAMESPACE_ALLOWLIST).
// This test only creates the namespaces; RBAC is chart-managed.
func TestLoadStandalone150MultiNS(t *testing.T) {
	skipUnlessLoadTest(t)
	ns := SecretsProviderNamespace()
	extraNSes := []string{
		ns + "-load-ns2",
		ns + "-load-ns3",
		ns + "-load-ns4",
		ns + "-load-ns5",
	}

	// Create extra namespaces (AlreadyExists is not an error).
	for _, extraNS := range extraNSes {
		if err := EnsureNamespace(k8sClient, extraNS); err != nil {
			t.Fatalf("EnsureNamespace %s: %v", extraNS, err)
		}
	}
	defer func() {
		for _, extraNS := range extraNSes {
			if err := DeleteNamespaceIgnoringNotFound(k8sClient, extraNS); err != nil {
				t.Logf("DeleteNamespace %s: %v", extraNS, err)
			}
		}
	}()

	runStandaloneLoad(t, loadTestConfig{
		RunID:            "s-150-5ns",
		K8sSecrets:       150,
		Namespaces:       append([]string{ns}, extraNSes...),
		RefreshIntervalS: 10,
	})
}

// dumpLoadTestPodDiagnostics captures kubectl output for the given label
// selector so that when a deployment/job wait times out we can see exactly
// what state the SP pods were in (Pending? CrashLoopBackOff? logs?).
// Output goes to t.Log so it appears in the Jenkins console and in the
// go-test log artifact.
func dumpLoadTestPodDiagnostics(t *testing.T, namespace, labelSelector string) {
	t.Helper()
	t.Logf("=== LOAD TEST POD DIAGNOSTICS (ns=%s sel=%s) ===", namespace, labelSelector)

	sections := []struct {
		name   string
		binary string // defaults to "kubectl" when empty
		args   []string
	}{
		{"pod-status", "", []string{"get", "pods", "-n", namespace, "-l", labelSelector, "-o", "wide"}},
		{"pod-describe", "", []string{"describe", "pods", "-n", namespace, "-l", labelSelector}},
		{"sp-logs-current", "", []string{"logs", "-n", namespace, "-l", labelSelector, "-c", LogsContainer, "--tail=200"}},
		{"sp-logs-previous", "", []string{"logs", "-n", namespace, "-l", labelSelector, "-c", LogsContainer, "--previous", "--tail=200"}},
		{"events", "", []string{"get", "events", "-n", namespace, "--sort-by=.lastTimestamp"}},
		{"node-status", "", []string{"get", "nodes", "-o", "wide"}},
		// Conjur server logs reveal WHY authn-k8s login fails (e.g. CONJ00016E
		// authenticator not enabled, CONJ00017E missing authenticate privilege,
		// or K8s API call-back errors). Captured from the last 5 minutes so only
		// the relevant window appears.
		{"conjur-server-logs", "", []string{"logs", "-n", ConjurNamespace(), "-l", "app=conjur-oss", "--all-containers", "--tail=100", "--since=5m"}},
		// Conjur authn-k8s CA check — empty cert means 4_init_conjur_cert_authority.sh
		// did not run, which causes every authn-k8s login to fail.
		// Uses bash -c so we can resolve the CLI pod name via kubectl get pod.
		{"conjur-ca-check", "bash", []string{"-c", fmt.Sprintf(
			`CLI=$(kubectl get pod -n %s -l app=conjur-cli -o jsonpath='{.items[0].metadata.name}' 2>/dev/null) && `+
				`kubectl exec -n %s "$CLI" -c %s -- conjur variable get -i "conjur/authn-k8s/%s/ca/cert" 2>&1 | head -c 200 && echo "[cert ok]" || echo "[cert missing/error]"`,
			ConjurNamespace(), ConjurNamespace(), ConjurCLIContainer, AuthenticatorID(),
		)}},
	}

	for _, s := range sections {
		binary := s.binary
		if binary == "" {
			binary = "kubectl"
		}
		cmd := exec.Command(binary, s.args...)
		cmd.Env = os.Environ()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("[diag:%s] (kubectl error: %v)\n%s", s.name, err, string(out))
		} else {
			t.Logf("[diag:%s]\n%s", s.name, string(out))
		}
	}
}
