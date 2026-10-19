package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	logger "github.com/cyberark/conjur-authn-k8s-client/pkg/log"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/log/messages"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/config"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/k8sinformer"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/k8ssecretsstorage"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/pushtofile"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	providerDelayMsecs      = 5
	largeProviderDelayMsecs = 50
	atomicWriteDelayMsecs   = 3
)

// call count state, so that test cases don't interfere with one another.
type mockProvider struct {
	calledCount          int
	callLatencyMsecs     int
	injectFailure        bool
	failOnCountN         int
	injectInitialFailure bool
	failUntilCountN      int
	targetsUpdated       bool
}

func (m *mockProvider) provide(_ context.Context) (bool, error) {
	m.calledCount++
	switch {
	case m.injectFailure && (m.calledCount >= m.failOnCountN):
		return m.targetsUpdated, errors.New("Failed to Provide")
	case m.injectInitialFailure && (m.calledCount < m.failUntilCountN):
		return m.targetsUpdated, errors.New("Failed to Provide")
	case m.callLatencyMsecs > 0:
		time.Sleep(time.Duration(m.callLatencyMsecs) * time.Millisecond)
	}
	return m.targetsUpdated, nil
}

func (m *mockProvider) count() int {
	return m.calledCount
}

func goodProvider() *mockProvider {
	return &mockProvider{}
}

func goodProviderTargetsUpdated() *mockProvider {
	return &mockProvider{targetsUpdated: true}
}

func badProvider() *mockProvider {
	return &mockProvider{injectFailure: true, failOnCountN: 1}
}

func eventualProvider(failUntilCountN int) *mockProvider {
	return &mockProvider{injectInitialFailure: true, failUntilCountN: failUntilCountN}
}

func eventualProviderTargetsUpdated(failUntilCountN int) *mockProvider {
	return &mockProvider{
		injectInitialFailure: true,
		failUntilCountN:      failUntilCountN,
		targetsUpdated:       true,
	}
}

func slowProvider(latencyMsecs int) *mockProvider {
	return &mockProvider{callLatencyMsecs: latencyMsecs}
}
func goodAtFirstThenBadProvider(failOnCountN int) *mockProvider {
	return &mockProvider{injectFailure: true, failOnCountN: failOnCountN}
}

func TestRetryableSecretProvider(t *testing.T) {
	TestCases := []struct {
		description   string
		interval      time.Duration
		limit         int
		provider      *mockProvider
		assertOn      string
		expectUpdated bool
	}{
		{
			description: "the ProviderFunc can return within the retry limit",
			interval:    time.Duration(10) * time.Millisecond,
			limit:       3,
			provider:    eventualProvider(3),
			assertOn:    "success",
		},
		{
			description:   "the ProviderFunc can return with target updated status",
			interval:      time.Duration(10) * time.Millisecond,
			limit:         3,
			provider:      eventualProviderTargetsUpdated(3),
			assertOn:      "success",
			expectUpdated: true,
		},
		{
			description: "the ProviderFunc is retried the proper amount of times",
			interval:    time.Duration(10) * time.Millisecond,
			limit:       2,
			provider:    badProvider(),
			assertOn:    "count",
		},
		{
			description: "the ProviderFunc is only retried after the proper duration",
			interval:    time.Duration(20) * time.Millisecond,
			limit:       2,
			provider:    badProvider(),
			assertOn:    "interval",
		},
		{
			description: "the ProviderFunc retries indefinitely until it succeeds when retry limit is -1",
			interval:    time.Duration(10) * time.Millisecond,
			limit:       -1,
			provider:    eventualProvider(3),
			assertOn:    "success",
		},
	}

	for _, tc := range TestCases {
		t.Run(tc.description, func(t *testing.T) {
			var logBuffer bytes.Buffer
			logger.InfoLogger = log.New(&logBuffer, "", 0)

			retryableProvider := RetryableSecretProvider(
				tc.interval, tc.limit, tc.provider.provide, nil,
			)

			start := time.Now()
			updated, err := retryableProvider(t.Context())
			duration := time.Since(start)

			logMessages := logBuffer.String()
			switch tc.assertOn {
			case "count":
				assert.NotNil(t, err)
				assert.Contains(t, logMessages,
					"CSPFK040E Retrying")
				assert.Contains(t, logMessages,
					fmt.Sprintf("(attempt %d of %d)", tc.limit, tc.limit))
			case "interval":
				assert.NotNil(t, err)
				maxDuration := (time.Duration(tc.limit) * time.Millisecond * tc.interval) + (time.Duration(1) * time.Millisecond)
				assert.LessOrEqual(t, duration, maxDuration)
			case "success":
				assert.NoError(t, err)
			}
			assert.Equal(t, tc.expectUpdated, updated)
		})
	}
}

func TestRetryableSecretProviderOnRetry(t *testing.T) {
	t.Run("onRetry is called on each retry when provider eventually succeeds", func(t *testing.T) {
		var logBuffer bytes.Buffer
		logger.InfoLogger = log.New(&logBuffer, "", 0)

		provider := eventualProvider(3) // fails 2 times, succeeds on 3rd
		var onRetryCalls int
		var lastOnRetryErr error
		onRetry := func(err error) {
			onRetryCalls++
			lastOnRetryErr = err
		}

		retryableProvider := RetryableSecretProvider(
			10*time.Millisecond, 5, provider.provide, onRetry,
		)

		_, err := retryableProvider(t.Context())
		assert.NoError(t, err)
		assert.Equal(t, 2, onRetryCalls, "onRetry should be called twice (before 2nd and 3rd attempt)")
		assert.Error(t, lastOnRetryErr)
		assert.Contains(t, lastOnRetryErr.Error(), "Failed to Provide")
	})

	t.Run("onRetry is called on each retry when provider exhausts retry limit", func(t *testing.T) {
		var logBuffer bytes.Buffer
		logger.InfoLogger = log.New(&logBuffer, "", 0)

		provider := badProvider()
		var onRetryCalls int
		onRetry := func(err error) {
			onRetryCalls++
		}

		retryableProvider := RetryableSecretProvider(
			10*time.Millisecond, 3, provider.provide, onRetry,
		)

		_, err := retryableProvider(t.Context())
		assert.Error(t, err)
		assert.Equal(t, 3, onRetryCalls, "onRetry should be called 3 times (before each retry)")
	})

	t.Run("onRetry is not called when provider succeeds on first attempt", func(t *testing.T) {
		provider := goodProvider()
		var onRetryCalls int
		onRetry := func(err error) {
			onRetryCalls++
		}

		retryableProvider := RetryableSecretProvider(
			10*time.Millisecond, 3, provider.provide, onRetry,
		)

		_, err := retryableProvider(t.Context())
		assert.NoError(t, err)
		assert.Equal(t, 0, onRetryCalls, "onRetry should not be called when provider succeeds immediately")
	})

	t.Run("nil onRetry does not panic", func(t *testing.T) {
		provider := eventualProvider(2)
		retryableProvider := RetryableSecretProvider(
			10*time.Millisecond, 5, provider.provide, nil,
		)

		_, err := retryableProvider(t.Context())
		assert.NoError(t, err)
	})
}

// newTestRunner returns a Runner for provide and status that reports readiness
// to httpServer, unless it's nil.
func newTestRunner(provide ProviderFunc, status StatusUpdater, httpServer *server.Server) *Runner {
	runner := &Runner{Provider: Provider{Provide: provide}, Status: status}
	if httpServer != nil {
		runner.Readiness = httpServer
	}
	return runner
}

func TestRunnerRun(t *testing.T) {
	testCases := []struct {
		description    string
		mode           config.ContainerMode
		interval       time.Duration
		testTime       time.Duration // total test time for all tests must be less than 3m
		expectedCount  int
		expectProvided bool
		expectUpdated  bool
		provider       *mockProvider
		assertOn       string
		targetsUpdated bool
	}{
		{
			description:    "init container, happy path",
			mode:           config.ContainerModeInit,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(250) * time.Millisecond,
			expectedCount:  1,
			expectProvided: true,
			expectUpdated:  false,
			provider:       goodProvider(),
			assertOn:       "success",
		},
		{
			description:    "sidecar container, happy path, no targets updated",
			mode:           config.ContainerModeSidecar,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(650+atomicWriteDelayMsecs) * time.Millisecond,
			expectedCount:  7,
			expectProvided: true,
			expectUpdated:  false,
			provider:       goodProvider(),
			assertOn:       "success",
		},
		{
			description:    "standalone container, happy path, no targets updated",
			mode:           config.ContainerModeStandalone,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(650+atomicWriteDelayMsecs) * time.Millisecond,
			expectedCount:  7,
			expectProvided: true,
			expectUpdated:  false,
			provider:       goodProvider(),
			assertOn:       "success",
		},
		{
			description:    "sidecar container, happy path, targets updated",
			mode:           config.ContainerModeSidecar,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(650+atomicWriteDelayMsecs) * time.Millisecond,
			expectedCount:  7,
			expectProvided: true,
			expectUpdated:  true,
			provider:       goodProviderTargetsUpdated(),
			assertOn:       "success",
			targetsUpdated: true,
		},
		{
			description:    "standalone container, happy path, targets updated",
			mode:           config.ContainerModeStandalone,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(650+atomicWriteDelayMsecs) * time.Millisecond,
			expectedCount:  7,
			expectProvided: true,
			expectUpdated:  true,
			provider:       goodProviderTargetsUpdated(),
			assertOn:       "success",
			targetsUpdated: true,
		},
		{
			description:    "sidecar with zero duration",
			mode:           config.ContainerModeSidecar,
			interval:       time.Duration(0) * time.Millisecond,
			testTime:       time.Duration(250) * time.Millisecond,
			expectedCount:  1,
			expectProvided: true,
			expectUpdated:  false,
			provider:       goodProvider(),
			assertOn:       "success",
		},
		{
			description:    "application mode, happy path",
			mode:           config.ContainerModeApplication,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(250) * time.Millisecond,
			expectProvided: true,
			expectUpdated:  false,
			expectedCount:  1,
			provider:       goodProvider(),
			assertOn:       "success",
		},
		{
			// The provider is slow, but still finishes within the interval time.
			// Note the ticker is started after the first provideSecrets call so
			// that delay is added to the duration
			description:    "sidecar with slow provider",
			mode:           config.ContainerModeSidecar,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(650+providerDelayMsecs) * time.Millisecond,
			expectedCount:  7,
			expectProvided: true,
			expectUpdated:  false,
			provider:       slowProvider(providerDelayMsecs),
			assertOn:       "success",
		},
		{
			// In this test the provider takes longer to run than the
			// interval time. The Go timer will adjust the time interval due to the
			// slower receiver. Secrets Provider is expected to be called every largeProviderDelayMsecs
			// The first timer tick is delayed by duration so that is added to the test time.
			description:    "sidecar with duration less than fetch time",
			mode:           config.ContainerModeSidecar,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(3250+10) * time.Millisecond,
			expectedCount:  7,
			expectProvided: true,
			expectUpdated:  false,
			provider:       slowProvider(largeProviderDelayMsecs * 10),
			assertOn:       "success",
		},
		{
			description:    "badProvider for init container",
			mode:           config.ContainerModeInit,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(250) * time.Millisecond,
			expectedCount:  1,
			expectProvided: false,
			expectUpdated:  false,
			provider:       badProvider(),
			assertOn:       "fail",
		},
		{
			description:    "badProvider for sidecar",
			mode:           config.ContainerModeSidecar,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(250) * time.Millisecond,
			expectedCount:  1,
			expectProvided: false,
			expectUpdated:  false,
			provider:       badProvider(),
			assertOn:       "fail",
		},
		{
			description:    "badProvider for standalone container",
			mode:           config.ContainerModeStandalone,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(350) * time.Millisecond,
			expectedCount:  4, // In standalone mode, failures don't stop the provider: initial call plus refreshes at 100ms, 200ms and 300ms
			expectProvided: false,
			expectUpdated:  false,
			provider:       badProvider(),
			assertOn:       "success", // Errors are reset to nil in standalone mode so the provider keeps running until told to quit
		},
		{
			description:    "goodAtFirstThenBadProvider for standalone container",
			mode:           config.ContainerModeStandalone,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(350) * time.Millisecond,
			expectedCount:  4, // Keeps refreshing after the first refresh failure instead of exiting
			expectProvided: true,
			expectUpdated:  false,
			provider:       goodAtFirstThenBadProvider(2),
			assertOn:       "success",
		},
		{
			description:    "goodAtFirstThenBadProvider for sidecar",
			mode:           config.ContainerModeSidecar,
			interval:       time.Duration(100) * time.Millisecond,
			testTime:       time.Duration(350) * time.Millisecond,
			expectedCount:  1,
			expectProvided: true,
			expectUpdated:  false,
			provider:       goodAtFirstThenBadProvider(2),
			assertOn:       "fail",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			var err error

			// Create a test provider status updater
			updater, err := newTestStatusUpdater(injectErrs{})
			assert.NoError(t, err)
			defer updater.cleanup()
			fileUpdater := updater.fileUpdater

			// Construct a secret provider function
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			refreshConfig := ProviderRefreshConfig{
				Mode:                  tc.mode,
				SecretRefreshInterval: tc.interval,
			}

			// Create HTTP server for standalone mode
			var httpServer *server.Server
			if tc.mode == config.ContainerModeStandalone {
				var err2 error
				httpServer, err2 = server.NewServer("127.0.0.1:0")
				assert.NoError(t, err2)
				httpServer.Start()
				defer func() {
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					_ = httpServer.Shutdown(ctx)
				}()
			}

			// Run the secrets provider
			testError := make(chan error)
			go func() {
				err := newTestRunner(tc.provider.provide, fileUpdater, httpServer).Run(ctx, refreshConfig)
				testError <- err
			}()
			select {
			case err = <-testError:
			case <-time.After(tc.testTime):
				cancel()
				// Wait for shutdown so the provider count can't change while it's checked
				err = <-testError
			}

			// Check results
			if err == nil {
				assert.Equal(t, tc.expectedCount, tc.provider.count())
			}

			assert.FileExists(t, updater.targetScriptFile)
			switch tc.expectProvided {
			case true:
				assert.FileExists(t, fileUpdater.providedFile)
			case false:
				assert.NoFileExists(t, fileUpdater.providedFile)
			}
			switch tc.expectUpdated {
			case true:
				assert.FileExists(t, fileUpdater.updatedFile)
			case false:
				assert.NoFileExists(t, fileUpdater.updatedFile)
			}

			switch tc.assertOn {
			case "success":
				assert.NoError(t, err)
			case "fail":
				assert.NotNil(t, err)
				assert.Contains(t, err.Error(), "Failed to Provide")
			}
		})
	}
}

// TestRunnerRunSidecarBlocksUntilCancelled tests sidecar mode with no
// periodic refresh and no informer. The container must keep running until the
// context is cancelled (the entrypoint cancels it on SIGTERM/SIGINT).
func TestRunnerRunSidecarBlocksUntilCancelled(t *testing.T) {
	provider := goodProvider()
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refreshConfig := ProviderRefreshConfig{
		Mode:                  config.ContainerModeSidecar,
		SecretRefreshInterval: time.Duration(0), // No periodic refresh, and no informer events
	}

	// Run the secrets provider in a goroutine
	done := make(chan error, 1)
	go func() {
		done <- newTestRunner(provider.provide, updater.fileUpdater, nil).Run(ctx, refreshConfig)
	}()

	// Give it time to complete initial provision, then verify it's still running
	select {
	case err := <-done:
		t.Fatalf("Run exited unexpectedly - should block until cancelled: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err, "Should shut down gracefully without error")
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}

	// Verify initial provision completed (checked after shutdown to avoid a data race)
	assert.Equal(t, 1, provider.count(), "Provider should be called once initially")
	assert.FileExists(t, updater.fileUpdater.providedFile)
}

func TestRunnerRunStandaloneHealthEndpoints(t *testing.T) {
	provider := goodProvider()
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	// Create HTTP server
	httpServer, err := server.NewServer("127.0.0.1:0")
	require.NoError(t, err)
	httpServer.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}()

	serverAddress := httpServer.Address()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refreshConfig := ProviderRefreshConfig{
		Mode:                  config.ContainerModeStandalone,
		SecretRefreshInterval: 0,
	}

	done := make(chan error, 1)
	go func() {
		done <- newTestRunner(provider.provide, updater.fileUpdater, httpServer).Run(ctx, refreshConfig)
	}()

	baseURL := "http://" + serverAddress
	client := &http.Client{Timeout: 200 * time.Millisecond}

	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get(baseURL + "/healthz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 20*time.Millisecond)

	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get(baseURL + "/readyz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 20*time.Millisecond)

	cancel()
	select {
	case runErr := <-done:
		assert.NoError(t, runErr)
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop within timeout")
	}
}

func TestRunnerRunStandaloneReadinessRecoversAfterInitialFailure(t *testing.T) {
	providerCallCount := 0
	provider := func(context.Context) (bool, error) {
		providerCallCount++
		if providerCallCount == 1 {
			return false, errors.New("Failed to Provide")
		}
		return true, nil
	}

	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	httpServer, err := server.NewServer("127.0.0.1:0")
	require.NoError(t, err)
	httpServer.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refreshConfig := ProviderRefreshConfig{
		Mode:                  config.ContainerModeStandalone,
		SecretRefreshInterval: 300 * time.Millisecond,
	}

	done := make(chan error, 1)
	go func() {
		done <- newTestRunner(provider, updater.fileUpdater, httpServer).Run(ctx, refreshConfig)
	}()

	baseURL := "http://" + httpServer.Address()
	client := &http.Client{Timeout: 200 * time.Millisecond}

	// Wait for initial provision to complete (which will fail)
	time.Sleep(100 * time.Millisecond)

	// Verify readyz returns 503 after first failure
	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get(baseURL + "/readyz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	}, 500*time.Millisecond, 50*time.Millisecond, "readyz should return 503 after initial failure")

	// Wait for next refresh cycle (which will succeed)
	time.Sleep(400 * time.Millisecond)

	// Verify readyz recovers to 200 after successful provision
	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get(baseURL + "/readyz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 1*time.Second, 50*time.Millisecond, "readyz should return 200 after recovery")

	cancel()
	select {
	case runErr := <-done:
		assert.NoError(t, runErr)
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop within timeout")
	}
}

func TestNewProviderForType(t *testing.T) {
	t.Run("Returns error for unknown provider type", func(t *testing.T) {
		_, err := NewProviderForType(nil, ProviderConfig{
			CommonProviderConfig: CommonProviderConfig{
				StoreType: "unknown_type",
			},
		})
		require.NotNil(t, err)
		assert.Contains(t, err[0].Error(), "CSPFK054E")
	})

	t.Run("Returns file provider for 'file' type", func(t *testing.T) {
		provider, err := NewProviderForType(nil, ProviderConfig{
			CommonProviderConfig: CommonProviderConfig{
				StoreType: "file",
			},
			P2FProviderConfig: pushtofile.P2FProviderConfig{},
		})
		require.Nil(t, err)
		assert.NotNil(t, provider.Provide)
		assert.Nil(t, provider.Cleaner)
	})

	t.Run("Returns k8s provider for 'k8s_secrets' type", func(t *testing.T) {
		provider, err := NewProviderForType(nil, ProviderConfig{
			CommonProviderConfig: CommonProviderConfig{
				StoreType: "k8s_secrets",
			},
			K8sProviderConfig: k8ssecretsstorage.K8sProviderConfig{},
		})
		require.Nil(t, err)
		assert.NotNil(t, provider.Provide)
		assert.NotNil(t, provider.Cleaner)
	})
}

func TestInformerTriggeredProviderBatching(t *testing.T) {
	tests := []struct {
		name                string
		batches             []int // Batch sizes - each batch is a series of rapid events, then we wait before triggering the next batch
		expectedCallCount   int
		expectedBatchCounts []int // Expected batch counts logged (nil means no batch logs expected)
	}{
		{
			name:                "single event triggers one call and no batch log",
			batches:             []int{1},
			expectedCallCount:   1,
			expectedBatchCounts: nil,
		},
		{
			name:                "multiple rapid events batched into one call",
			batches:             []int{5},
			expectedCallCount:   1,
			expectedBatchCounts: []int{5},
		},
		{
			name:                "many rapid events batched into one call",
			batches:             []int{100},
			expectedCallCount:   1,
			expectedBatchCounts: []int{100},
		},
		{
			name:                "events spaced apart trigger separate calls and no batch logs",
			batches:             []int{1, 1, 1},
			expectedCallCount:   3,
			expectedBatchCounts: nil,
		},
		{
			name:                "multiple batches with multiple events each",
			batches:             []int{5, 5, 5},
			expectedCallCount:   3,
			expectedBatchCounts: []int{5, 5, 5},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logBuffer bytes.Buffer
			logger.InfoLogger = log.New(&logBuffer, "", 0)

			mockProv := goodProvider()
			updater, err := newTestStatusUpdater(injectErrs{})
			require.NoError(t, err)
			defer updater.cleanup()

			// Setup informer
			eventsChan := make(chan k8sinformer.SecretEvent, 100)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := informerConfig{
				informerEvents: eventsChan,
				errors:         make(chan error, 1),
				onSetReady:     func(error) {},
			}
			stopped := make(chan struct{})
			go func() {
				informerTriggeredProvider(ctx, mockProv.provide, cfg, updater.fileUpdater)
				close(stopped)
			}()

			eventIndex := 0
			for batchIdx, batchSize := range tt.batches {
				// Send all events in this batch rapidly
				for i := 0; i < batchSize; i++ {
					eventsChan <- k8sinformer.SecretEvent{
						Secret: &v1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Name:      fmt.Sprintf("secret-%d", eventIndex),
								Namespace: "test-namespace",
							},
						},
						EventType: k8sinformer.SecretEventTypeAdd,
					}
					eventIndex++
				}

				// Wait before sending next batch (except after the last batch)
				if batchIdx < len(tt.batches)-1 {
					time.Sleep(informerDebounceDelay + (20 * time.Millisecond))
				}
			}

			// Wait for final debounce period
			time.Sleep(informerDebounceDelay + (20 * time.Millisecond))

			// Cleanup
			cancel()
			<-stopped

			// Verify results
			assert.Equal(t, tt.expectedCallCount, mockProv.count())
			logMessages := logBuffer.String()
			if len(tt.expectedBatchCounts) == 0 {
				assert.NotContains(t, logMessages, "CSPFK031I", "Batch log should not be present")
			} else {
				for _, expectedBatchCount := range tt.expectedBatchCounts {
					expectedLog := fmt.Sprintf(messages.CSPFK031I, expectedBatchCount)
					assert.Contains(t, logMessages, expectedLog, "Batch count log should be present")
				}
			}
		})
	}
}

func TestWaitForQuitOrError(t *testing.T) {
	refreshErr := errors.New("Failed to Provide")

	t.Run("cancellation returns nil", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.NoError(t, waitForQuitOrError(ctx, config.ContainerModeSidecar, make(chan error)))
	})

	t.Run("sidecar returns first error", func(t *testing.T) {
		errs := make(chan error, 1)
		errs <- refreshErr
		assert.Equal(t, refreshErr, waitForQuitOrError(t.Context(), config.ContainerModeSidecar, errs))
	})

	t.Run("standalone ignores errors until cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		errs := make(chan error)
		done := make(chan error, 1)
		go func() { done <- waitForQuitOrError(ctx, config.ContainerModeStandalone, errs) }()

		// Unbuffered sends only complete once the loop has received them,
		// proving it's still running after each error
		errs <- refreshErr
		errs <- refreshErr
		cancel()

		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(time.Second):
			t.Fatal("waitForQuitOrError did not return after cancellation")
		}
	})
}

type mockK8sSecretsCleaner struct {
	removedKeys  map[string][]string
	cleanupCalls chan map[string][]string
}

func (m *mockK8sSecretsCleaner) ProvideWithCleanup(_ context.Context, keysToRemove map[string][]string) (bool, error) {
	m.cleanupCalls <- keysToRemove
	return false, nil
}

func (m *mockK8sSecretsCleaner) GetRemovedKeys(_, _ *v1.Secret) map[string][]string {
	return m.removedKeys
}

func (m *mockK8sSecretsCleaner) MergeReAddedKeys(keysToRemoveCumulative map[string][]string, _, _ *v1.Secret) map[string][]string {
	return keysToRemoveCumulative
}

func TestInformerTriggeredProviderCleansUpRemovedKeys(t *testing.T) {
	mockProv := goodProvider()
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	cleaner := &mockK8sSecretsCleaner{
		removedKeys:  map[string][]string{"test-namespace/secret": {"removed-key"}},
		cleanupCalls: make(chan map[string][]string, 1),
	}
	eventsChan := make(chan k8sinformer.SecretEvent, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := informerConfig{
		informerEvents: eventsChan,
		cleaner:        cleaner,
		errors:         make(chan error, 1),
		onSetReady:     func(error) {},
	}
	stopped := make(chan struct{})
	go func() {
		informerTriggeredProvider(ctx, mockProv.provide, cfg, updater.fileUpdater)
		close(stopped)
	}()

	eventsChan <- k8sinformer.SecretEvent{
		Secret:    &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: "test-namespace"}},
		OldSecret: &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: "test-namespace"}},
		EventType: k8sinformer.SecretEventTypeUpdate,
	}

	select {
	case keys := <-cleaner.cleanupCalls:
		assert.Equal(t, cleaner.removedKeys, keys)
	case <-time.After(2 * time.Second):
		t.Fatal("ProvideWithCleanup was not called for an update event with removed keys")
	}

	cancel()
	<-stopped
	assert.Equal(t, 0, mockProv.count(), "Provider should not be called when cleanup handles the update")
}

func TestRunnerRunWaitsForRefreshToFinish(t *testing.T) {
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	// The first call is the initial provision. The second is a periodic refresh
	// that's still running when the context is cancelled.
	refreshStarted := make(chan struct{})
	var calls, finished atomic.Int32
	provider := func(context.Context) (bool, error) {
		if calls.Add(1) == 2 {
			close(refreshStarted)
			time.Sleep(200 * time.Millisecond)
			finished.Add(1)
		}
		return false, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- newTestRunner(provider, updater.fileUpdater, nil).Run(ctx, ProviderRefreshConfig{
			Mode:                  config.ContainerModeSidecar,
			SecretRefreshInterval: 50 * time.Millisecond,
		})
	}()

	<-refreshStarted
	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, int32(1), finished.Load(), "in-flight refresh should finish before Run returns")
	assert.Equal(t, int32(2), calls.Load(), "no refresh should start after cancellation")
}

func TestRetryableSecretProviderStopsOnCancel(t *testing.T) {
	var errBuffer bytes.Buffer
	origErrorLogger := logger.ErrorLogger
	logger.ErrorLogger = log.New(&errBuffer, "", 0)
	defer func() { logger.ErrorLogger = origErrorLogger }()

	ctx, cancel := context.WithCancel(t.Context())
	retryableProvider := RetryableSecretProvider(
		10*time.Millisecond, -1, badProvider().provide, nil,
	)

	time.AfterFunc(50*time.Millisecond, cancel)
	done := make(chan error, 1)
	go func() {
		_, err := retryableProvider(ctx)
		done <- err
	}()

	select {
	case err := <-done:
		assert.Error(t, err)
		assert.NotContains(t, errBuffer.String(), "CSPFK038E", "cancellation is not exhausted retries")
	case <-time.After(2 * time.Second):
		t.Fatal("unlimited retries did not stop after cancellation")
	}
}

func TestRetryableSecretProviderConcurrentCalls(t *testing.T) {
	// Each call should get its own retry budget: 1 attempt + 2 retries
	var attempts atomic.Int32
	alwaysFails := func(context.Context) (bool, error) {
		attempts.Add(1)
		return false, errors.New("Failed to Provide")
	}
	retryableProvider := RetryableSecretProvider(
		10*time.Millisecond, 2, alwaysFails, nil,
	)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := retryableProvider(t.Context())
			assert.Error(t, err)
		})
	}
	wg.Wait()

	assert.Equal(t, int32(6), attempts.Load())
}

func TestRunnerRunShutdownDuringInitialRetries(t *testing.T) {
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- newTestRunner(badProvider().provide, updater.fileUpdater, nil).Run(ctx, ProviderRefreshConfig{
			Mode:                  config.ContainerModeStandalone,
			SecretRefreshInterval: time.Minute,
			RetryInterval:         10 * time.Millisecond,
			RetryCountLimit:       -1, // standalone default: retry forever
		})
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Run kept retrying after cancellation")
	}
	assert.NoFileExists(t, updater.fileUpdater.providedFile)
}

func TestRunnerRunUsesProviderCleanerForInformerEvents(t *testing.T) {
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	cleaner := &mockK8sSecretsCleaner{
		removedKeys:  map[string][]string{"test-namespace/secret": {"removed-key"}},
		cleanupCalls: make(chan map[string][]string, 1),
	}
	events := make(chan k8sinformer.SecretEvent, 1)
	runner := &Runner{
		Provider: Provider{Provide: goodProvider().provide, Cleaner: cleaner},
		Status:   updater.fileUpdater,
		Events:   events,
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runner.Run(ctx, ProviderRefreshConfig{Mode: config.ContainerModeSidecar})
	}()

	secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: "test-namespace"}}
	events <- k8sinformer.SecretEvent{Secret: secret, OldSecret: secret, EventType: k8sinformer.SecretEventTypeUpdate}

	select {
	case keys := <-cleaner.cleanupCalls:
		assert.Equal(t, cleaner.removedKeys, keys)
	case <-time.After(2 * time.Second):
		t.Fatal("Provider.Cleaner was not used for an informer update event")
	}

	cancel()
	assert.NoError(t, <-done)
}

type fakeHealthReporter struct {
	unhealthy atomic.Bool
}

func (f *fakeHealthReporter) SetHealthy(healthy bool) {
	f.unhealthy.Store(!healthy)
}

func TestDetectStall(t *testing.T) {
	t.Run("attempt within timeout keeps process healthy", func(t *testing.T) {
		health := &fakeHealthReporter{}
		provide := detectStall(50*time.Millisecond, health, goodProvider().provide)

		_, err := provide(t.Context())
		require.NoError(t, err)
		// Let the timer fire if it wasn't stopped
		time.Sleep(100 * time.Millisecond)
		assert.False(t, health.unhealthy.Load())
	})

	t.Run("attempt over timeout marks process unhealthy", func(t *testing.T) {
		health := &fakeHealthReporter{}
		unblock := make(chan struct{})
		provide := detectStall(20*time.Millisecond, health, func(context.Context) (bool, error) {
			<-unblock
			return false, nil
		})

		done := make(chan struct{})
		go func() {
			_, _ = provide(t.Context())
			close(done)
		}()

		assert.Eventually(t, health.unhealthy.Load, time.Second, 10*time.Millisecond)
		close(unblock)
		<-done
		assert.True(t, health.unhealthy.Load(), "process should stay unhealthy after a stall")
	})

	t.Run("retrying fast-failing attempts isn't a stall", func(t *testing.T) {
		health := &fakeHealthReporter{}
		failing := func(context.Context) (bool, error) { return false, errors.New("Failed to Provide") }
		provide := RetryableSecretProvider(
			10*time.Millisecond, -1, detectStall(50*time.Millisecond, health, failing), nil,
		)

		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		_, err := provide(ctx)
		assert.Error(t, err)
		assert.False(t, health.unhealthy.Load())
	})
}

func TestRunnerRunStandaloneStalledRefreshFailsLiveness(t *testing.T) {
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	httpServer, err := server.NewServer("127.0.0.1:0")
	require.NoError(t, err)
	httpServer.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}()

	// The initial provision succeeds, then a periodic refresh gets stuck
	unblock := make(chan struct{})
	var calls atomic.Int32
	provider := func(context.Context) (bool, error) {
		if calls.Add(1) == 2 {
			<-unblock
		}
		return false, nil
	}
	runner := newTestRunner(provider, updater.fileUpdater, httpServer)
	runner.Health = httpServer

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runner.Run(ctx, ProviderRefreshConfig{
			Mode:                  config.ContainerModeStandalone,
			SecretRefreshInterval: 50 * time.Millisecond,
			StallTimeout:          100 * time.Millisecond,
		})
	}()

	client := &http.Client{Timeout: 200 * time.Millisecond}
	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get("http://" + httpServer.Address() + "/healthz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	}, 2*time.Second, 20*time.Millisecond, "healthz should return 503 once a refresh stalls")

	close(unblock)
	cancel()
	assert.NoError(t, <-done)
}

func TestRunnerRunDetectsStalledCleanup(t *testing.T) {
	updater, err := newTestStatusUpdater(injectErrs{})
	require.NoError(t, err)
	defer updater.cleanup()

	// Unbuffered, so ProvideWithCleanup blocks until the call is received
	cleaner := &mockK8sSecretsCleaner{
		removedKeys:  map[string][]string{"test-namespace/secret": {"removed-key"}},
		cleanupCalls: make(chan map[string][]string),
	}
	events := make(chan k8sinformer.SecretEvent, 1)
	health := &fakeHealthReporter{}
	runner := &Runner{
		Provider: Provider{Provide: goodProvider().provide, Cleaner: cleaner},
		Status:   updater.fileUpdater,
		Health:   health,
		Events:   events,
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runner.Run(ctx, ProviderRefreshConfig{
			Mode:         config.ContainerModeStandalone,
			StallTimeout: 50 * time.Millisecond,
		})
	}()

	secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: "test-namespace"}}
	events <- k8sinformer.SecretEvent{Secret: secret, OldSecret: secret, EventType: k8sinformer.SecretEventTypeUpdate}

	assert.Eventually(t, health.unhealthy.Load, 2*time.Second, 10*time.Millisecond)
	<-cleaner.cleanupCalls
	cancel()
	assert.NoError(t, <-done)
}
