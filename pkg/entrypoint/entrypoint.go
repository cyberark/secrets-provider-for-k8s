package entrypoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	authnConfig "github.com/cyberark/conjur-authn-k8s-client/pkg/authenticator/config"
	"github.com/cyberark/conjur-authn-k8s-client/pkg/log"
	"github.com/cyberark/conjur-opentelemetry-tracer/pkg/trace"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/log/messages"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/annotations"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/clients/conjur"
	k8sClient "github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/clients/k8s"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/config"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/k8sinformer"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/k8ssecretsstorage"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/pushtofile"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/server"
	"go.opentelemetry.io/otel/attribute"
)

const (
	defaultContainerMode       = string(config.ContainerModeInit)
	defaultAnnotationsFilePath = "/conjur/podinfo/annotations"
	defaultSecretsBasePath     = "/conjur/secrets"
	defaultTemplatesBasePath   = "/conjur/templates"
	tracerName                 = "secrets-provider"
	tracerService              = "secrets-provider"
	tracerEnvironment          = "production"
	tracerID                   = 1
	// maxHTTPTimeout caps CONJUR_HTTP_TIMEOUT when deriving the stall timeout,
	// so that absurd values can't overflow it
	maxHTTPTimeout = 24 * time.Hour
)

var envAnnotationsConversion = map[string]string{
	"CONJUR_AUTHN_LOGIN":     "conjur.org/authn-identity",
	"CONTAINER_MODE":         "conjur.org/container-mode",
	"SECRETS_DESTINATION":    "conjur.org/secrets-destination",
	"K8S_SECRETS":            "conjur.org/k8s-secrets",
	"RETRY_COUNT_LIMIT":      "conjur.org/retry-count-limit",
	"RETRY_INTERVAL_SEC":     "conjur.org/retry-interval-sec",
	"DEBUG":                  "conjur.org/debug-logging",
	"LOG_LEVEL":              "conjur.org/log-level",
	"JAEGER_COLLECTOR_URL":   "conjur.org/jaeger-collector-url",
	"LOG_TRACES":             "conjur.org/log-traces",
	"JWT_TOKEN_PATH":         "conjur.org/jwt-token-path",
	"REMOVE_DELETED_SECRETS": "conjur.org/remove-deleted-secrets-enabled",
	"NAMESPACE_ALLOWLIST":    "conjur.org/namespace-allowlist",
	"SERVER_ADDRESS":         "conjur.org/server-address",
}

func StartSecretsProvider() {
	exitCode := startSecretsProviderWithDeps(
		defaultAnnotationsFilePath,
		defaultSecretsBasePath,
		defaultTemplatesBasePath,
		conjur.NewSecretRetriever,
		conjur.NewAuthenticator,
		secrets.NewProviderForType,
		secrets.NewStatusUpdater(),
	)
	os.Exit(exitCode)
}

func startSecretsProviderWithDeps(
	annotationsFilePath string,
	secretsBasePath string,
	templatesBasePath string,
	retrieverFactory conjur.RetrieverFactory,
	authenticatorFactory conjur.AuthenticatorFactory,
	providerFactory secrets.ProviderFactory,
	statusUpdater secrets.StatusUpdater,
) (exitCode int) {
	exitCode = 0

	// Pod annotations take precedence over environment variables. Reading errors
	// are reported once the tracer exists, so they're recorded on a span.
	podAnnotations, annotationsErr := readAnnotations(annotationsFilePath)
	customEnv := newCustomEnv(podAnnotations)
	authnConfig.SetLogLevel(customEnv)

	logError := func(errStr string) {
		log.Error(errStr)
		exitCode = 1
	}

	log.Info(messages.CSPFK008I, secrets.FullVersionName)

	// Create a TracerProvider, Tracer, and top-level (parent) Span
	tracerType, tracerURL := getTracerConfig(podAnnotations)
	ctx, tracer, deferFunc, err := createTracer(tracerType, tracerURL)
	defer deferFunc(ctx)
	if err != nil {
		logError(err.Error())
		return
	}

	// Process Pod Annotations
	if err := processAnnotations(ctx, tracer, podAnnotations, annotationsErr); err != nil {
		logError(err.Error())
		return
	}

	// Retrieves secrets using provided access token (after auth)
	secretRetriever, err := secretRetriever(ctx, tracer, customEnv, retrieverFactory, authenticatorFactory)
	if err != nil {
		logError(err.Error())
		return
	}

	provider, secretsConfig, resolvedNamespaceAllowlist, err := secretsProvider(
		ctx,
		tracer,
		podAnnotations,
		secretsBasePath,
		templatesBasePath,
		secretRetriever,
		providerFactory,
	)
	if err != nil {
		logError(err.Error())
		return
	}

	containerMode := secretsConfig.ContainerMode
	runOnce := containerMode.RunsOnce()

	// Create HTTP server for standalone mode (supports both k8s_secrets and push-to-file)
	var httpServer *server.Server
	if containerMode == config.ContainerModeStandalone {
		var err error
		httpServer, err = server.NewServer(secretsConfig.ServerAddress)
		if err != nil {
			logError(fmt.Sprintf(messages.CSPFK094E, err))
			return
		}

		httpServer.Start()
	}
	defer func() {
		if httpServer != nil {
			shutdownCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			_ = httpServer.Shutdown(shutdownCtx)
		}
	}()

	// Create channel for informer events only when using labeled secrets mode
	var informerEventsChan chan k8sinformer.SecretEvent
	var informer *k8sinformer.SecretInformer

	// Start the K8s Secret informer ONLY when the following conditions are met:
	// - Container mode is sidecar or standalone
	// - Store type is k8s_secrets
	// - There are no pre-configured secrets on the SP container config (using labeled secrets)
	if !runOnce && secretsConfig.StoreType == config.K8s && len(secretsConfig.RequiredK8sSecrets) == 0 {
		// Create channel for informer events
		informerEventsChan = make(chan k8sinformer.SecretEvent, 10)

		k8sClientset, err := k8sinformer.NewInClusterK8sClient()
		if err != nil {
			log.Warn(messages.CSPFK071E, err)
		} else {
			notifier := k8sinformer.NewChannelNotifier(informerEventsChan)
			informer = k8sinformer.NewSecretInformer(k8sClientset, secretsConfig.PodNamespace, resolvedNamespaceAllowlist, notifier)

			// Log an error and continue running the Secrets Provider even if the informer fails to start since it
			// will refresh secrets on each time-based interval assuming we rebuild the list on each run in this mode
			if err := informer.Start(); err != nil {
				log.Error(messages.CSPFK072E, err)
				informer.Stop()
			}
		}
	}

	defer func() {
		// Clean up informer if it was started
		if informer != nil {
			informer.Stop()
		}
	}()

	runCtx := ctx
	if !runOnce {
		// Handle SIGTERM/SIGINT for graceful shutdown when running as sidecar or standalone
		var stop context.CancelFunc
		runCtx, stop = cancelOnSignal(ctx)
		defer stop()
	}

	runner := &secrets.Runner{
		Provider: provider,
		Status:   statusUpdater,
		Events:   informerEventsChan,
	}
	// Only set when it exists: a nil *server.Server in the interface wouldn't be nil
	if httpServer != nil {
		runner.Readiness = httpServer
		runner.Health = httpServer
	}
	if err = runner.Run(runCtx, secrets.ProviderRefreshConfig{
		Mode:                  containerMode,
		SecretRefreshInterval: secretsConfig.SecretsRefreshInterval,
		RetryInterval:         time.Duration(secretsConfig.RetryIntervalSec) * time.Second,
		RetryCountLimit:       secretsConfig.RetryCountLimit,
		StallTimeout:          stallTimeout(os.Getenv("CONJUR_HTTP_TIMEOUT")),
	}); err != nil {
		logError(err.Error())
	}
	return
}

// readAnnotations reads the Pod annotations file. It returns nil annotations
// and no error if the file doesn't exist.
func readAnnotations(annotationsFilePath string) (map[string]string, error) {
	// Only attempt to populate from annotations if the annotations file exists
	// TODO: Figure out strategy for dealing with explicit annotation file path
	// set by user. In that case we can't just ignore that the file is missing.
	if _, err := os.Stat(annotationsFilePath); err != nil {
		return nil, nil
	}
	return annotations.NewAnnotationsFromFile(annotationsFilePath)
}

// processAnnotations reports readErr from reading the Pod annotations, or
// validates the annotations that were read.
func processAnnotations(ctx context.Context, tracer trace.Tracer, podAnnotations map[string]string, readErr error) error {
	if podAnnotations == nil && readErr == nil {
		// No annotations file
		return nil
	}

	_, span := tracer.Start(ctx, "Process Annotations")
	defer span.End()
	if readErr != nil {
		log.Error(readErr.Error())
		span.RecordErrorAndSetStatus(readErr)
		return readErr
	}

	errLogs, infoLogs := config.ValidateAnnotations(podAnnotations)
	if err := logErrorsAndInfos(errLogs, infoLogs); err != nil {
		log.Error(messages.CSPFK049E)
		span.RecordErrorAndSetStatus(errors.New(messages.CSPFK049E))
		return err
	}
	return nil
}

// secretRetriever creates an authenticator using the factory and returns a
// RetrieveSecretsFunc that fetches secrets using Conjur access tokens.
func secretRetriever(
	ctx context.Context,
	tracer trace.Tracer,
	customEnv conjur.EnvFunc,
	retrieverFactory conjur.RetrieverFactory,
	authenticatorFactory conjur.AuthenticatorFactory,
) (conjur.RetrieveSecretsFunc, error) {
	_, span := tracer.Start(ctx, "Create authenticator")
	defer span.End()

	// Create authenticator using the factory
	// The factory internally handles loading config based on authenticator type
	authenticator, err := authenticatorFactory(customEnv)
	if err != nil {
		span.RecordErrorAndSetStatus(err)
		log.Error(err.Error())
		return nil, err
	}

	// Create secret retriever using the factory
	return retrieverFactory(authenticator)
}

func secretsProvider(
	ctx context.Context,
	tracer trace.Tracer,
	podAnnotations map[string]string,
	secretsBasePath string,
	templatesBasePath string,
	secretRetriever conjur.RetrieveSecretsFunc,
	providerFactory secrets.ProviderFactory,
) (secrets.Provider, *config.Config, config.NamespaceAllowlistSet, error) {
	_, span := tracer.Start(ctx, "Create single-use secrets provider")
	defer span.End()

	// Initialize Secrets Provider configuration
	secretsConfig, err := setupSecretsConfig(podAnnotations)
	if err != nil {
		log.Error(err.Error())
		span.RecordErrorAndSetStatus(err)
		return secrets.Provider{}, nil, nil, err
	}

	// Resolve namespace allowlist for standalone mode
	var namespaceAllowlist config.NamespaceAllowlistSet
	if secretsConfig.ContainerMode == config.ContainerModeStandalone {
		parsedAllowlist, err := config.ParseNamespaceAllowlist(secretsConfig.NamespaceAllowlist)
		if err != nil {
			log.Error(err.Error())
			span.RecordErrorAndSetStatus(err)
			return secrets.Provider{}, nil, nil, err
		}
		if len(parsedAllowlist) > 0 {
			namespaceAllowlist, err = k8sClient.ResolveNamespaceAllowlist(parsedAllowlist)
			if err != nil {
				log.Error(messages.CSPFK071E, err)
				span.RecordErrorAndSetStatus(err)
				return secrets.Provider{}, nil, nil, err
			}
		}
	}

	providerConfig := &secrets.ProviderConfig{
		CommonProviderConfig: secrets.CommonProviderConfig{
			StoreType:       secretsConfig.StoreType,
			SanitizeEnabled: secretsConfig.SanitizeEnabled,
		},
		K8sProviderConfig: k8ssecretsstorage.K8sProviderConfig{
			PodNamespace:       secretsConfig.PodNamespace,
			RequiredK8sSecrets: secretsConfig.RequiredK8sSecrets,
			NamespaceAllowlist: namespaceAllowlist,
		},
		P2FProviderConfig: pushtofile.P2FProviderConfig{
			SecretFileBasePath:   secretsBasePath,
			TemplateFileBasePath: templatesBasePath,
			AnnotationsMap:       podAnnotations,
		},
	}

	// Tag the span with the secrets provider mode
	span.SetAttributes(attribute.String("store_type", secretsConfig.StoreType))

	// Create a secrets provider
	provider, errs := providerFactory(secretRetriever, *providerConfig)
	if err := logErrorsAndInfos(errs, nil); err != nil {
		log.Error(messages.CSPFK053E)
		span.RecordErrorAndSetStatus(errors.New(messages.CSPFK053E))
		return secrets.Provider{}, nil, nil, err
	}

	return provider, secretsConfig, namespaceAllowlist, nil
}

// cancelOnSignal returns a copy of ctx that is cancelled when the process
// receives SIGTERM or SIGINT. Call the returned CancelFunc to release resources.
func cancelOnSignal(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		defer signal.Stop(sigChan)
		select {
		case sig := <-sigChan:
			log.Info(messages.CSPFK041I, sig)
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// stallTimeout returns how long a single provisioning attempt may run before the
// process is considered stuck. It scales with the Conjur HTTP timeout, so slow
// requests that are still within their timeout aren't mistaken for a stall.
func stallTimeout(httpTimeoutSetting string) time.Duration {
	return max(
		secrets.DefaultStallTimeout,
		secrets.StallTimeoutPerHTTPTimeout*parseHTTPTimeout(httpTimeoutSetting),
	)
}

// parseHTTPTimeout parses CONJUR_HTTP_TIMEOUT, which conjur-api-go reads as a
// number of seconds and conjur-authn-k8s-client as a duration. It returns 0 if
// the setting is empty or invalid, and caps it at maxHTTPTimeout.
func parseHTTPTimeout(setting string) time.Duration {
	if seconds, err := strconv.Atoi(setting); err == nil {
		// Cap before converting, since the conversion itself can overflow
		return time.Duration(min(seconds, int(maxHTTPTimeout/time.Second))) * time.Second
	}
	timeout, _ := time.ParseDuration(setting)
	return min(timeout, maxHTTPTimeout)
}

// newCustomEnv returns an EnvFunc that looks up a setting in the Pod annotations
// first, then in the environment.
func newCustomEnv(podAnnotations map[string]string) conjur.EnvFunc {
	return func(key string) string {
		if annotation, ok := envAnnotationsConversion[key]; ok {
			if value := podAnnotations[annotation]; value != "" {
				log.Info(messages.CSPFK014I, key, fmt.Sprintf("annotation %s", annotation))
				return value
			}

			if value := os.Getenv(key); value == "" && key == "CONTAINER_MODE" {
				log.Info(messages.CSPFK014I, key, "default")
				return defaultContainerMode
			}

			log.Info(messages.CSPFK014I, key, "environment")
		}

		return os.Getenv(key)
	}
}

func setupSecretsConfig(podAnnotations map[string]string) (*config.Config, error) {
	secretsProviderSettings := config.GatherSecretsProviderSettings(podAnnotations)

	errLogs, infoLogs := config.ValidateSecretsProviderSettings(secretsProviderSettings)
	if err := logErrorsAndInfos(errLogs, infoLogs); err != nil {
		log.Error(messages.CSPFK015E)
		return nil, err
	}

	return config.NewConfig(secretsProviderSettings), nil
}

func logErrorsAndInfos(errLogs []error, infoLogs []error) error {
	for _, err := range infoLogs {
		log.Info(err.Error())
	}
	if len(errLogs) > 0 {
		for _, err := range errLogs {
			log.Error(err.Error())
		}
		return errors.New("fatal errors occurred, check Secrets Provider logs")
	}
	return nil
}
