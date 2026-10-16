package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cyberark/secrets-provider-for-k8s/pkg/log/messages"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Constants for Secrets Provider operation modes,
// and Defaults for some SP settings
const (
	K8s                              = "k8s_secrets"
	File                             = "file"
	ConjurMapKey                     = "conjur-map"
	DefaultRetryCountLimit           = 5
	DefaultRetryCountLimitStandalone = -1 // default to unlimited retries for standalone mode, readiness probe will indicate errors
	DefaultRetryIntervalSec          = 1
	MinRetryCountLimit               = -1
	MinRetryIntervalSec              = 0
	MinRefreshInterval               = time.Second
	DefaultRefreshIntervalStr        = "5m"
	DefaultSanitizeEnabled           = true
)

var DefaultRefreshInterval, _ = time.ParseDuration(DefaultRefreshIntervalStr)

// ContainerMode is how the Secrets Provider container is deployed.
type ContainerMode string

// Supported container modes
const (
	ContainerModeInit        ContainerMode = "init"
	ContainerModeApplication ContainerMode = "application"
	ContainerModeSidecar     ContainerMode = "sidecar"
	ContainerModeStandalone  ContainerMode = "standalone"
)

// RunsOnce reports whether secrets are provided once before exiting, rather
// than kept up to date until the container is stopped. Unset or unrecognized
// modes run once, like init mode.
func (m ContainerMode) RunsOnce() bool {
	return m != ContainerModeSidecar && m != ContainerModeStandalone
}

// resolveContainerMode returns the container mode from the given settings.
// The annotation takes precedence over the CONTAINER_MODE environment variable.
func resolveContainerMode(settings map[string]string) ContainerMode {
	if mode := settings[ContainerModeKey]; mode != "" {
		return ContainerMode(mode)
	}
	return ContainerMode(settings["CONTAINER_MODE"])
}

// Config defines the configuration parameters
// for the authentication requests
type Config struct {
	PodNamespace           string
	RequiredK8sSecrets     []string
	RetryCountLimit        int
	RetryIntervalSec       int
	StoreType              string
	SecretsRefreshInterval time.Duration
	SanitizeEnabled        bool
	ContainerMode          ContainerMode
	NamespaceAllowlist     string
	ServerAddress          string
}

type annotationType int

// Represents each annotation input value type,
// used during input value validation
const (
	TYPESTRING annotationType = iota
	TYPEINT
	TYPEBOOL
)

type annotationRestraints struct {
	allowedType   annotationType
	allowedValues []string
}

const (
	AuthnIdentityKey      = "conjur.org/authn-identity"
	JwtTokenPath          = "conjur.org/jwt-token-path"
	ContainerModeKey      = "conjur.org/container-mode"
	NamespaceAllowlistKey = "conjur.org/namespace-allowlist"
	SecretsDestinationKey = "conjur.org/secrets-destination"
	k8sSecretsKey         = "conjur.org/k8s-secrets"
	retryCountLimitKey    = "conjur.org/retry-count-limit"
	retryIntervalSecKey   = "conjur.org/retry-interval-sec"
	// SecretsRefreshIntervalKey is the Annotation key for setting the interval
	// for retrieving Conjur secrets and updating Kubernetes Secrets or
	// application secret files if necessary.
	SecretsRefreshIntervalKey = "conjur.org/secrets-refresh-interval"
	// SecretsRefreshEnabledKey is the Annotation key for enabling the refresh
	SecretsRefreshEnabledKey = "conjur.org/secrets-refresh-enabled"
	// RemoveDeletedSecretsKey is the annotaion key for enabling removing deleted secrets
	RemoveDeletedSecretsKey = "conjur.org/remove-deleted-secrets-enabled"
	debugLoggingKey         = "conjur.org/debug-logging"
	logLevelKey             = "conjur.org/log-level"
	logTracesKey            = "conjur.org/log-traces"
	jaegerCollectorUrl      = "conjur.org/jaeger-collector-url"
	ManagedByProviderKey    = "conjur.org/managed-by-provider"
	ServerAddressKey        = "conjur.org/server-address"
)

// Define supported annotation keys for Secrets Provider config, as well as value restraints for each
var secretsProviderAnnotations = map[string]annotationRestraints{
	AuthnIdentityKey:          {TYPESTRING, []string{}},
	JwtTokenPath:              {TYPESTRING, []string{}},
	ContainerModeKey:          {TYPESTRING, []string{string(ContainerModeInit), string(ContainerModeApplication), string(ContainerModeSidecar), string(ContainerModeStandalone)}},
	NamespaceAllowlistKey:     {TYPESTRING, []string{}},
	SecretsDestinationKey:     {TYPESTRING, []string{"file", "k8s_secrets"}},
	k8sSecretsKey:             {TYPESTRING, []string{}},
	retryCountLimitKey:        {TYPEINT, []string{}},
	retryIntervalSecKey:       {TYPEINT, []string{}},
	SecretsRefreshIntervalKey: {TYPESTRING, []string{}},
	SecretsRefreshEnabledKey:  {TYPEBOOL, []string{}},
	RemoveDeletedSecretsKey:   {TYPEBOOL, []string{}},
	debugLoggingKey:           {TYPEBOOL, []string{}},
	logLevelKey:               {TYPESTRING, []string{"debug", "info", "warn", "error"}},
	logTracesKey:              {TYPEBOOL, []string{}},
	jaegerCollectorUrl:        {TYPESTRING, []string{}},
	ServerAddressKey:          {TYPESTRING, []string{}},
}

// Define supported annotation key prefixes for Push to File config, as well as value restraints for each.
// In use, Push to File keys include a secret group ("conjur.org/conjur-secrets.{secret-group}").
// The values listed here will confirm hardcoded formatting, dynamic annotation content will
// be validated when used.
var pushToFileAnnotationPrefixes = map[string]annotationRestraints{
	"conjur.org/conjur-secrets.":             {TYPESTRING, []string{}},
	"conjur.org/conjur-secrets-policy-path.": {TYPESTRING, []string{}},
	"conjur.org/secret-file-path.":           {TYPESTRING, []string{}},
	"conjur.org/secret-file-format.":         {TYPESTRING, []string{"yaml", "json", "dotenv", "bash", "properties", "template"}},
	"conjur.org/secret-file-permissions.":    {TYPESTRING, []string{}},
	"conjur.org/secret-file-template.":       {TYPESTRING, []string{}},
}

// Define environment variables used in Secrets Provider config
var validEnvVars = []string{
	"MY_POD_NAMESPACE",
	"SECRETS_DESTINATION",
	"K8S_SECRETS",
	"RETRY_INTERVAL_SEC",
	"RETRY_COUNT_LIMIT",
	"JWT_TOKEN_PATH",
	"REMOVE_DELETED_SECRETS",
	"CONTAINER_MODE",
	"NAMESPACE_ALLOWLIST",
	"SERVER_ADDRESS",
}

// ValidateAnnotations confirms that the provided annotations are properly
// formated, have the proper value type, and if the annotation in question
// had a defined set of accepted values, the provided value is confirmed.
// Function returns a list of Error logs, and a list of Info logs.
func ValidateAnnotations(annotations map[string]string) ([]error, []error) {
	errorList := []error{}
	infoList := []error{}

	for key, value := range annotations {
		if match, foundMap, err := validateAnnotationKey(key); err == nil {
			acceptedValueInfo := foundMap[match]
			err := validateAnnotationValue(key, value, acceptedValueInfo)
			if err != nil {
				errorList = append(errorList, err)
			}
		} else {
			infoList = append(infoList, err)
		}
	}

	return errorList, infoList
}

// GatherSecretsProviderSettings returns a string-to-string map of all provided environment
// variables and parsed, valid annotations that are concerned with Secrets Provider Config.
func GatherSecretsProviderSettings(annotations map[string]string) map[string]string {
	masterMap := make(map[string]string)

	for annotation, value := range annotations {
		if _, ok := secretsProviderAnnotations[annotation]; ok {
			masterMap[annotation] = value
		}
	}

	for _, envVar := range validEnvVars {
		value := os.Getenv(envVar)
		if value != "" {
			masterMap[envVar] = value
		}
	}

	return masterMap
}

// ValidateSecretsProviderSettings confirms that the provided environment variable and annotation
// settings yield a valid Secrets Provider configuration. Returns a list of Error logs, and a list
// of Info logs.
func ValidateSecretsProviderSettings(envAndAnnots map[string]string) ([]error, []error) {
	var errorList []error
	var infoList []error

	// PodNamespace must be configured by envVar
	if envAndAnnots["MY_POD_NAMESPACE"] == "" {
		errorList = append(errorList, fmt.Errorf(messages.CSPFK004E, "MY_POD_NAMESPACE"))
	}

	envStoreType := envAndAnnots["SECRETS_DESTINATION"]
	annotStoreType := envAndAnnots[SecretsDestinationKey]
	storeType := ""
	var err error

	switch {
	case annotStoreType == "":
		storeType, err = validateStore(envStoreType)
		if err != nil {
			errorList = append(errorList, err)
		}
	case validStoreType(annotStoreType):
		if validStoreType(envStoreType) {
			infoList = append(infoList, fmt.Errorf(messages.CSPFK012I, "StoreType", "SECRETS_DESTINATION", SecretsDestinationKey))
		}
		storeType = annotStoreType
	default:
		errorList = append(errorList, fmt.Errorf(messages.CSPFK043E, SecretsDestinationKey, annotStoreType, []string{File, K8s}))
	}
	envK8sSecretsStr := envAndAnnots["K8S_SECRETS"]
	annotK8sSecretsStr := envAndAnnots[k8sSecretsKey]
	if storeType == "k8s_secrets" {
		if envK8sSecretsStr == "" && annotK8sSecretsStr == "" {
			// This is no longer considered an error, but rather a signal to use the label-based K8s Secrets mode
			infoList = append(infoList, fmt.Errorf(messages.CSPFK024I))
		} else if envK8sSecretsStr != "" && annotK8sSecretsStr != "" {
			infoList = append(infoList, fmt.Errorf(messages.CSPFK012I, "RequiredK8sSecrets", "K8S_SECRETS", k8sSecretsKey))
		}
	}

	annotRetryCountLimit := envAndAnnots[retryCountLimitKey]
	envRetryCountLimit := envAndAnnots["RETRY_COUNT_LIMIT"]
	if annotRetryCountLimit != "" && envRetryCountLimit != "" {
		infoList = append(infoList, fmt.Errorf(messages.CSPFK012I, "RetryCountLimit", "RETRY_COUNT_LIMIT", retryCountLimitKey))
	}

	annotRetryIntervalSec := envAndAnnots[retryIntervalSecKey]
	envRetryIntervalSec := envAndAnnots["RETRY_INTERVAL_SEC"]
	if annotRetryIntervalSec != "" && envRetryIntervalSec != "" {
		infoList = append(infoList, fmt.Errorf(messages.CSPFK012I, "RetryIntervalSec", "RETRY_INTERVAL_SEC", retryIntervalSecKey))
	}

	annotSecretsRefreshEnable := envAndAnnots[SecretsRefreshEnabledKey]
	annotSecretsRefreshInterval := envAndAnnots[SecretsRefreshIntervalKey]
	err = validRefreshInterval(annotSecretsRefreshInterval, annotSecretsRefreshEnable, envAndAnnots)
	if err != nil {
		errorList = append(errorList, err)
	}

	containerMode := resolveContainerMode(envAndAnnots)
	if envAndAnnots[ContainerModeKey] != "" && envAndAnnots["CONTAINER_MODE"] != "" {
		infoList = append(infoList, fmt.Errorf(messages.CSPFK012I, "ContainerMode", "CONTAINER_MODE", ContainerModeKey))
	}

	// Validate standalone mode:
	// - namespace allowlist is optional; when empty, uses pod namespace
	// - should warn if namespace allowlist is set to '*'
	// - must not have required K8s secrets (standalone uses label-based mode only)
	// - must not be file store type
	if containerMode == ContainerModeStandalone {
		namespaceAllowlist := envAndAnnots[NamespaceAllowlistKey]
		if namespaceAllowlist == "" {
			namespaceAllowlist = envAndAnnots["NAMESPACE_ALLOWLIST"]
		}
		trimmed := strings.TrimSpace(namespaceAllowlist)
		if trimmed != "" {
			if trimmed == "*" {
				infoList = append(infoList, fmt.Errorf(messages.CSPFK037I))
			} else if _, err := ParseNamespaceAllowlist(namespaceAllowlist); err != nil {
				errorList = append(errorList, err)
			}
		}
		if strings.TrimSpace(envAndAnnots[k8sSecretsKey]) != "" || strings.TrimSpace(envAndAnnots["K8S_SECRETS"]) != "" {
			errorList = append(errorList, fmt.Errorf(messages.CSPFK093E, "Required K8s secrets"))
		}
		if storeType == "file" {
			errorList = append(errorList, fmt.Errorf(messages.CSPFK093E, "File store type"))
		}
	}
	return errorList, infoList
}

// NewConfig creates a new Secrets Provider configuration for a validated
// map of environment variable and annotation settings.
func NewConfig(settings map[string]string) *Config {
	podNamespace := settings["MY_POD_NAMESPACE"]

	storeType := settings[SecretsDestinationKey]
	if storeType == "" {
		storeType = settings["SECRETS_DESTINATION"]
	}

	k8sSecretsArr := []string{}
	if storeType != "file" {
		k8sSecretsArr = parseK8sSecretsList(settings)
	}

	containerMode := resolveContainerMode(settings)

	retryCountLimitStr := settings[retryCountLimitKey]
	if retryCountLimitStr == "" {
		retryCountLimitStr = settings["RETRY_COUNT_LIMIT"]
	}
	defaultRetryLimit := DefaultRetryCountLimit
	if retryCountLimitStr == "" && containerMode == ContainerModeStandalone {
		defaultRetryLimit = DefaultRetryCountLimitStandalone
	}
	retryCountLimit := parseIntFromStringOrDefault(retryCountLimitStr, defaultRetryLimit, MinRetryCountLimit)

	retryIntervalSecStr := settings[retryIntervalSecKey]
	if retryIntervalSecStr == "" {
		retryIntervalSecStr = settings["RETRY_INTERVAL_SEC"]
	}
	retryIntervalSec := parseIntFromStringOrDefault(retryIntervalSecStr, DefaultRetryIntervalSec, MinRetryIntervalSec)

	refreshIntervalStr := settings[SecretsRefreshIntervalKey]
	refreshEnableStr := settings[SecretsRefreshEnabledKey]

	if refreshIntervalStr == "" && refreshEnableStr == "true" {
		refreshIntervalStr = DefaultRefreshIntervalStr
	}
	// ignore errors here, if the interval string is null, zero is returned
	refreshInterval, _ := time.ParseDuration(refreshIntervalStr)

	sanitizeEnableStr := settings[RemoveDeletedSecretsKey]
	if sanitizeEnableStr == "" {
		sanitizeEnableStr = settings["REMOVE_DELETED_SECRETS"]
	}
	sanitizeEnable := parseBoolFromStringOrDefault(sanitizeEnableStr, DefaultSanitizeEnabled)

	namespaceAllowlist := settings[NamespaceAllowlistKey]
	if namespaceAllowlist == "" {
		namespaceAllowlist = settings["NAMESPACE_ALLOWLIST"]
	}

	serverAddress := settings[ServerAddressKey]
	if serverAddress == "" {
		serverAddress = settings["SERVER_ADDRESS"]
	}

	return &Config{
		PodNamespace:           podNamespace,
		RequiredK8sSecrets:     k8sSecretsArr,
		RetryCountLimit:        retryCountLimit,
		RetryIntervalSec:       retryIntervalSec,
		StoreType:              storeType,
		SecretsRefreshInterval: refreshInterval,
		SanitizeEnabled:        sanitizeEnable,
		ContainerMode:          containerMode,
		NamespaceAllowlist:     namespaceAllowlist,
		ServerAddress:          serverAddress,
	}
}

// If the annotation being validated is for Push to File config, the ValidAnnotations function
// needs to be aware of the annotation's valid prefix in order to perform input validation,
// so this function returns:
//   - either the key, or the key's valid prefix
//   - the Map in which the key or prefix was found
//   - the success status of the operation
func validateAnnotationKey(key string) (string, map[string]annotationRestraints, error) {
	if strings.HasPrefix(key, "conjur.org/") {
		if _, ok := secretsProviderAnnotations[key]; ok {
			return key, secretsProviderAnnotations, nil
		} else if prefix, ok := valuePrefixInMapKeys(key, pushToFileAnnotationPrefixes); ok {
			return prefix, pushToFileAnnotationPrefixes, nil
		} else {
			return "", nil, fmt.Errorf(messages.CSPFK011I, key)
		}
	}
	return "", nil, nil
}

func validateAnnotationValue(key string, value string, acceptedValueInfo annotationRestraints) error {
	switch targetType := acceptedValueInfo.allowedType; targetType {
	case TYPEINT:
		if _, err := strconv.Atoi(value); err != nil {
			return fmt.Errorf(messages.CSPFK042E, key, value, "Integer")
		}
	case TYPEBOOL:
		if _, err := strconv.ParseBool(value); err != nil {
			return fmt.Errorf(messages.CSPFK042E, key, value, "Boolean")
		}
	case TYPESTRING:
		acceptedValues := acceptedValueInfo.allowedValues
		if len(acceptedValues) > 0 && !valueInArray(value, acceptedValues) {
			return fmt.Errorf(messages.CSPFK043E, key, value, acceptedValues)
		}
	}
	return nil
}

func valuePrefixInMapKeys(value string, searchMap map[string]annotationRestraints) (string, bool) {
	for key := range searchMap {
		if strings.HasPrefix(value, key) {
			return key, true
		}
	}
	return "", false
}

func valueInArray(value string, array []string) bool {
	for _, item := range array {
		if value == item {
			return true
		}
	}
	return false
}

func parseIntFromStringOrDefault(value string, defaultValue int, minValue int) int {
	valueInt, err := strconv.Atoi(value)
	if err != nil || valueInt < minValue {
		return defaultValue
	}
	return valueInt
}

func parseBoolFromStringOrDefault(value string, defaultValue bool) bool {
	valueBool, err := strconv.ParseBool(value)
	if err != nil {
		return defaultValue
	}
	return valueBool
}

func validStoreType(storeType string) bool {
	validStoreTypes := []string{K8s, File}
	for _, validStoreType := range validStoreTypes {
		if storeType == validStoreType {
			return true
		}
	}
	return false
}

func validateStore(envStoreType string) (string, error) {
	var err error
	storeType := ""
	switch envStoreType {
	case K8s:
		storeType = envStoreType
	case File:
		err = errors.New(messages.CSPFK047E)
	case "":
		err = errors.New(messages.CSPFK046E)
	default:
		err = fmt.Errorf(messages.CSPFK005E, "SECRETS_DESTINATION")
	}
	return storeType, err
}

func validRefreshInterval(intervalStr string, enableStr string, envAndAnnots map[string]string) error {

	var err error

	containerMode := resolveContainerMode(envAndAnnots)

	if intervalStr != "" || enableStr != "" {
		if containerMode.RunsOnce() {
			return fmt.Errorf(messages.CSPFK051E, "Secrets refresh is enabled while container mode is set to", containerMode)
		}
		enabled, _ := strconv.ParseBool(enableStr)
		duration, e := time.ParseDuration(intervalStr)
		switch {
		// the user set enabled to true and did not set the interval
		case intervalStr == "" && enableStr != "":
			err = nil
		// duration can't be parsed
		case e != nil:
			err = fmt.Errorf(messages.CSPFK050E, intervalStr, e.Error())
		// check if the user explicitly set enable to false
		case !enabled && enableStr != "" && intervalStr != "":
			err = fmt.Errorf(messages.CSPFK050E, intervalStr, "Secrets refresh interval set to value while enable is false")
		// duration too small
		case duration < MinRefreshInterval:
			err = fmt.Errorf(messages.CSPFK050E, intervalStr, "Secrets refresh interval must be at least one second")
		}
	}
	return err
}

// IsSystemNamespace returns true if the namespace is a Kubernetes system namespace
// that should be excluded when resolving "*" to all namespaces.
// Uses prefix-based matching to cover all major platforms:
//   - kube-*: Kubernetes core (all platforms)
//   - openshift-*: Red Hat OpenShift
//   - ibm-*: IBM Cloud
//   - pks-*: VMware Tanzu / Broadcom (PKS)
//   - aks-*: Azure AKS
//   - gke-*: Google Kubernetes Engine
//   - amazon-*: Amazon EKS
//   - aws-*: AWS EKS
//   - cattle-*: Rancher RKE
//   - fleet-*: Rancher RKE
//   - flux-system: Flux CD
//   - cert-manager: Cert Manager
//   - istio-system: Istio
//   - linkerd: Linkerd
func IsSystemNamespace(name string) bool {
	switch {
	case strings.HasPrefix(name, "kube-"):
		return true
	case name == "openshift" || strings.HasPrefix(name, "openshift-"):
		return true
	case strings.HasPrefix(name, "ibm-"):
		return true
	case strings.HasPrefix(name, "pks-"):
		return true
	case strings.HasPrefix(name, "aks-"):
		return true
	case strings.HasPrefix(name, "gke-"):
		return true
	case strings.HasPrefix(name, "amazon-"):
		return true
	case strings.HasPrefix(name, "aws-"):
		return true
	case strings.HasPrefix(name, "cattle-"):
		return true
	case strings.HasPrefix(name, "fleet-"):
		return true
	case name == "flux-system":
		return true
	case name == "cert-manager":
		return true
	case name == "istio-system":
		return true
	case name == "linkerd":
		return true
	}
	return false
}

const NamespaceAllowlistWildcard = "*"

// NamespaceAllowlistSet is a set of namespace names for O(1) lookup.
type NamespaceAllowlistSet map[string]struct{}

// ParseNamespaceAllowlist parses the namespace allowlist string into a set.
// Returns nil if empty, a set containing "*" if wildcard, or a set of namespace names for comma-separated list.
// Returns an error if any allowlisted namespace name is not a valid Kubernetes namespace (RFC 1123 DNS label)
// See: https://kubernetes.io/docs/concepts/overview/working-with-objects/namespaces/#namespaces-and-dns
func ParseNamespaceAllowlist(allowlist string) (NamespaceAllowlistSet, error) {
	trimmed := strings.TrimSpace(allowlist)
	if trimmed == "" {
		return nil, nil
	}
	if trimmed == NamespaceAllowlistWildcard {
		return NamespaceAllowlistSet{NamespaceAllowlistWildcard: {}}, nil
	}
	parts := strings.Split(trimmed, ",")
	result := make(NamespaceAllowlistSet, len(parts))
	for _, p := range parts {
		if ns := strings.TrimSpace(p); ns != "" {
			if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
				return nil, fmt.Errorf(messages.CSPFK095E, ns)
			}
			result[ns] = struct{}{}
		}
	}
	return result, nil
}

// parseK8sSecretsList parses Kubernetes secrets from either annotation format (YAML list)
// or environment variable format (comma-separated), and filters out empty strings.
func parseK8sSecretsList(settings map[string]string) []string {
	var k8sSecretsArr []string
	k8sSecretsStr := settings[k8sSecretsKey]
	if k8sSecretsStr != "" {
		// Parse YAML list format: "- secret-1\n- secret-2\n"
		k8sSecretsStr = strings.ReplaceAll(k8sSecretsStr, "- ", "")
		k8sSecretsArr = strings.Split(k8sSecretsStr, "\n")
	} else {
		// Parse comma-separated format: "secret-1,secret-2,secret-3"
		k8sSecretsStr = settings["K8S_SECRETS"]
		k8sSecretsStr = strings.ReplaceAll(k8sSecretsStr, " ", "")
		k8sSecretsArr = strings.Split(k8sSecretsStr, ",")
	}

	// Filter out empty strings in-place
	writeIndex := 0
	for _, str := range k8sSecretsArr {
		if str != "" {
			k8sSecretsArr[writeIndex] = str
			writeIndex++
		}
	}
	return k8sSecretsArr[:writeIndex]
}
