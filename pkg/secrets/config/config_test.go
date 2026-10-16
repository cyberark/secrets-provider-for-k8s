package config

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/cyberark/secrets-provider-for-k8s/pkg/log/messages"
)

type errorAssertFunc func(*testing.T, []error, []error)

func assertEmptyErrorList() errorAssertFunc {
	return func(t *testing.T, errorList []error, infoList []error) {
		assert.Empty(t, errorList)
	}
}

func assertInfoInList(err error) errorAssertFunc {
	return func(t *testing.T, errorList []error, infoList []error) {
		assert.Contains(t, infoList, err)
	}
}

func assertErrorInList(err error) errorAssertFunc {
	return func(t *testing.T, errorList []error, infoList []error) {
		assert.Contains(t, errorList, err)
	}
}

func assertGoodMap(expected map[string]string) func(*testing.T, map[string]string) {
	return func(t *testing.T, result map[string]string) {
		assert.Equal(t, expected, result)
	}
}

func assertGoodConfig(expected *Config) func(*testing.T, *Config) {
	return func(t *testing.T, result *Config) {
		assert.Equal(t, expected, result)
	}
}

type validateAnnotationsTestCase struct {
	description string
	annotations map[string]string
	assert      errorAssertFunc
}

var validateAnnotationsTestCases = []validateAnnotationsTestCase{
	{
		description: "given properly formatted annotations, no error or info logs are returned",
		annotations: map[string]string{
			AuthnIdentityKey:                           "host/conjur/authn-k8s/cluster/apps/inventory-api",
			"conjur.org/container-mode":                "init",
			"conjur.org/secret-destination":            "file",
			k8sSecretsKey:                              "- secret-1\n- secret-2\n- secret-3\n",
			retryCountLimitKey:                         "12",
			retryIntervalSecKey:                        "2",
			"conjur.org/secrets-refresh-interval":      "5s",
			"conjur.org/conjur-secrets.this-group":     "- test/url\n- test-password: test/password\n- test-username: test/username\n",
			"conjur.org/secret-file-path.this-group":   "this-relative-path",
			"conjur.org/secret-file-format.this-group": "yaml",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if an annotation does not have the 'conjur.org/' prefix, it is ignored",
		annotations: map[string]string{
			"no-prefix": "some-value",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if an annotation has the 'conjur.org/' prefix, but is not a supported annotation, an info-level error is returned",
		annotations: map[string]string{
			"conjur.org/valid-but-unrecognized": "def",
		},
		assert: assertInfoInList(fmt.Errorf(messages.CSPFK011I, "conjur.org/valid-but-unrecognized")),
	},
	{
		description: "if an annotation is configured with an invalid value, an error is returned",
		annotations: map[string]string{
			SecretsDestinationKey: "invalid",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK043E, SecretsDestinationKey, "invalid", []string{"file", "k8s_secrets"})),
	},
	{
		description: "when an annotation expects an integer but is given a non-integer value, an error is returned",
		annotations: map[string]string{
			retryCountLimitKey: "seven",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK042E, retryCountLimitKey, "seven", "Integer")),
	},
	{
		description: "when an annotation expects a bool but is given a non-bool value, an error is returned",
		annotations: map[string]string{
			RemoveDeletedSecretsKey: "10",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK042E, RemoveDeletedSecretsKey, "10", "Boolean")),
	},
	{
		description: "when an annotation expects a boolean but is given a non-boolean value, an error is returned",
		annotations: map[string]string{
			debugLoggingKey: "not-a-boolean",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK042E, debugLoggingKey, "not-a-boolean", "Boolean")),
	},
}

type gatherSecretsProviderSettingsTestCase struct {
	description string
	annotations map[string]string
	env         map[string]string
	assert      func(t *testing.T, result map[string]string)
}

var gatherSecretsProviderSettingsTestCases = []gatherSecretsProviderSettingsTestCase{
	{
		description: "the resulting map will those annotations and envvars pertaining to Secrets Provider config",
		annotations: map[string]string{
			SecretsDestinationKey:       "file",
			"conjur.org/container-mode": "init",
		},
		env: map[string]string{
			"SECRETS_DESTINATION": "file",
			"RETRY_COUNT_LIMIT":   "5",
			"UNRELATED_ENVVAR":    "UNRELATED",
		},
		assert: assertGoodMap(map[string]string{
			SecretsDestinationKey:       "file",
			"conjur.org/container-mode": "init",
			"SECRETS_DESTINATION":       "file",
			"RETRY_COUNT_LIMIT":         "5",
		}),
	},
	{
		description: "given an empty annotations map, the returned map should contain the environment",
		annotations: map[string]string{},
		env: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "file",
			"K8S_SECRETS":         "secret-1,secret-2,secret-3",
			"RETRY_COUNT_LIMIT":   "5",
			"RETRY_INTERVAL_SEC":  "12",
		},
		assert: assertGoodMap(map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "file",
			"K8S_SECRETS":         "secret-1,secret-2,secret-3",
			"RETRY_COUNT_LIMIT":   "5",
			"RETRY_INTERVAL_SEC":  "12",
		}),
	},
	{
		description: "given an empty environment, the returned map should contain the annotations",
		annotations: map[string]string{
			SecretsDestinationKey:       "file",
			"conjur.org/container-mode": "init",
		},
		env: map[string]string{},
		assert: assertGoodMap(map[string]string{
			SecretsDestinationKey:       "file",
			"conjur.org/container-mode": "init",
		}),
	},
	{
		description: "annotations and envvars not related to Secrets Provider config are omitted",
		annotations: map[string]string{
			SecretsDestinationKey:        "file",
			"conjur.org/container-mode":  "init",
			"conjur.org/unrelated-annot": "unrelated-value",
		},
		env: map[string]string{
			"MY_POD_NAMESPACE":  "test-namespace",
			"RETRY_COUNT_LIMIT": "5",
			"UNRELATED_ENVVAR":  "unrelated-value",
		},
		assert: assertGoodMap(map[string]string{
			SecretsDestinationKey:       "file",
			"conjur.org/container-mode": "init",
			"MY_POD_NAMESPACE":          "test-namespace",
			"RETRY_COUNT_LIMIT":         "5",
		}),
	},
	{
		description: "namespace allowlist annotation and env var are gathered for standalone mode",
		annotations: map[string]string{
			SecretsDestinationKey: "file",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,ns2",
		},
		env: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"NAMESPACE_ALLOWLIST": "ns1,ns2",
		},
		assert: assertGoodMap(map[string]string{
			SecretsDestinationKey: "file",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,ns2",
			"MY_POD_NAMESPACE":    "test-namespace",
			"NAMESPACE_ALLOWLIST": "ns1,ns2",
		}),
	},
}

type validateSecretsProviderSettingsTestCase struct {
	description  string
	envAndAnnots map[string]string
	assert       func(t *testing.T, errorResults []error, infoResults []error)
}

var validateSecretsProviderSettingsTestCases = []validateSecretsProviderSettingsTestCase{
	{
		description: "given a valid configuration of annotations, no errors are returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":                    "test-namespace",
			SecretsDestinationKey:                 "file",
			retryCountLimitKey:                    "10",
			retryIntervalSecKey:                   "20",
			k8sSecretsKey:                         "- secret-1\n- secret-2\n- secret-3\n",
			RemoveDeletedSecretsKey:               "true",
			"conjur.org/container-mode":           "sidecar",
			"conjur.org/secrets-refresh-interval": "5m",
			"conjur.org/secrets-refresh-enabled":  "true",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "given a valid configuration of envVars, no errors are returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			"SECRETS_DESTINATION":    "k8s_secrets",
			"RETRY_COUNT_LIMIT":      "10",
			"RETRY_INTERVAL_SEC":     "20",
			"K8S_SECRETS":            "secret-1,secret-2,secret-3",
			"REMOVE_DELETED_SECRETS": "false",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "mixed-source config",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			"RETRY_COUNT_LIMIT":   "10",
			retryIntervalSecKey:   "20",
			"K8S_SECRETS":         "secret-1,secret-2,secret-3",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if StoreType is configured with both its annotation and envVar, an info-level error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "k8s_secrets",
			SecretsDestinationKey: "file",
		},
		assert: assertInfoInList(fmt.Errorf(messages.CSPFK012I, "StoreType", "SECRETS_DESTINATION", SecretsDestinationKey)),
	},
	{
		description: "if RequiredK8sSecrets is configured with both its annotation and envVar, an info-level error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			k8sSecretsKey:         "- secret-1\n- secret-2\n",
			"K8S_SECRETS":         "another-secret-1,another-secret-2",
		},
		assert: assertInfoInList(fmt.Errorf(messages.CSPFK012I, "RequiredK8sSecrets", "K8S_SECRETS", k8sSecretsKey)),
	},
	{
		description: "if RetryCountLimit is configured with both its annotation and envVar, an info-level error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "file",
			retryCountLimitKey:    "10",
			"RETRY_COUNT_LIMIT":   "12",
		},
		assert: assertInfoInList(fmt.Errorf(messages.CSPFK012I, "RetryCountLimit", "RETRY_COUNT_LIMIT", retryCountLimitKey)),
	},
	{
		description: "if RetryIntervalSec is configured with both its annotation and envVar, an info-level error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "file",
			retryIntervalSecKey:   "2",
			"RETRY_INTERVAL_SEC":  "7",
		},
		assert: assertInfoInList(fmt.Errorf(messages.CSPFK012I, "RetryIntervalSec", "RETRY_INTERVAL_SEC", retryIntervalSecKey)),
	},
	{
		description:  "if MY_POD_NAMESPACE envVar is not set, an error is returned",
		envAndAnnots: map[string]string{},
		assert:       assertErrorInList(fmt.Errorf(messages.CSPFK004E, "MY_POD_NAMESPACE")),
	},
	{
		description: "if storeType is not provided by either annotation or envVar, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE": "test-namespace",
		},
		assert: assertErrorInList(errors.New(messages.CSPFK046E)),
	},
	{
		description: "if envVars are used to configure Push-to-File mode, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "file",
		},
		assert: assertErrorInList(errors.New(messages.CSPFK047E)),
	},
	{
		description: "if 'conjur.org/secrets-destination' is provided and malformed, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "invalid",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK043E, SecretsDestinationKey, "invalid", []string{File, K8s})),
	},
	{
		description: "if RequiredK8sSecrets is not configured in K8s Secrets mode, an info-level message is returned (indicating label-based mode)",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
		},
		assert: assertInfoInList(fmt.Errorf(messages.CSPFK024I)),
	},
	{
		description: "if RequiredK8sSecrets is set to a null string in K8s Secrets mode, an info-level message is returned (indicating label-based mode)",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "k8s_secrets",
			"K8S_SECRETS":         "",
		},
		assert: assertInfoInList(fmt.Errorf(messages.CSPFK024I)),
	},
	{
		description: "if envVar 'SECRETS_DESTINATION' is malformed in the absence of annotation 'conjur.org/secrets-destination', an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "invalid",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK005E, "SECRETS_DESTINATION")),
	},
	{
		description: "if refresh interval is malformed, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshIntervalKey: "5",
			ContainerModeKey:          "sidecar",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK050E, "5", "time: missing unit in duration \"5\"")),
	},
	{
		description: "if refresh interval is malformed with enable set to true, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshEnabledKey:  "true",
			SecretsRefreshIntervalKey: "5",
			ContainerModeKey:          "sidecar",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK050E, "5", "time: missing unit in duration \"5\"")),
	},
	{
		description: "if refresh enable is true and interval not set in sidecar mode, no errors are returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			SecretsDestinationKey:    "file",
			SecretsRefreshEnabledKey: "true",
			ContainerModeKey:         "sidecar",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if refresh enable is true and interval not set in standalone mode, no errors are returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			SecretsDestinationKey:    "k8s_secrets",
			SecretsRefreshEnabledKey: "true",
			ContainerModeKey:         "standalone",
			NamespaceAllowlistKey:    "ns1,ns2",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if refresh enable is true container mode set with env, no errors are returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			SecretsDestinationKey:    "file",
			SecretsRefreshEnabledKey: "true",
			"CONTAINER_MODE":         "sidecar",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if refresh enable is false and interval not set in sidecar mode, no errors are returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			SecretsDestinationKey:    "file",
			SecretsRefreshEnabledKey: "false",
			ContainerModeKey:         "sidecar",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if refresh enable is false and interval not set in standalone mode, no errors are returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			SecretsDestinationKey:    "k8s_secrets",
			SecretsRefreshEnabledKey: "false",
			ContainerModeKey:         "standalone",
			NamespaceAllowlistKey:    "ns1,ns2",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "if refresh interval is zero, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshIntervalKey: "0",
			ContainerModeKey:          "sidecar",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK050E, "0", "Secrets refresh interval must be at least one second")),
	},
	{
		description: "if refresh interval is too small, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshIntervalKey: "500ms",
			ContainerModeKey:          "sidecar",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK050E, "500ms", "Secrets refresh interval must be at least one second")),
	},
	{
		description: "if refresh interval is negative, an error is returned",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshIntervalKey: "-5s",
			ContainerModeKey:          "sidecar",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK050E, "-5s", "Secrets refresh interval must be at least one second")),
	},
	{
		description: "if refresh interval is set and enable is false",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshIntervalKey: "5s",
			SecretsRefreshEnabledKey:  "false",
			ContainerModeKey:          "sidecar",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK050E, "5s", "Secrets refresh interval set to value while enable is false")),
	},
	{
		description: "if refresh interval is set and container mode is init",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshIntervalKey: "5s",
			ContainerModeKey:          "init",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK051E, "Secrets refresh is enabled while container mode is set to", "init")),
	},
	{
		description: "if refresh interval is set and container mode set with env",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":        "test-namespace",
			SecretsRefreshIntervalKey: "5s",
			ContainerModeKey:          "",
			"CONTAINER_MODE":          "sidecar",
			"SECRETS_DESTINATION":     "k8s_secrets",
			"K8S_SECRETS":             "another-secret-1,another-secret-2",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "standalone mode with namespace allowlist via annotation is valid",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,ns2,ns3",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "standalone mode with namespace allowlist via env var is valid",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			"CONTAINER_MODE":      "standalone",
			"NAMESPACE_ALLOWLIST": "ns1,ns2",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "standalone mode without namespace allowlist is valid (uses pod namespace)",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			ContainerModeKey:      "standalone",
		},
		assert: assertEmptyErrorList(),
	},
	{
		description: "standalone mode with invalid namespace in allowlist returns error",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,invalid_ns,ns2",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK095E, "invalid_ns")),
	},
	{
		description: "standalone mode with file store type returns error",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "file",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,ns2",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK093E, "File store type")),
	},
	{
		description: "standalone mode with K8s secrets annotation returns error",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,ns2",
			k8sSecretsKey:         "- secret-1\n- secret-2\n",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK093E, "Required K8s secrets")),
	},
	{
		description: "standalone mode with K8S_SECRETS env var returns error",
		envAndAnnots: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,ns2",
			"K8S_SECRETS":         "secret-1,secret-2",
		},
		assert: assertErrorInList(fmt.Errorf(messages.CSPFK093E, "Required K8s secrets")),
	},
}

type newConfigTestCase struct {
	description string
	settings    map[string]string
	assert      func(t *testing.T, config *Config)
}

var newConfigTestCases = []newConfigTestCase{
	{
		description: "a valid map of annotation-based Secrets Provider settings returns a valid Config",
		settings: map[string]string{
			"MY_POD_NAMESPACE":      "test-namespace",
			SecretsDestinationKey:   "k8s_secrets",
			k8sSecretsKey:           "- secret-1\n- secret-2\n- secret-3\n",
			retryCountLimitKey:      "10",
			retryIntervalSecKey:     "20",
			RemoveDeletedSecretsKey: "false",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "k8s_secrets",
			RequiredK8sSecrets: []string{"secret-1", "secret-2", "secret-3"},
			RetryCountLimit:    10,
			RetryIntervalSec:   20,
			SanitizeEnabled:    false,
		}),
	},
	{
		description: "a valid map of envVar-based Secrets Provider settings returns a valid Config",
		settings: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			"SECRETS_DESTINATION":    "k8s_secrets",
			"K8S_SECRETS":            "secret-1,secret-2, secret-3",
			"RETRY_COUNT_LIMIT":      "10",
			"RETRY_INTERVAL_SEC":     "20",
			"REMOVE_DELETED_SECRETS": "false",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "k8s_secrets",
			RequiredK8sSecrets: []string{"secret-1", "secret-2", "secret-3"},
			RetryCountLimit:    10,
			RetryIntervalSec:   20,
			SanitizeEnabled:    false,
		}),
	},
	{
		description: "RetryCountLimit can be set to -1 (retry indefinitely)",
		settings: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			"SECRETS_DESTINATION":    "k8s_secrets",
			"K8S_SECRETS":            "secret-1",
			"RETRY_COUNT_LIMIT":      "-1",
			"RETRY_INTERVAL_SEC":     "1",
			"REMOVE_DELETED_SECRETS": "false",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "k8s_secrets",
			RequiredK8sSecrets: []string{"secret-1"},
			RetryCountLimit:    -1,
			RetryIntervalSec:   1,
			SanitizeEnabled:    false,
		}),
	},
	{
		description: "settings configured with both annotations and envVars defer to the annotation value",
		settings: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			"SECRETS_DESTINATION":    "k8s_secrets",
			SecretsDestinationKey:    "file",
			"K8S_SECRETS":            "secret-1,secret-2,secret-3",
			RemoveDeletedSecretsKey:  "false",
			"REMOVE_DELETED_SECRETS": "true",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "file",
			RequiredK8sSecrets: []string{},
			RetryCountLimit:    DefaultRetryCountLimit,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    false,
		}),
	},
	{
		description: "mixed-source config",
		settings: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			SecretsDestinationKey:    "k8s_secrets",
			"RETRY_COUNT_LIMIT":      "10",
			retryIntervalSecKey:      "20",
			"K8S_SECRETS":            "secret-1,secret-2,secret-3",
			RemoveDeletedSecretsKey:  "true",
			"REMOVE_DELETED_SECRETS": "false",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "k8s_secrets",
			RequiredK8sSecrets: []string{"secret-1", "secret-2", "secret-3"},
			RetryCountLimit:    10,
			RetryIntervalSec:   20,
			SanitizeEnabled:    true,
		}),
	},
	{
		description: "a valid map of annotation-based settings with refresh enabled returns a valid Config",
		settings: map[string]string{
			"MY_POD_NAMESPACE":       "test-namespace",
			SecretsDestinationKey:    "file",
			SecretsRefreshEnabledKey: "true",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:           "test-namespace",
			StoreType:              "file",
			RequiredK8sSecrets:     []string{},
			RetryCountLimit:        5,
			RetryIntervalSec:       1,
			SecretsRefreshInterval: DefaultRefreshInterval,
			SanitizeEnabled:        DefaultSanitizeEnabled,
		}),
	},
	{
		description: "annotation-based k8s secrets with blank lines filters out empty strings",
		settings: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "k8s_secrets",
			k8sSecretsKey:         "- secret-1\n- \n- secret-2\n- secret-3\n",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "k8s_secrets",
			RequiredK8sSecrets: []string{"secret-1", "secret-2", "secret-3"},
			RetryCountLimit:    DefaultRetryCountLimit,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    DefaultSanitizeEnabled,
		}),
	},
	{
		description: "envVar-based k8s secrets with trailing commas filters out empty strings",
		settings: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "k8s_secrets",
			"K8S_SECRETS":         "secret-1,secret-2,secret-3,",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "k8s_secrets",
			RequiredK8sSecrets: []string{"secret-1", "secret-2", "secret-3"},
			RetryCountLimit:    DefaultRetryCountLimit,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    DefaultSanitizeEnabled,
		}),
	},
	{
		description: "envVar-based k8s secrets with multiple consecutive commas filters out empty strings",
		settings: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			"SECRETS_DESTINATION": "k8s_secrets",
			"K8S_SECRETS":         "secret-1,,secret-2,secret-3",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "k8s_secrets",
			RequiredK8sSecrets: []string{"secret-1", "secret-2", "secret-3"},
			RetryCountLimit:    DefaultRetryCountLimit,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    DefaultSanitizeEnabled,
		}),
	},
	{
		description: "standalone mode config with namespace allowlist from annotation uses unlimited retries by default",
		settings: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "file",
			ContainerModeKey:      "standalone",
			NamespaceAllowlistKey: "ns1,ns2,ns3",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "file",
			RequiredK8sSecrets: []string{},
			RetryCountLimit:    DefaultRetryCountLimitStandalone,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    DefaultSanitizeEnabled,
			ContainerMode:      "standalone",
			NamespaceAllowlist: "ns1,ns2,ns3",
		}),
	},
	{
		description: "standalone mode config with namespace allowlist from env var uses unlimited retries by default",
		settings: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "file",
			"CONTAINER_MODE":      "standalone",
			"NAMESPACE_ALLOWLIST": "default,prod",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "file",
			RequiredK8sSecrets: []string{},
			RetryCountLimit:    DefaultRetryCountLimitStandalone,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    DefaultSanitizeEnabled,
			ContainerMode:      "standalone",
			NamespaceAllowlist: "default,prod",
		}),
	},
	{
		description: "standalone mode with explicit retry count uses configured value",
		settings: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "file",
			ContainerModeKey:      "standalone",
			retryCountLimitKey:    "10",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "file",
			RequiredK8sSecrets: []string{},
			RetryCountLimit:    10,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    DefaultSanitizeEnabled,
			ContainerMode:      "standalone",
		}),
	},
	{
		description: "init mode without retry config uses default retry limit of 5",
		settings: map[string]string{
			"MY_POD_NAMESPACE":    "test-namespace",
			SecretsDestinationKey: "file",
			ContainerModeKey:      "init",
		},
		assert: assertGoodConfig(&Config{
			PodNamespace:       "test-namespace",
			StoreType:          "file",
			RequiredK8sSecrets: []string{},
			RetryCountLimit:    DefaultRetryCountLimit,
			RetryIntervalSec:   DefaultRetryIntervalSec,
			SanitizeEnabled:    DefaultSanitizeEnabled,
			ContainerMode:      "init",
		}),
	},
}

func TestValidateAnnotations(t *testing.T) {
	for _, tc := range validateAnnotationsTestCases {
		t.Run(tc.description, func(t *testing.T) {
			errorLogs, infoLogs := ValidateAnnotations(tc.annotations)
			tc.assert(t, errorLogs, infoLogs)
		})
	}
}

func TestGatherSecretsProviderSettings(t *testing.T) {
	for _, tc := range gatherSecretsProviderSettingsTestCases {
		t.Run(tc.description, func(t *testing.T) {
			for envVar, value := range tc.env {
				t.Setenv(envVar, value)
			}

			settingsMap := GatherSecretsProviderSettings(tc.annotations)
			tc.assert(t, settingsMap)
		})
	}
}

func TestValidateSecretsProviderSettings(t *testing.T) {
	for _, tc := range validateSecretsProviderSettingsTestCases {
		t.Run(tc.description, func(t *testing.T) {
			errorList, infoList := ValidateSecretsProviderSettings(tc.envAndAnnots)
			tc.assert(t, errorList, infoList)
		})
	}
}

func TestNewConfig(t *testing.T) {
	for _, tc := range newConfigTestCases {
		t.Run(tc.description, func(t *testing.T) {
			config := NewConfig(tc.settings)
			tc.assert(t, config)
		})
	}
}

func TestParseNamespaceAllowlist(t *testing.T) {
	tests := []struct {
		name        string
		allowlist   string
		expected    []string // expected namespace keys in the set
		expectError bool
	}{
		{"empty string", "", nil, false},
		{"whitespace only", "   ", nil, false},
		{"wildcard", "*", []string{"*"}, false},
		{"multiple wildcards", "*,*", nil, true},
		{"wildcard and namespace", "*,default", nil, true},
		{"single namespace", "default", []string{"default"}, false},
		{"comma-separated", "ns1,ns2,ns3", []string{"ns1", "ns2", "ns3"}, false},
		{"with spaces", " ns1 , ns2 ", []string{"ns1", "ns2"}, false},
		{"empty parts filtered", "ns1,,ns2,", []string{"ns1", "ns2"}, false},
		{"duplicates removed", "ns1,ns2,ns1,ns3,ns1", []string{"ns1", "ns2", "ns3"}, false},
		{"invalid: uppercase", "InvalidNS", nil, true},
		{"invalid: underscore", "invalid_ns", nil, true},
		{"invalid: contains dot", "foo.bar", nil, true},
		{"invalid: starts with hyphen", "-invalid", nil, true},
		{"invalid: ends with hyphen", "invalid-", nil, true},
		{"invalid: empty segment", "ns1,,ns2", []string{"ns1", "ns2"}, false},
		{"invalid: too long", strings.Repeat("a", 254), nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ParseNamespaceAllowlist(tt.allowlist)
			if tt.expectError {
				assert.Error(t, err)
				assert.Nil(t, result)
			} else {
				assert.NoError(t, err)
				if tt.expected == nil {
					assert.Nil(t, result)
				} else {
					assert.Len(t, result, len(tt.expected))
					for _, ns := range tt.expected {
						_, ok := result[ns]
						assert.True(t, ok, "expected namespace %q in result", ns)
					}
				}
			}
		})
	}
}

func TestIsSystemNamespace(t *testing.T) {
	// Kubernetes core (all platforms)
	assert.True(t, IsSystemNamespace("kube-system"))
	assert.True(t, IsSystemNamespace("kube-public"))
	assert.True(t, IsSystemNamespace("kube-node-lease"))
	assert.True(t, IsSystemNamespace("kube-something-future"))

	// Red Hat OpenShift
	assert.True(t, IsSystemNamespace("openshift"))
	assert.True(t, IsSystemNamespace("openshift-apiserver"))
	assert.True(t, IsSystemNamespace("openshift-monitoring"))

	// IBM Cloud
	assert.True(t, IsSystemNamespace("ibm-common-services"))

	// VMware Tanzu / Broadcom (PKS)
	assert.True(t, IsSystemNamespace("pks-infrastructure"))

	// Azure AKS
	assert.True(t, IsSystemNamespace("aks-istio-system"))
	assert.True(t, IsSystemNamespace("amazon-cloud"))
	assert.True(t, IsSystemNamespace("aws-system"))

	// GKE / cloud platforms
	assert.True(t, IsSystemNamespace("gke-system"))

	// Rancher RKE
	assert.True(t, IsSystemNamespace("cattle-system"))
	assert.True(t, IsSystemNamespace("fleet-workspace"))

	// Flux CD
	assert.True(t, IsSystemNamespace("flux-system"))

	// Cert Manager
	assert.True(t, IsSystemNamespace("cert-manager"))

	// Istio
	assert.True(t, IsSystemNamespace("istio-system"))

	// Linkerd
	assert.True(t, IsSystemNamespace("linkerd"))

	// User namespaces
	assert.False(t, IsSystemNamespace("default"))
	assert.False(t, IsSystemNamespace("my-app"))
	assert.False(t, IsSystemNamespace("production"))
}

func TestResolveContainerMode(t *testing.T) {
	testCases := []struct {
		description string
		settings    map[string]string
		expected    ContainerMode
	}{
		{
			description: "empty when neither annotation nor env set",
			settings:    map[string]string{},
			expected:    "",
		},
		{
			description: "annotation takes precedence over env",
			settings: map[string]string{
				ContainerModeKey: "application",
				"CONTAINER_MODE": "sidecar",
			},
			expected: ContainerModeApplication,
		},
		{
			description: "env used when annotation not set",
			settings: map[string]string{
				"CONTAINER_MODE": "sidecar",
			},
			expected: ContainerModeSidecar,
		},
		{
			description: "env used when annotation is empty",
			settings: map[string]string{
				ContainerModeKey: "",
				"CONTAINER_MODE": "standalone",
			},
			expected: ContainerModeStandalone,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			assert.Equal(t, tc.expected, resolveContainerMode(tc.settings))
		})
	}
}

func TestContainerModeRunsOnce(t *testing.T) {
	testCases := []struct {
		mode     ContainerMode
		expected bool
	}{
		{ContainerModeInit, true},
		{ContainerModeApplication, true},
		{ContainerModeSidecar, false},
		{ContainerModeStandalone, false},
		{"", true},             // unset defaults to init behaviour
		{"invalid-mode", true}, // unrecognized env values behave like init
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("mode %q", tc.mode), func(t *testing.T) {
			assert.Equal(t, tc.expected, tc.mode.RunsOnce())
		})
	}
}

func TestSettingValue(t *testing.T) {
	const annotationKey, envVar = "conjur.org/example", "EXAMPLE"

	assert.Equal(t, "", settingValue(map[string]string{}, annotationKey, envVar))
	assert.Equal(t, "env", settingValue(map[string]string{envVar: "env"}, annotationKey, envVar))
	assert.Equal(t, "annotation", settingValue(map[string]string{annotationKey: "annotation", envVar: "env"}, annotationKey, envVar))
	assert.Equal(t, "env", settingValue(map[string]string{annotationKey: "", envVar: "env"}, annotationKey, envVar))

	assert.False(t, settingInBoth(map[string]string{envVar: "env"}, annotationKey, envVar))
	assert.True(t, settingInBoth(map[string]string{annotationKey: "annotation", envVar: "env"}, annotationKey, envVar))
}
