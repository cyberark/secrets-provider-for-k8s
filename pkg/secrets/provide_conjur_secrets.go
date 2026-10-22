package secrets

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/cenkalti/backoff"
	"github.com/cyberark/conjur-authn-k8s-client/pkg/log"

	"github.com/cyberark/secrets-provider-for-k8s/pkg/log/messages"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/clients/conjur"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/config"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/k8sinformer"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/k8ssecretsstorage"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/pushtofile"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/utils"
	v1 "k8s.io/api/core/v1"
)

const (
	// shutdownGracePeriod bounds how long shutdown waits for an in-flight refresh to
	// finish, so a provider call blocked on retries can't hold up container termination
	shutdownGracePeriod      = time.Duration(5 * time.Second)
	informerDebounceDelay    = time.Duration(200 * time.Millisecond)
	informerDebounceMaxDelay = time.Duration(10 * time.Second)
	// DefaultStallTimeout is the minimum time a single provisioning attempt may run
	// before the process is considered stuck. Every Conjur and K8s call has its own
	// timeout, so an attempt running this long means a bug rather than a slow network.
	DefaultStallTimeout = time.Duration(10 * time.Minute)
	// StallTimeoutPerHTTPTimeout is how many Conjur HTTP timeouts a single
	// provisioning attempt may use up before it's considered stuck, for when
	// CONJUR_HTTP_TIMEOUT is set high enough to exceed DefaultStallTimeout.
	StallTimeoutPerHTTPTimeout = 10
)

// CommonProviderConfig provides config that is common to all providers
type CommonProviderConfig struct {
	StoreType       string
	SanitizeEnabled bool
}

// ProviderConfig provides the configuration necessary to create a secrets
// Provider.
type ProviderConfig struct {
	CommonProviderConfig
	k8ssecretsstorage.K8sProviderConfig
	pushtofile.P2FProviderConfig
}

// ProviderFunc describes a function type responsible for providing secrets to
// an unspecified target. It returns either an error, or a flag that indicates
// whether any target secret files or Kubernetes Secrets have been updated.
type ProviderFunc func(ctx context.Context) (updated bool, err error)

// K8sSecretsCleaner removes keys that were deleted from a K8s Secret's
// conjur-map. It is implemented by *k8ssecretsstorage.K8sProvider and used to
// handle informer update events.
type K8sSecretsCleaner interface {
	ProvideWithCleanup(ctx context.Context, keysToRemove map[string][]string) (bool, error)
	GetRemovedKeys(oldSecret, newSecret *v1.Secret) map[string][]string
	MergeReAddedKeys(keysToRemoveCumulative map[string][]string, oldSecret, newSecret *v1.Secret) map[string][]string
}

// Provider is a secrets provider for a given store type.
type Provider struct {
	Provide ProviderFunc
	// Cleaner is only set for K8s Secrets mode
	Cleaner K8sSecretsCleaner
}

// ProviderFactory defines a function type for creating a Provider given a
// RetrieveSecretsFunc and ProviderConfig.
type ProviderFactory func(secretsRetrieverFunc conjur.RetrieveSecretsFunc, providerConfig ProviderConfig) (Provider, []error)

// NewProviderForType returns a Provider responsible for providing secrets in a given mode.
func NewProviderForType(
	secretsRetrieverFunc conjur.RetrieveSecretsFunc,
	providerConfig ProviderConfig,
) (Provider, []error) {
	switch providerConfig.StoreType {
	case config.K8s:
		provider := k8ssecretsstorage.NewProvider(
			secretsRetrieverFunc,
			providerConfig.CommonProviderConfig.SanitizeEnabled,
			providerConfig.K8sProviderConfig,
		)
		return Provider{Provide: provider.Provide, Cleaner: provider}, nil
	case config.File:
		provider, err := pushtofile.NewProvider(
			secretsRetrieverFunc,
			providerConfig.CommonProviderConfig.SanitizeEnabled,
			providerConfig.P2FProviderConfig,
		)
		if err != nil {
			return Provider{}, err
		}
		return Provider{Provide: provider.Provide}, nil
	default:
		return Provider{}, []error{fmt.Errorf(
			messages.CSPFK054E,
			providerConfig.StoreType,
		)}
	}
}

// OnRetryFunc is an optional callback invoked on each retry attempt when secret
// retrieval fails. Used to update readiness status so the pod is marked not ready
// while retrying (e.g., when RetryLimit is unlimited and the call blocks).
type OnRetryFunc func(err error)

// RetryableSecretProvider returns a new ProviderFunc, which wraps the provided ProviderFunc
// in a limitedBackOff-restricted Retry call. Retrying stops when the context passed to the
// returned ProviderFunc is cancelled.
func RetryableSecretProvider(
	retryInterval time.Duration,
	retryCountLimit int,
	provideSecrets ProviderFunc,
	onRetry OnRetryFunc,
) ProviderFunc {
	return func(ctx context.Context) (bool, error) {
		// Each call gets its own backoff, since periodic and informer-triggered
		// refreshes may call this concurrently
		limitedBackOff := utils.NewLimitedBackOff(
			retryInterval,
			retryCountLimit,
		)

		var updated bool
		var retErr error

		op := func() error {
			updated, retErr = provideSecrets(ctx)
			return retErr
		}

		notify := func(err error, next time.Duration) {
			if onRetry != nil {
				onRetry(err)
			}
			retries := limitedBackOff.RetryCount()
			limit := "unlimited"
			if limitedBackOff.RetryLimit >= 0 {
				limit = fmt.Sprintf("%d", limitedBackOff.RetryLimit)
			}
			log.Warn(fmt.Sprintf(messages.CSPFK040E, next, retries, limit, err))
		}

		err := backoff.RetryNotify(op, backoff.WithContext(limitedBackOff, ctx), notify)
		if err != nil {
			// Don't report exhausted retries when they stopped because of shutdown
			if ctx.Err() == nil {
				log.Error(messages.CSPFK038E)
			}
			return updated, err
		}
		return updated, nil
	}
}

// ProviderRefreshConfig specifies the secret refresh configuration
// for a repeatable secret provider.
type ProviderRefreshConfig struct {
	Mode                  config.ContainerMode
	SecretRefreshInterval time.Duration
	RetryInterval         time.Duration
	RetryCountLimit       int
	// StallTimeout is how long a single provisioning attempt may run before the
	// process is reported unhealthy. Zero disables stall detection.
	StallTimeout time.Duration
}

// HealthReporter reports whether the process is still making progress,
// e.g. through the standalone mode liveness probe.
type HealthReporter interface {
	SetHealthy(healthy bool)
}

// ReadinessReporter reports whether the latest secrets provisioning succeeded,
// e.g. through the standalone mode readiness probe.
type ReadinessReporter interface {
	SetReady(ready bool)
}

// Runner holds the dependencies for running a secrets provider.
type Runner struct {
	// Provider provides the secrets. Its Cleaner is used for informer events.
	Provider Provider
	Status   StatusUpdater
	// Readiness is optional; leave it nil when there's nothing to report to.
	Readiness ReadinessReporter
	// Health is optional; leave it nil when there's nothing to report to.
	Health HealthReporter
	// Events triggers a refresh on K8s Secret changes. It's optional, and only
	// set for K8s Secrets mode, where Provider has a Cleaner.
	Events <-chan k8sinformer.SecretEvent
}

// Run runs the provider in one of four modes:
//   - Run once and return (for init or application container modes)
//   - Run once and block until ctx is cancelled (for sidecar/standalone mode without refresh)
//   - Run periodically (for sidecar/standalone mode with periodic refresh)
//   - Run on informer events (for sidecar/standalone mode with secret informer)
//
// Periodic and informer-triggered refresh can run at the same time. When
// running repeatedly, it returns when ctx is cancelled, or on the first refresh
// error unless running in standalone mode.
func (r *Runner) Run(ctx context.Context, cfg ProviderRefreshConfig) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	provideSecrets := r.Provider.Provide
	cleaner := r.Provider.Cleaner
	// Wrap before adding retries, so each attempt is timed on its own and
	// retrying indefinitely isn't mistaken for being stuck
	if r.Health != nil && cfg.StallTimeout > 0 {
		provideSecrets = detectStall(cfg.StallTimeout, r.Health, provideSecrets)
		if cleaner != nil {
			cleaner = stallDetectingCleaner{cleaner, cfg.StallTimeout, r.Health}
		}
	}
	status := r.Status
	setReady := func(err error) {
		if r.Readiness != nil {
			r.Readiness.SetReady(err == nil)
		}
	}

	// Wrap with retry logic when config specifies it; pass setReady so readiness
	// is set to false on each retry (critical when retries are unlimited and the
	// call blocks—otherwise setReady(err) would never be reached)
	if cfg.RetryInterval > 0 {
		provideSecrets = RetryableSecretProvider(
			cfg.RetryInterval,
			cfg.RetryCountLimit,
			provideSecrets,
			setReady,
		)
	}

	if err := status.CopyScripts(); err != nil {
		return err
	}

	runOnce := cfg.Mode.RunsOnce()
	_, err := provideSecrets(ctx)
	if err != nil && runOnce {
		// Return immediately upon error, except when running in sidecar/standalone mode
		// In these modes the error may fixable without a container restart
		return err
	}
	if err != nil && ctx.Err() != nil {
		// Shutdown was requested while the initial provisioning was retrying
		return nil
	}
	// Update ready status only based on core secrets provisioning result
	setReady(err)

	// SetSecretsProvided only runs if initial provisioning succeeded
	if err == nil {
		// In sidecar or standalone mode provider should keep running even if this fails
		if err := status.SetSecretsProvided(); err != nil && runOnce {
			return err
		}
	}

	if runOnce {
		return nil
	}

	if r.Events == nil && cfg.SecretRefreshInterval <= 0 {
		// Nothing to refresh, keep the container running until asked to stop
		log.Debug(messages.CSPFK012D)
		<-ctx.Done()
		return nil
	}

	var wg sync.WaitGroup
	defer func() {
		cancel()
		waitWithTimeout(&wg, shutdownGracePeriod)
	}()

	refreshErrors := make(chan error)
	if r.Events != nil {
		informerCfg := informerConfig{
			informerEvents: r.Events,
			cleaner:        cleaner,
			errors:         refreshErrors,
			onSetReady:     setReady,
		}
		wg.Go(func() { informerTriggeredProvider(ctx, provideSecrets, informerCfg, status) })
	}
	if cfg.SecretRefreshInterval > 0 {
		periodicCfg := periodicConfig{
			interval:   cfg.SecretRefreshInterval,
			errors:     refreshErrors,
			onSetReady: setReady,
		}
		wg.Go(func() { periodicSecretProvider(ctx, provideSecrets, periodicCfg, status) })
	}

	return waitForQuitOrError(ctx, cfg.Mode, refreshErrors)
}

// detectStall returns a ProviderFunc that reports the process unhealthy if a
// call of provide runs longer than timeout. It stays unhealthy afterwards, since
// a stuck process needs a restart.
func detectStall(timeout time.Duration, health HealthReporter, provide ProviderFunc) ProviderFunc {
	return func(ctx context.Context) (bool, error) {
		timer := time.AfterFunc(timeout, func() {
			log.Error(messages.CSPFK100E, timeout)
			health.SetHealthy(false)
		})
		defer timer.Stop()
		return provide(ctx)
	}
}

// stallDetectingCleaner applies stall detection to ProvideWithCleanup, which
// isn't called through the provider's ProviderFunc.
type stallDetectingCleaner struct {
	K8sSecretsCleaner
	timeout time.Duration
	health  HealthReporter
}

func (c stallDetectingCleaner) ProvideWithCleanup(ctx context.Context, keysToRemove map[string][]string) (bool, error) {
	provide := func(ctx context.Context) (bool, error) {
		return c.K8sSecretsCleaner.ProvideWithCleanup(ctx, keysToRemove)
	}
	return detectStall(c.timeout, c.health, provide)(ctx)
}

// waitForQuitOrError blocks until ctx is cancelled, or until a refresh error
// is received in a mode that should stop on errors. In standalone mode errors
// are tolerated: they may be fixable without a container restart, and stopping
// the container could affect many workloads if it's a transient error.
// Readiness has already been set to false by the goroutine that reported the error.
func waitForQuitOrError(ctx context.Context, mode config.ContainerMode, errs <-chan error) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errs:
			if mode != config.ContainerModeStandalone {
				return err
			}
		}
	}
}

// waitWithTimeout waits for wg, giving up after timeout.
func waitWithTimeout(wg *sync.WaitGroup, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(timeout):
		log.Warn(messages.CSPFK099E, timeout)
	}
}

// reportError sends err to errs unless ctx is cancelled first, so a refresh
// goroutine can't block forever once Runner.Run stops listening.
func reportError(ctx context.Context, errs chan<- error, err error) {
	select {
	case errs <- err:
	case <-ctx.Done():
	}
}

type periodicConfig struct {
	interval   time.Duration
	errors     chan<- error
	onSetReady func(error)
}

func periodicSecretProvider(
	ctx context.Context,
	provideSecrets ProviderFunc,
	cfg periodicConfig,
	status StatusUpdater,
) {
	ticker := time.NewTicker(cfg.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// select picks randomly between ready cases, so don't start another
			// refresh if a tick arrived at the same time as cancellation
			if ctx.Err() != nil {
				return
			}
			updated, err := provideSecrets(ctx)
			cfg.onSetReady(err)

			if err == nil && updated {
				err = status.SetSecretsUpdated()
			}
			if err != nil {
				reportError(ctx, cfg.errors, err)
			}
		}
	}
}

type informerConfig struct {
	informerEvents <-chan k8sinformer.SecretEvent
	cleaner        K8sSecretsCleaner
	errors         chan<- error
	onSetReady     func(error)
}

func informerTriggeredProvider(
	ctx context.Context,
	provideSecrets ProviderFunc,
	cfg informerConfig,
	status StatusUpdater,
) {
	var debounceTimer *time.Timer
	var timerChan <-chan time.Time
	var eventCount int
	var firstEventTime time.Time
	// Accumulate keys to remove across multiple UPDATE events
	keysToRemoveCumulative := make(map[string][]string)

	runProvideSecrets := func() {
		if eventCount > 1 {
			log.Info(messages.CSPFK031I, eventCount)
		}

		var updated bool
		var err error
		// ProvideWithCleanup is not wrapped with retry logic in the way the provideSecrets func is, so it will only
		// attempt once if keys need removing. If it fails, the cleaner keeps the keys and removes them on its
		// next run, so they can be reset here either way.
		if len(keysToRemoveCumulative) > 0 {
			updated, err = cfg.cleaner.ProvideWithCleanup(ctx, keysToRemoveCumulative)
			keysToRemoveCumulative = make(map[string][]string)
		} else {
			updated, err = provideSecrets(ctx)
		}
		cfg.onSetReady(err)

		if err == nil && updated {
			err = status.SetSecretsUpdated()
		}
		if err != nil {
			reportError(ctx, cfg.errors, err)
		}
		debounceTimer = nil
		timerChan = nil
		eventCount = 0
	}

	for {
		select {
		case <-ctx.Done():
			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			return
		case event := <-cfg.informerEvents:
			log.Info(messages.CSPFK028I, event.EventType, event.Secret.Namespace, event.Secret.Name)
			eventCount++
			if eventCount == 1 {
				firstEventTime = time.Now()
			}

			// If it is an update event, update the cumulative keys to remove
			if event.EventType == k8sinformer.SecretEventTypeUpdate && cfg.cleaner != nil {
				// Merge re-added keys: if a key was removed then re-added before the debounce
				// fires, it should not be in the cleanup list
				keysToRemoveCumulative = cfg.cleaner.MergeReAddedKeys(keysToRemoveCumulative, event.OldSecret, event.Secret)

				// Accumulate keys that were removed from the conjur-map for batch cleanup
				keysToRemove := cfg.cleaner.GetRemovedKeys(event.OldSecret, event.Secret)
				for secretName, keys := range keysToRemove {
					keysToRemoveCumulative[secretName] = append(keysToRemoveCumulative[secretName], keys...)
				}
			}

			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			// Run immediately if we've already exceeded the max delay
			if time.Since(firstEventTime) >= informerDebounceMaxDelay {
				log.Info(messages.CSPFK035I, eventCount)
				runProvideSecrets()
				continue
			}
			debounceTimer = time.NewTimer(informerDebounceDelay)
			timerChan = debounceTimer.C
		case <-timerChan:
			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			runProvideSecrets()
		}
	}
}
