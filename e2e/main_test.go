//go:build e2e
// +build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"sigs.k8s.io/e2e-framework/klient"
	"sigs.k8s.io/e2e-framework/klient/conf"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/klient/wait"
	"sigs.k8s.io/e2e-framework/klient/wait/conditions"
	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
)

var (
	testenv   env.Environment
	k8sClient klient.Client
)

func TestMain(m *testing.M) {
	testenv = env.New()
	path := conf.ResolveKubeConfigFile()
	cfg := envconf.NewWithKubeConfig(path)
	testenv = env.NewWithConfig(cfg)
	k8sClient = cfg.Client()

	testenv.Setup(
		func(ctx context.Context, cfg *envconf.Config) (context.Context, error) {
			if os.Getenv("LOAD_TEST") == "true" {
				return ctx, nil // load tests deploy their own SP instances
			}

			// Pre-cleanup: remove any stale load-test Conjur variables and K8s
			// secrets left by a previous interrupted run.  If load-test state
			// persists when the regular suite starts, the pre-deployed SP will try
			// to sync the extra secrets, producing "request too large" errors and
			// wrong secret-count assertions.
			//
			// deleteLoadTestConjurPolicy is idempotent — it replaces the
			// data/secrets/lt branch with an empty policy (no-op if absent).
			// deleteAllLoadTestK8sSecrets uses a label selector so it works even
			// when a previous run used a different secret count.
			if err := deleteLoadTestConjurPolicy(k8sClient); err != nil {
				// Non-fatal: log and continue; the Conjur lt branch may simply not
				// exist yet on a fresh cluster.
				fmt.Printf("[setup] pre-cleanup deleteLoadTestConjurPolicy: %v\n", err)
			}
			if err := deleteAllLoadTestK8sSecrets(ctx, k8sClient, []string{SecretsProviderNamespace()}); err != nil {
				fmt.Printf("[setup] pre-cleanup deleteAllLoadTestK8sSecrets: %v\n", err)
			}

			spPod, err := FetchPodWithLabelSelector(k8sClient, SecretsProviderNamespace(), SPLabelSelector)
			if err != nil {
				return ctx, err
			}

			err = wait.For(conditions.New(k8sClient.Resources(SecretsProviderNamespace())).PodReady(k8s.Object(&spPod)), wait.WithTimeout(time.Minute*2))
			if err != nil {
				return ctx, err
			}

			return ctx, nil
		},
	)

	testenv.AfterEachTest(
		func(ctx context.Context, _ *envconf.Config, t *testing.T) (context.Context, error) {
			DumpFailureDiagnosticsOnFailure(t)

			return ctx, nil
		},
	)

	testenv.Finish(
	// Teardown is orchestrated by individual tests so we may not need this
	)

	os.Exit(testenv.Run(m))
}
