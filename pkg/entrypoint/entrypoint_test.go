package entrypoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cyberark/conjur-authn-k8s-client/pkg/log"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/clients/conjur"
	"github.com/stretchr/testify/assert"
)

type mockRetrieverFactory struct {
	retriever conjur.RetrieveSecretsFunc
	err       error
}

type mockRetriever struct {
	data map[string][]byte
	err  error
}

func (r mockRetriever) Retrieve(c context.Context, ids []string) (map[string][]byte, error) {
	return r.data, r.err
}

type mockProviderFactory struct {
	providerFunc secrets.ProviderFunc
	errs         []error
}

func (p mockProviderFactory) GetProvider(secretsRetrieverFunc conjur.RetrieveSecretsFunc, providerConfig secrets.ProviderConfig) (secrets.Provider, []error) {
	return secrets.Provider{Provide: p.providerFunc}, p.errs
}

type mockStatusUpdater struct{}

func (s mockStatusUpdater) SetSecretsProvided() error {
	return nil
}

func (s mockStatusUpdater) SetSecretsUpdated() error {
	return nil
}

func (s mockStatusUpdater) CopyScripts() error {
	return nil
}

type editableMap map[string]string

func (m editableMap) Delete(key string) editableMap {
	delete(m, key)
	return m
}

func (m editableMap) Edit(key string, value string) editableMap {
	m[key] = value
	return m
}

func (m editableMap) Copy() editableMap {
	mCopy := editableMap{}
	for k, v := range m {
		mCopy[k] = v
	}
	return mCopy
}

type fakeAuth struct {
	token []byte
	err   error
}

func (f *fakeAuth) GetAccessToken(ctx context.Context) ([]byte, error) { return f.token, f.err }

func TestStartSecretsProvider(t *testing.T) {
	tmpDir, _ := os.MkdirTemp("", "entrypoint_test")
	defer os.RemoveAll(tmpDir)

	env := map[string]string{
		"MY_POD_NAME":             "podname",
		"MY_POD_NAMESPACE":        "podnamespace",
		"CONJUR_ACCOUNT":          "default",
		"CONJUR_APPLIANCE_URL":    "https://conjur.myorg.com",
		"CONJUR_AUTHN_URL":        "https://conjur.myorg.com/authn-k8s/authn-service",
		"CONJUR_SSL_CERTIFICATE":  "cert-data",
		"CONJUR_AUTHENTICATOR_ID": "authn-service",
	}
	annots := editableMap{
		"conjur.org/authn-identity":        "host/alice",
		"conjur.org/container-mode":        "init",
		"conjur.org/secrets-destination":   "file",
		"conjur.org/conjur-secrets.groupA": `- alias: path/to/secret\n`,
	}
	annotationsFilePath := filepath.Join(tmpDir, "annotations")
	secretsBasePath := filepath.Join(tmpDir, "secrets")
	templatesBasePath := filepath.Join(tmpDir, "templates")

	TestCases := []struct {
		description        string
		environment        map[string]string
		annotations        map[string]string
		retrieverFactory   mockRetrieverFactory
		providerFactory    mockProviderFactory
		authenticatorError error
		assertions         func(*testing.T, int, string)
	}{
		{
			description: "happy path",
			environment: env,
			annotations: annots,
			retrieverFactory: mockRetrieverFactory{
				retriever: mockRetriever{
					data: map[string][]byte{
						"path/to/secret": []byte("secret value"),
					},
					err: nil,
				}.Retrieve,
			},
			providerFactory: mockProviderFactory{
				providerFunc: func(context.Context) (bool, error) {
					return true, nil
				},
				errs: []error{},
			},
			assertions: func(t *testing.T, code int, logs string) {
				assert.Equal(t, 0, code)
			},
		},
		{
			description: "bad provider factory",
			environment: env,
			annotations: annots,
			retrieverFactory: mockRetrieverFactory{
				retriever: mockRetriever{
					data: map[string][]byte{
						"path/to/secret": []byte("secret value"),
					},
					err: nil,
				}.Retrieve,
			},
			providerFactory: mockProviderFactory{
				providerFunc: func(context.Context) (bool, error) {
					return true, nil
				},
				errs: []error{errors.New("provider factory failure")},
			},
			assertions: func(t *testing.T, code int, logs string) {
				assert.Equal(t, 1, code)
				assert.Contains(t, logs, "CSPFK053E")
				assert.Contains(t, logs, "provider factory failure")
			},
		},
		{
			description: "bad retriever factory",
			environment: env,
			annotations: annots,
			retrieverFactory: mockRetrieverFactory{
				retriever: mockRetriever{
					data: nil,
					err:  nil,
				}.Retrieve,
				err: errors.New("retriever factory failure"),
			},
			providerFactory: mockProviderFactory{
				providerFunc: func(context.Context) (bool, error) {
					return true, nil
				},
				errs: []error{},
			},
			assertions: func(t *testing.T, code int, logs string) {
				assert.Equal(t, 1, code)
				assert.Contains(t, logs, "retriever factory failure")
			},
		},
		{
			description: "annotation validation failure",
			environment: env,
			annotations: annots.Copy().Edit("conjur.org/retry-interval-sec", "not-an-integer"),
			retrieverFactory: mockRetrieverFactory{
				retriever: mockRetriever{
					data: nil,
					err:  nil,
				}.Retrieve,
				err: nil,
			},
			providerFactory: mockProviderFactory{
				providerFunc: func(context.Context) (bool, error) {
					return true, nil
				},
				errs: []error{},
			},
			assertions: func(t *testing.T, code int, logs string) {
				assert.Equal(t, 1, code)
				assert.Contains(t, logs, "CSPFK049E")
			},
		},
		{
			description: "authenticator factory failure",
			environment: env,
			annotations: annots,
			retrieverFactory: mockRetrieverFactory{
				retriever: mockRetriever{
					data: nil,
					err:  nil,
				}.Retrieve,
				err: nil,
			},
			providerFactory: mockProviderFactory{
				providerFunc: func(context.Context) (bool, error) {
					return true, nil
				},
				errs: []error{},
			},
			authenticatorError: errors.New("authenticator factory failure"),
			assertions: func(t *testing.T, code int, logs string) {
				assert.Equal(t, 1, code)
				assert.Contains(t, logs, "authenticator factory failure")
			},
		},
		{
			description: "secrets provider setting validation failure",
			environment: env,
			annotations: annots.Copy().Delete("conjur.org/secrets-destination"),
			retrieverFactory: mockRetrieverFactory{
				retriever: mockRetriever{
					data: nil,
					err:  nil,
				}.Retrieve,
				err: nil,
			},
			providerFactory: mockProviderFactory{
				providerFunc: func(context.Context) (bool, error) {
					return true, nil
				},
				errs: []error{},
			},
			assertions: func(t *testing.T, code int, logs string) {
				assert.Equal(t, 1, code)
				assert.Contains(t, logs, "CSPFK015E")
			},
		},
		{
			description: "standalone mode fails when HTTP server can't be created",
			environment: editableMap(env).Copy().Edit("SERVER_ADDRESS", "invalid-address"),
			annotations: editableMap{
				"conjur.org/authn-identity":      "host/alice",
				"conjur.org/container-mode":      "standalone",
				"conjur.org/secrets-destination": "k8s_secrets",
			},
			retrieverFactory: mockRetrieverFactory{
				retriever: mockRetriever{}.Retrieve,
			},
			providerFactory: mockProviderFactory{
				providerFunc: func(context.Context) (bool, error) {
					return true, nil
				},
			},
			assertions: func(t *testing.T, code int, logs string) {
				assert.Equal(t, 1, code)
				assert.Contains(t, logs, "CSPFK094E")
			},
		},
	}

	for _, tc := range TestCases {
		t.Run(tc.description, func(t *testing.T) {
			// Capture error logs
			buf := &bytes.Buffer{}
			log.ErrorLogger.SetOutput(buf)
			// Burn info logs
			log.InfoLogger.SetOutput(&bytes.Buffer{})
			// Setup envvars
			for k, v := range tc.environment {
				os.Setenv(k, v)
			}
			// Setup annotation file
			annotationFileContent := ""
			for k, v := range tc.annotations {
				annotationFileContent = fmt.Sprintf("%s%s=\"%s\"\n", annotationFileContent, k, v)
			}
			err := os.WriteFile(annotationsFilePath, []byte(annotationFileContent), 0666)
			assert.Nil(t, err)

			retrieverFactory := conjur.RetrieverFactory(func(_ conjur.ConjurAuthenticator) (conjur.RetrieveSecretsFunc, error) {
				if tc.retrieverFactory.err != nil {
					return nil, tc.retrieverFactory.err
				}
				return tc.retrieverFactory.retriever, nil
			})
			fakeAuthFactory := func(_ conjur.EnvFunc) (conjur.ConjurAuthenticator, error) {
				if tc.authenticatorError != nil {
					return nil, tc.authenticatorError
				}
				return &fakeAuth{token: []byte("test-token"), err: nil}, nil
			}

			exitCode := startSecretsProviderWithDeps(
				annotationsFilePath,
				secretsBasePath,
				templatesBasePath,
				retrieverFactory,
				fakeAuthFactory,
				tc.providerFactory.GetProvider,
				mockStatusUpdater{},
			)

			tc.assertions(t, exitCode, buf.String())

			// Restore logs
			log.ErrorLogger.SetOutput(os.Stderr)
			// Teardown envvars
			for k := range tc.environment {
				os.Setenv(k, "")
			}
		})
	}
}

func TestCustomEnv(t *testing.T) {
	testCases := []struct {
		description   string
		annotations   map[string]string
		environment   map[string]string
		key           string
		expectedValue string
		expectedInLog string
	}{
		{
			description: "returns value from annotation when available",
			annotations: map[string]string{
				"conjur.org/authn-identity": "host/my-app",
			},
			environment: map[string]string{
				"CONJUR_AUTHN_LOGIN": "host/from-env",
			},
			key:           "CONJUR_AUTHN_LOGIN",
			expectedValue: "host/my-app",
			expectedInLog: "annotation conjur.org/authn-identity",
		},
		{
			description: "returns value from environment when annotation not set",
			annotations: map[string]string{},
			environment: map[string]string{
				"CONJUR_AUTHN_LOGIN": "host/from-env",
			},
			key:           "CONJUR_AUTHN_LOGIN",
			expectedValue: "host/from-env",
			expectedInLog: "environment",
		},
		{
			description:   "returns default for CONTAINER_MODE when neither annotation nor env set",
			annotations:   map[string]string{},
			environment:   map[string]string{},
			key:           "CONTAINER_MODE",
			expectedValue: "init",
			expectedInLog: "default",
		},
		{
			description: "returns environment value for non-mapped keys",
			annotations: map[string]string{},
			environment: map[string]string{
				"SOME_OTHER_VAR": "some-value",
			},
			key:           "SOME_OTHER_VAR",
			expectedValue: "some-value",
			expectedInLog: "",
		},
		{
			description:   "returns empty string for unmapped and unset keys",
			annotations:   map[string]string{},
			environment:   map[string]string{},
			key:           "NONEXISTENT_VAR",
			expectedValue: "",
			expectedInLog: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			// Capture info logs
			buf := &bytes.Buffer{}
			log.InfoLogger.SetOutput(buf)

			defer log.InfoLogger.SetOutput(os.Stdout)

			// Setup environment variables
			for k, v := range tc.environment {
				t.Setenv(k, v)
			}

			result := newCustomEnv(tc.annotations)(tc.key)

			// Assertions
			assert.Equal(t, tc.expectedValue, result)
			if tc.expectedInLog != "" {
				assert.Contains(t, buf.String(), tc.expectedInLog)
			}
		})
	}
}

// TestCancelOnSignal verifies that SIGTERM cancels the context used to run
// sidecar and standalone modes. The signal handler also keeps a sidecar with
// no refresh configured from tripping Go's deadlock detector while it waits.
func TestCancelOnSignal(t *testing.T) {
	ctx, stop := cancelOnSignal(t.Context())
	defer stop()

	select {
	case <-ctx.Done():
		t.Fatal("context cancelled before any signal was sent")
	case <-time.After(50 * time.Millisecond):
	}

	proc, err := os.FindProcess(os.Getpid())
	assert.NoError(t, err)
	assert.NoError(t, proc.Signal(syscall.SIGTERM))

	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("context was not cancelled after SIGTERM")
	}
}

func TestReadAnnotations(t *testing.T) {
	tmpDir := t.TempDir()

	t.Run("missing file returns no annotations and no error", func(t *testing.T) {
		podAnnotations, err := readAnnotations(filepath.Join(tmpDir, "missing"))
		assert.NoError(t, err)
		assert.Nil(t, podAnnotations)
	})

	t.Run("valid file is parsed", func(t *testing.T) {
		path := filepath.Join(tmpDir, "valid")
		assert.NoError(t, os.WriteFile(path, []byte(`conjur.org/container-mode="sidecar"`+"\n"), 0666))

		podAnnotations, err := readAnnotations(path)
		assert.NoError(t, err)
		assert.Equal(t, map[string]string{"conjur.org/container-mode": "sidecar"}, podAnnotations)
	})

	t.Run("malformed file returns an error", func(t *testing.T) {
		path := filepath.Join(tmpDir, "malformed")
		assert.NoError(t, os.WriteFile(path, []byte("not an annotation\n"), 0666))

		_, err := readAnnotations(path)
		assert.Error(t, err)
	})
}

func TestStallTimeout(t *testing.T) {
	testCases := []struct {
		description string
		setting     string
		expected    time.Duration
	}{
		{"unset", "", secrets.DefaultStallTimeout},
		{"invalid", "soon", secrets.DefaultStallTimeout},
		{"negative", "-30", secrets.DefaultStallTimeout},
		{"default HTTP timeout in seconds", "60", secrets.DefaultStallTimeout},
		{"high HTTP timeout in seconds", "600", 100 * time.Minute},
		{"high HTTP timeout as a duration", "2m", 20 * time.Minute},
		{"absurd HTTP timeout in seconds", "9999999999999", 240 * time.Hour},
		{"absurd HTTP timeout as a duration", "2000000h", 240 * time.Hour},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			assert.Equal(t, tc.expected, stallTimeout(tc.setting))
		})
	}
}
