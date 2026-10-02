//go:build e2e
// +build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/e2e-framework/klient"
)

// loadTestOutputFile is the path to the current test run's results file.
// Set on first call to appendLoadTestResult and reused for the entire binary invocation.
var (
	loadTestOutputFile string
	loadTestOutputMu   sync.Mutex
)

// ResourceSample holds a single resource-usage snapshot from kubectl top.
type ResourceSample struct {
	At            time.Time
	CPUMillicores int64
	MemoryMiB     int64
}

// MetricsSummary summarises peak and steady-state resource usage from a series of samples.
type MetricsSummary struct {
	// Spike / limit sizing — derived from all samples across the full measurement window
	// (initial sync through end of steady-state collection).
	PeakCPUMillicores int64 // all-time max sample; useful for understanding worst-case burst
	PeakMemoryMiB     int64 // all-time max sample; basis for resources.limits.memory
	P95CPUMillicores  int64 // P95 across all samples; basis for resources.limits.cpu

	// Steady-state / request sizing — post-rotation samples only (or latter-half fallback).
	SteadyP50CPUMillicores  int64 // median CPU in steady window; basis for resources.requests.cpu
	SteadyP95MemoryMiB      int64 // P95 memory in steady window; basis for resources.requests.memory
	SteadyMeanCPUMillicores int64 // mean CPU (kept for trend / regression tracking)
	SteadyMeanMemoryMiB     int64 // mean memory (kept for trend / regression tracking)

	SampleCount       int // total samples collected across entire measurement window
	SteadySampleCount int // samples in the post-rotation steady-state window
}

// LoadTestResult captures the outcome of a single load-test scenario.
type LoadTestResult struct {
	RunID                    string    `json:"run_id"`
	Mode                     string    `json:"mode"` // "standalone" or "sidecar"
	SecretsPerNS             int       `json:"secrets_per_ns"`             // K8s secrets per namespace (= unique Conjur variables)
	K8sSecrets               int       `json:"k8s_secrets"`                // total K8s secrets across all namespaces (SecretsPerNS × Namespaces)
	ConjurVarsPerSecret      int       `json:"conjur_vars_per_secret"`
	RefreshIntervalS         int       `json:"refresh_interval_s"`
	Namespaces               int       `json:"namespaces"`
	Timestamp                time.Time `json:"timestamp"`
	// Spike / limit sizing (all-window samples).
	PeakCPUMillicores int64 `json:"peak_cpu_millicores"`
	PeakMemoryMiB     int64 `json:"peak_memory_mib"`
	P95CPUMillicores  int64 `json:"p95_cpu_millicores,omitempty"`
	// Steady-state / request sizing (post-rotation samples only).
	SteadyStateCPUMillicores int64 `json:"steady_state_cpu_millicores,omitempty"` // mean; kept for backward compat
	SteadyStateMemoryMiB     int64 `json:"steady_state_memory_mib,omitempty"`     // mean; kept for backward compat
	SteadyP50CPUMillicores   int64 `json:"steady_p50_cpu_millicores,omitempty"`
	SteadyP95MemoryMiB       int64 `json:"steady_p95_memory_mib,omitempty"`
	// Sample counts.
	SampleCount       int `json:"sample_count,omitempty"`
	SteadySampleCount int `json:"steady_sample_count,omitempty"`
	// Timing.
	// TimeToReadyS is the elapsed time from SP deployment to the first observed
	// secret write in the *primary* namespace only.  In multi-namespace scenarios
	// this understates the full initial-sync time (all namespaces synced); see
	// RotationTimeS for an end-to-end propagation signal that covers all namespaces.
	TimeToReadyS  *float64 `json:"time_to_ready_s,omitempty"`
	RotationTimeS *float64 `json:"rotation_time_s,omitempty"`
}

// generateLoadTestPolicy returns a Conjur policy YAML to be loaded into the
// "data/secrets" branch.  Creates variables data/secrets/lt/v1 … vN and grants
// the data/secrets/users layer (which contains the SP host) read+execute
// permission on each variable so the Secrets Provider can retrieve them.
func generateLoadTestPolicy(n int) string {
	var sb strings.Builder
	sb.WriteString("- !policy\n")
	sb.WriteString("  id: lt\n")
	sb.WriteString("  body:\n")
	for i := 1; i <= n; i++ {
		sb.WriteString(fmt.Sprintf("  - !variable v%d\n", i))
	}
	// Grant the outer data/secrets/users layer access to the lt variables.
	// Relative path "lt/vN" resolves to data/secrets/lt/vN.
	sb.WriteString("- !permit\n")
	sb.WriteString("  role: !layer users\n")
	sb.WriteString("  privileges: [read, execute]\n")
	sb.WriteString("  resources:\n")
	for i := 1; i <= n; i++ {
		sb.WriteString(fmt.Sprintf("  - !variable lt/v%d\n", i))
	}
	return sb.String()
}

// loadConjurPolicy loads policyYAML into the Conjur CLI pod via kubectl exec stdin.
// branch is e.g. "data/secrets".
func loadConjurPolicy(client klient.Client, policyYAML, branch string) error {
	return runConjurPolicyLoad(client, policyYAML, branch, false)
}

// deleteLoadTestConjurPolicy removes all Conjur resources created by the load
// tests by replacing the data/secrets/lt branch with an empty policy.
// Conjur automatically revokes any permits that referenced the deleted variables,
// so leftover load-test state cannot bleed into subsequent regular E2E runs.
//
// The operation is idempotent: if the branch does not exist yet (e.g. on the
// very first pipeline run), Conjur creates an empty branch, which is harmless.
// Callers treat errors as non-fatal and log rather than fail.
func deleteLoadTestConjurPolicy(client klient.Client) error {
	return runConjurPolicyLoad(client, "---\n", "data/secrets/lt", true)
}

// runConjurPolicyLoad is the shared implementation used by loadConjurPolicy and
// deleteLoadTestConjurPolicy.  When replace is true the policy is loaded with
// `conjur policy replace`, which causes Conjur to delete any resources absent
// from the new policy (used to wipe the load-test branch on cleanup).
func runConjurPolicyLoad(client klient.Client, policyYAML, branch string, replace bool) error {
	pod, err := FetchPodWithLabelSelector(client, ConjurNamespace(), ConjurCLILabelSelector)
	if err != nil {
		return fmt.Errorf("fetch conjur-cli pod: %w", err)
	}

	// conjur policy load requires admin-level credentials. The CLI pod's .netrc
	// may not carry a valid session (it is written per-exec in the deploy scripts,
	// not persisted across pod restarts). Re-login using CONJUR_ADMIN_PASSWORD if
	// available; otherwise fall through and rely on whatever .netrc is present.
	if adminPassword := os.Getenv("CONJUR_ADMIN_PASSWORD"); adminPassword != "" {
		loginCtx, loginCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer loginCancel()
		loginCmd := exec.CommandContext(loginCtx,
			"kubectl", "exec",
			"-n", ConjurNamespace(), pod.Name,
			"-c", ConjurCLIContainer,
			"--",
			"conjur", "login", "-i", "admin", "-p", adminPassword,
		)
		if out, err := loginCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("conjur login: %w (output: %s)", err, string(out))
		}
	}

	subcommand := "load"
	if replace {
		subcommand = "replace"
	}
	args := []string{
		"kubectl", "exec", "-i",
		"-n", ConjurNamespace(), pod.Name,
		"-c", ConjurCLIContainer,
		"--",
		"conjur", "policy", subcommand,
		"-b", branch, "-f", "/dev/stdin",
	}

	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec
	cmd.Stdin = strings.NewReader(policyYAML)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("conjur policy %s: %w (output: %s)", subcommand, err, string(out))
	}

	// The JSON response from Conjur always contains "created_roles" (even when
	// zero roles were created or resources were deleted), so checking for the
	// substring "created" covers both normal loads and replace cleanup loads.
	outStr := string(out)
	if !strings.Contains(outStr, "created") && !strings.Contains(outStr, "updated") {
		return fmt.Errorf("conjur policy load unexpected output: %s", outStr)
	}
	return nil
}

// seedLoadTestVariables calls SetConjurSecret for each of the N load-test variables.
// Variable IDs are data/secrets/lt/v1 … vN.
func seedLoadTestVariables(client klient.Client, n int) error {
	for i := 1; i <= n; i++ {
		varID := fmt.Sprintf("data/secrets/lt/v%d", i)
		if err := SetConjurSecret(client, varID, seedValueForLoadTest); err != nil {
			return fmt.Errorf("set conjur variable %s: %w", varID, err)
		}
	}
	return nil
}

// seedValueForLoadTest is the Conjur variable value written by seedLoadTestVariables.
// Sharing it with waitForInitialSync lets sync detection poll observable K8s secret
// state (WaitForK8sSecretValue) rather than coupling to an internal log message.
const seedValueForLoadTest = "load-test-value"

// conjurHealthProbeVar is the Conjur variable polled to confirm the backend is
// ready after a seeding burst.  It is always the first variable seeded by
// seedLoadTestVariables so its existence is guaranteed by the time we probe.
const conjurHealthProbeVar = "data/secrets/lt/v1"

// waitForConjurHealthy polls Conjur's variable API until the backend responds
// successfully, then returns nil.  Call this immediately after
// seedLoadTestVariables and before deploying the SP: the burst of sequential
// API calls during seeding can temporarily overwhelm Conjur's Puma backend
// (nginx reports "connect() failed (111: Connection refused)" to port 3000),
// causing the SP's authn-k8s login to fail with CAKC015 before Puma recovers.
//
// Each probe uses exec.CommandContext with a per-attempt deadline so a hung
// kubectl exec never blocks the overall timeout.
func waitForConjurHealthy(client klient.Client, timeout time.Duration) error {
	pod, err := FetchPodWithLabelSelector(client, ConjurNamespace(), ConjurCLILabelSelector)
	if err != nil {
		return fmt.Errorf("fetch conjur-cli pod: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	for {
		probeCtx, probeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(probeCtx,
			"kubectl", "exec",
			"-n", ConjurNamespace(), pod.Name,
			"-c", ConjurCLIContainer,
			"--",
			"conjur", "variable", "get", "-i", conjurHealthProbeVar,
		)
		out, probeErr := cmd.Output()
		probeCancel()
		if probeErr == nil && strings.TrimSpace(string(out)) != "" {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("conjur API did not respond within %s after seeding "+
				"(last probe error: %v)", timeout, probeErr)
		case <-time.After(5 * time.Second):
		}
	}
}

// createLoadTestK8sSecrets creates n K8s secrets in each of the given namespaces.
// Secret names: load-test-secret-0001 … load-test-secret-NNNN (zero-padded to 4 digits).
// Each secret has label conjur.org/managed-by-provider: "true" and a conjur-map entry.
func createLoadTestK8sSecrets(ctx context.Context, client klient.Client, namespaces []string, n int) error {
	clientset, err := kubernetes.NewForConfig(client.RESTConfig())
	if err != nil {
		return fmt.Errorf("create kubernetes clientset: %w", err)
	}

	for _, ns := range namespaces {
		for i := 1; i <= n; i++ {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("load-test-secret-%04d", i),
					Namespace: ns,
					Labels: map[string]string{
						// Marks this secret for the SP to manage (standard label).
						"conjur.org/managed-by-provider": "true",
						// Additional marker used by pre-cleanup routines so stale
						// load-test secrets can be found by label selector without
						// needing to know the exact secret count.
						"conjur.org/managed-by-load-test": "true",
					},
				},
				StringData: map[string]string{
					"conjur-map": fmt.Sprintf("v%d: data/secrets/lt/v%d", i, i),
				},
			}
			if _, err := clientset.CoreV1().Secrets(ns).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
				return fmt.Errorf("create secret %s/%s: %w", ns, secret.Name, err)
			}
		}
	}
	return nil
}

// deleteAllLoadTestK8sSecrets deletes every K8s secret that carries the
// "conjur.org/managed-by-load-test=true" label from the given namespaces,
// regardless of how many secrets a previous run created.
//
// This is the preferred cleanup path for the regular E2E TestMain setup because
// it works even when the previous load-test run used a different secret count.
// All errors are collected and returned as a single combined error; the caller
// is responsible for deciding whether to treat them as fatal.  In particular,
// namespace-not-found errors are NOT silently ignored — callers that invoke
// this as a pre-cleanup step (e.g. TestMain setup) should treat the return
// value as non-fatal and log it rather than failing the test.
func deleteAllLoadTestK8sSecrets(ctx context.Context, client klient.Client, namespaces []string) error {
	clientset, err := kubernetes.NewForConfig(client.RESTConfig())
	if err != nil {
		return fmt.Errorf("create kubernetes clientset: %w", err)
	}
	const labelSelector = "conjur.org/managed-by-load-test=true"
	var errs []string
	for _, ns := range namespaces {
		if err := clientset.CoreV1().Secrets(ns).DeleteCollection(
			ctx,
			metav1.DeleteOptions{},
			metav1.ListOptions{LabelSelector: labelSelector},
		); err != nil {
			errs = append(errs, fmt.Sprintf("delete load-test secrets in %s: %v", ns, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("deleteAllLoadTestK8sSecrets: %s", strings.Join(errs, "; "))
	}
	return nil
}

// samplePodMetrics runs kubectl top pod and returns a ResourceSample for the first pod matching
// labelSelector in namespace.  This assumes a single-replica Deployment (standalone mode);
// if multiple pods match the selector, only the first line of kubectl top output is used.
//
// Output format of `kubectl top pod -l <sel> -n <ns> --no-headers`:
//
//	pod-name-xxx    5m    45Mi
//
// CPU: suffix "m" → millicores; no suffix → cores (multiply by 1000).
// Memory: Mi → MiB; Gi → MiB*1024; Ki → MiB/1024; M/G/K treated as Mi/Gi/Ki.
// Returns an error if kubectl top is not yet available or produces no output.
func samplePodMetrics(kubeconfig, namespace, labelSelector string) (ResourceSample, error) {
	// Use a per-sample deadline so a hung kubectl top command cannot block the
	// metrics goroutine indefinitely and cause metricsWg.Wait() to stall after
	// metricsCancel() is called in failure paths.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "kubectl", "top", "pod",
		"-l", labelSelector,
		"-n", namespace,
		"--no-headers",
	)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfig)

	out, err := cmd.Output()
	if err != nil {
		return ResourceSample{}, fmt.Errorf("kubectl top pod: %w", err)
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		return ResourceSample{}, fmt.Errorf("kubectl top pod: no output (metrics-server may not be ready)")
	}

	fields := strings.Fields(lines[0])
	if len(fields) < 3 {
		return ResourceSample{}, fmt.Errorf("kubectl top pod: unexpected output format: %q", lines[0])
	}

	cpuStr := fields[1]
	memStr := fields[2]

	// Parse CPU
	var cpuMillicores int64
	if strings.HasSuffix(cpuStr, "m") {
		val, err := strconv.ParseInt(strings.TrimSuffix(cpuStr, "m"), 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse CPU %q: %w", cpuStr, err)
		}
		cpuMillicores = val
	} else {
		val, err := strconv.ParseInt(cpuStr, 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse CPU %q: %w", cpuStr, err)
		}
		cpuMillicores = val * 1000
	}

	// Parse Memory — convert everything to MiB
	var memMiB int64
	switch {
	case strings.HasSuffix(memStr, "Gi"):
		val, err := strconv.ParseInt(strings.TrimSuffix(memStr, "Gi"), 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse memory %q: %w", memStr, err)
		}
		memMiB = val * 1024
	case strings.HasSuffix(memStr, "Mi"):
		val, err := strconv.ParseInt(strings.TrimSuffix(memStr, "Mi"), 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse memory %q: %w", memStr, err)
		}
		memMiB = val
	case strings.HasSuffix(memStr, "Ki"):
		val, err := strconv.ParseInt(strings.TrimSuffix(memStr, "Ki"), 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse memory %q: %w", memStr, err)
		}
		memMiB = val / 1024
	case strings.HasSuffix(memStr, "G"):
		val, err := strconv.ParseInt(strings.TrimSuffix(memStr, "G"), 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse memory %q: %w", memStr, err)
		}
		memMiB = val * 1024
	case strings.HasSuffix(memStr, "M"):
		val, err := strconv.ParseInt(strings.TrimSuffix(memStr, "M"), 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse memory %q: %w", memStr, err)
		}
		memMiB = val
	case strings.HasSuffix(memStr, "K"):
		val, err := strconv.ParseInt(strings.TrimSuffix(memStr, "K"), 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse memory %q: %w", memStr, err)
		}
		memMiB = val / 1024
	default:
		// Bare bytes
		val, err := strconv.ParseInt(memStr, 10, 64)
		if err != nil {
			return ResourceSample{}, fmt.Errorf("parse memory %q: %w", memStr, err)
		}
		memMiB = val / (1024 * 1024)
	}

	return ResourceSample{
		At:            time.Now(),
		CPUMillicores: cpuMillicores,
		MemoryMiB:     memMiB,
	}, nil
}

// percentileInt64 returns the p-th percentile (0–100) of vals using the nearest-rank method.
// vals is sorted in-place — callers must not share this slice with other code after this call.
// Returns 0 for an empty slice.
func percentileInt64(vals []int64, p float64) int64 {
	if len(vals) == 0 {
		return 0
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	idx := int(math.Ceil(p/100.0*float64(len(vals)))) - 1
	if idx < 0 {
		idx = 0
	}
	return vals[idx]
}

// computeMetricsSummary computes peak, P95, and steady-state statistics from samples.
//
// steadyCutoff marks the boundary between the spike window (initial sync + rotation) and
// the steady-state window (post-rotation idle). Only samples with At > steadyCutoff are
// used for steady-state statistics. If steadyCutoff is zero or no samples fall after it,
// the function falls back to the latter half of all samples.
func computeMetricsSummary(samples []ResourceSample, steadyCutoff time.Time) MetricsSummary {
	if len(samples) == 0 {
		return MetricsSummary{}
	}

	summary := MetricsSummary{SampleCount: len(samples)}

	// All-samples pass: peak and P95 CPU across the full measurement window
	// (initial sync + rotation + steady state).
	allCPU := make([]int64, 0, len(samples))
	for _, s := range samples {
		if s.CPUMillicores > summary.PeakCPUMillicores {
			summary.PeakCPUMillicores = s.CPUMillicores
		}
		if s.MemoryMiB > summary.PeakMemoryMiB {
			summary.PeakMemoryMiB = s.MemoryMiB
		}
		allCPU = append(allCPU, s.CPUMillicores)
	}
	summary.P95CPUMillicores = percentileInt64(allCPU, 95)

	// Steady-state pass: post-rotation samples only (or latter-half fallback).
	var steadySamples []ResourceSample
	if !steadyCutoff.IsZero() {
		for _, s := range samples {
			if s.At.After(steadyCutoff) {
				steadySamples = append(steadySamples, s)
			}
		}
	}
	if len(steadySamples) == 0 {
		// Fallback: latter half of all samples (skips initial-sync / rotation spike).
		start := len(samples) / 2
		if len(samples) < 2 {
			start = 0
		}
		steadySamples = samples[start:]
	}
	summary.SteadySampleCount = len(steadySamples)

	steadyCPU := make([]int64, 0, len(steadySamples))
	steadyMem := make([]int64, 0, len(steadySamples))
	var totalCPU, totalMem int64
	for _, s := range steadySamples {
		steadyCPU = append(steadyCPU, s.CPUMillicores)
		steadyMem = append(steadyMem, s.MemoryMiB)
		totalCPU += s.CPUMillicores
		totalMem += s.MemoryMiB
	}
	n := int64(len(steadySamples))
	if n > 0 {
		summary.SteadyMeanCPUMillicores = totalCPU / n
		summary.SteadyMeanMemoryMiB = totalMem / n
		summary.SteadyP50CPUMillicores = percentileInt64(steadyCPU, 50)
		summary.SteadyP95MemoryMiB = percentileInt64(steadyMem, 95)
	}

	return summary
}

// appendLoadTestResult marshals result to JSON and appends it to the results file.
// Creates the file if it doesn't exist; the file contains a JSON array.
// All calls within a single binary invocation share the same file (package-level
// loadTestOutputFile is set on first call and reused thereafter).
func appendLoadTestResult(result LoadTestResult, outputDir string) error {
	loadTestOutputMu.Lock()
	defer loadTestOutputMu.Unlock()

	// Set the output file path on first call.
	if loadTestOutputFile == "" {
		if err := os.MkdirAll(outputDir, 0755); err != nil {
			return fmt.Errorf("create output dir %s: %w", outputDir, err)
		}
		timestamp := time.Now().UTC().Format("2006-01-02T15-04-05")
		loadTestOutputFile = filepath.Join(outputDir, "load-test-results-"+timestamp+".json")
	}

	// Read existing data (empty file → empty array).
	var results []LoadTestResult
	data, err := os.ReadFile(loadTestOutputFile)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read results file: %w", err)
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &results); err != nil {
			return fmt.Errorf("unmarshal existing results: %w", err)
		}
	}

	// Append and write back.
	results = append(results, result)
	out, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal results: %w", err)
	}
	if err := os.WriteFile(loadTestOutputFile, out, 0644); err != nil {
		return fmt.Errorf("write results file: %w", err)
	}

	return nil
}

// rotateLoadTestVariables updates each of the N load-test Conjur variables to
// newValue.  Variable IDs are data/secrets/lt/v1 … vN.
// Call this after the SP has completed its initial sync so that the standing SP
// picks up the change on its next refresh cycle.
func rotateLoadTestVariables(client klient.Client, n int, newValue string) error {
	for i := 1; i <= n; i++ {
		varID := fmt.Sprintf("data/secrets/lt/v%d", i)
		if err := SetConjurSecret(client, varID, newValue); err != nil {
			return fmt.Errorf("rotate conjur variable %s: %w", varID, err)
		}
	}
	return nil
}

// waitForLoadTestRotation confirms the SP has propagated a Conjur variable
// rotation by polling both the first and last load-test K8s secrets.
// Checking both brackets ensures the SP processed the full range of N secrets,
// not just the first one (which could pass while later secrets are still stale).
// Use a timeout of at least 2–3 refresh cycles to give the SP time to pick up
// the new values.
func waitForLoadTestRotation(client klient.Client, namespace, expectedValue string, n int, timeout time.Duration) error {
	if err := WaitForK8sSecretValue(client, namespace, "load-test-secret-0001", "v1", expectedValue, timeout); err != nil {
		return fmt.Errorf("first secret (load-test-secret-0001/v1): %w", err)
	}
	if n > 1 {
		lastName := fmt.Sprintf("load-test-secret-%04d", n)
		lastKey := fmt.Sprintf("v%d", n)
		if err := WaitForK8sSecretValue(client, namespace, lastName, lastKey, expectedValue, timeout); err != nil {
			return fmt.Errorf("last secret (%s/%s): %w", lastName, lastKey, err)
		}
	}
	return nil
}

// waitForInitialSync waits until the SP has processed at least one full refresh cycle
// by polling the first load-test K8s secret (load-test-secret-0001/v1) via
// WaitForK8sSecretValue.  Checking observable K8s secret state is more robust than
// parsing pod logs: it does not couple test correctness to a specific log message
// string, and a timeout surfaces as "expected value never appeared in secret" rather
// than an opaque hang.
func waitForInitialSync(client klient.Client, namespace string, timeout time.Duration) error {
	return WaitForK8sSecretValue(client, namespace,
		"load-test-secret-0001", "v1", seedValueForLoadTest, timeout)
}
