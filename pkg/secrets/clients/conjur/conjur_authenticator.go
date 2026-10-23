package conjur

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/cyberark/conjur-api-go/conjurapi"
	"github.com/cyberark/conjur-authn-k8s-client/pkg/access_token/memory"
	"github.com/cyberark/conjur-authn-k8s-client/pkg/authenticator"
	"github.com/cyberark/conjur-authn-k8s-client/pkg/authenticator/config"
	"github.com/cyberark/conjur-authn-k8s-client/pkg/log"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/log/messages"
)

// ConjurAuthenticator defines how to get an access token
type ConjurAuthenticator interface {
	GetAccessToken(ctx context.Context) ([]byte, error)
}

type conjurClient interface {
	InternalAuthenticate() ([]byte, error)
}

// newConjurClientFunc creates the conjur-api-go client used by the cloud
// authenticators. Tests replace it to avoid real cloud credentials.
type newConjurClientFunc func(cfg conjurapi.Config) (conjurClient, error)

// newAuthnClientFunc creates the conjur-authn-k8s-client authenticator used by
// the authn-k8s and authn-jwt authenticators. Tests replace it to avoid
// authenticating against Conjur.
type newAuthnClientFunc func(cfg config.Configuration, at *memory.AccessToken) (authenticator.Authenticator, error)

func newAuthnClient(cfg config.Configuration, at *memory.AccessToken) (authenticator.Authenticator, error) {
	return authenticator.NewAuthenticatorWithAccessToken(cfg, at)
}

func newConjurClientFromConfig(cfg conjurapi.Config) (conjurClient, error) {
	switch cfg.AuthnType {
	case "iam":
		return conjurapi.NewClientFromAWSCredentials(cfg, telemetryData)
	case "azure":
		return conjurapi.NewClientFromAzureCredentials(cfg, telemetryData)
	case "gcp":
		return conjurapi.NewClientFromGCPCredentials(cfg, "", telemetryData)
	default:
		return conjurapi.NewClient(cfg, telemetryData)
	}
}

// Helper to create the conjur-api-go client for a given authnType for iam, gcp, or azure.
func createConjurClientForAuthenticator(authnURL, authnType string, newClient newConjurClientFunc) (conjurClient, error) {
	cfg := conjurapi.Config{
		ApplianceURL:      os.Getenv("CONJUR_APPLIANCE_URL"),
		Account:           os.Getenv("CONJUR_ACCOUNT"),
		JWTHostID:         os.Getenv("CONJUR_AUTHN_LOGIN"),
		SSLCert:           os.Getenv("CONJUR_SSL_CERTIFICATE"),
		AuthnType:         authnType,
		CredentialStorage: conjurapi.CredentialStorageNone,
	}
	if authnType == "iam" || authnType == "azure" {
		serviceID, err := parseServiceID(authnURL, authnType)
		if err != nil {
			return nil, err
		}
		cfg.ServiceID = serviceID
	}
	client, err := newClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("%s: %s", messages.CSPFK033E, err.Error())
	}
	return client, nil
}

func parseServiceID(authnURL, authnType string) (string, error) {
	parsedURL, err := url.Parse(authnURL)
	if err != nil {
		return "", fmt.Errorf(messages.CSPFK069E, err)
	}

	pathParts := strings.Split(parsedURL.Path, "/")
	// Remove empty parts
	pathParts = slices.DeleteFunc(pathParts, func(s string) bool { return s == "" })

	// Validate: must end with /authn-{type}/{service_id}
	if len(pathParts) < 2 || pathParts[len(pathParts)-2] != "authn-"+authnType {
		detail := fmt.Sprintf("expected path to end with /authn-%s/<service_id>", authnType)
		return "", fmt.Errorf(messages.CSPFK069E, detail)
	}

	return pathParts[len(pathParts)-1], nil
}

// EnvFunc defines a function type for retrieving environment variables or annotations
type EnvFunc func(string) string

// AuthenticatorFactory defines a function type for creating a ConjurAuthenticator
// implementation given a customEnv function for reading config.
type AuthenticatorFactory func(customEnv EnvFunc) (ConjurAuthenticator, error)

// NewAuthenticator is the default authenticator factory that selects the appropriate
// authenticator based on the CONJUR_AUTHN_URL.
func NewAuthenticator(customEnv EnvFunc) (ConjurAuthenticator, error) {
	authnURL := customEnv("CONJUR_AUTHN_URL")
	log.Debug("Detecting authentication type from URL %q", authnURL)
	switch {
	case strings.Contains(authnURL, "authn-k8s"), strings.Contains(authnURL, "authn-jwt"):
		// Load config using conjur-authn-k8s-client for authn-k8s and authn-jwt
		authnConfig, err := config.NewConfigFromCustomEnv(os.ReadFile, customEnv)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", messages.CSPFK008E, err)
		}
		if strings.Contains(authnURL, "authn-k8s") {
			return NewK8sAuthenticator(authnConfig), nil
		}
		return NewJwtAuthenticator(authnConfig), nil
	case strings.Contains(authnURL, "authn-iam"):
		log.Debug("Using authn-iam")
		return NewIamAuthenticator(authnURL), nil
	case strings.Contains(authnURL, "authn-azure"):
		log.Debug("Using authn-azure")
		return NewAzureAuthenticator(authnURL), nil
	case strings.Contains(authnURL, "authn-gcp"):
		log.Debug("Using authn-gcp")
		return NewGcpAuthenticator(authnURL), nil
	default:
		return nil, fmt.Errorf("unsupported authenticator in CONJUR_AUTHN_URL: %s", authnURL)
	}
}

// authnClientAuthenticator gets an access token using conjur-authn-k8s-client.
// It's shared by the authn-k8s and authn-jwt authenticators, which differ only
// in the configuration they're given.
type authnClientAuthenticator struct {
	authnConfig config.Configuration
	newAuthn    newAuthnClientFunc
}

func newAuthnClientAuthenticator(authnConfig config.Configuration) authnClientAuthenticator {
	return authnClientAuthenticator{
		authnConfig: authnConfig,
		newAuthn:    newAuthnClient,
	}
}

func (a *authnClientAuthenticator) GetAccessToken(ctx context.Context) ([]byte, error) {
	accessToken, err := memory.NewAccessToken()
	if err != nil {
		return nil, fmt.Errorf("%s", messages.CSPFK001E)
	}
	authn, err := a.newAuthn(a.authnConfig, accessToken)
	if err != nil {
		return nil, fmt.Errorf("%s", messages.CSPFK009E)
	}
	if err := authn.AuthenticateWithContext(ctx); err != nil {
		return nil, fmt.Errorf("%s", messages.CSPFK010E)
	}
	tokenData, err := authn.GetAccessToken().Read()
	if err != nil {
		return nil, fmt.Errorf("%s", messages.CSPFK002E)
	}

	result := make([]byte, len(tokenData))
	copy(result, tokenData)
	defer func() { _ = authn.GetAccessToken().Delete() }()
	for i := range tokenData {
		tokenData[i] = 0
	}

	return result, nil
}

// K8sAuthenticator uses conjur-authn-k8s-client for authn-k8s
type K8sAuthenticator struct {
	authnClientAuthenticator
}

func NewK8sAuthenticator(authnConfig config.Configuration) *K8sAuthenticator {
	return &K8sAuthenticator{newAuthnClientAuthenticator(authnConfig)}
}

// JwtAuthenticator uses conjur-authn-k8s-client for authn-jwt
type JwtAuthenticator struct {
	authnClientAuthenticator
}

func NewJwtAuthenticator(authnConfig config.Configuration) *JwtAuthenticator {
	return &JwtAuthenticator{newAuthnClientAuthenticator(authnConfig)}
}

// cloudAuthenticator gets an access token using a conjur-api-go client that
// authenticates with cloud provider credentials. It's shared by the authn-iam,
// authn-azure and authn-gcp authenticators.
type cloudAuthenticator struct {
	authnURL  string
	authnType string
	newClient newConjurClientFunc
}

func newCloudAuthenticator(authnURL, authnType string) cloudAuthenticator {
	return cloudAuthenticator{
		authnURL:  authnURL,
		authnType: authnType,
		newClient: newConjurClientFromConfig,
	}
}

func (a *cloudAuthenticator) GetAccessToken(ctx context.Context) ([]byte, error) {
	client, err := createConjurClientForAuthenticator(a.authnURL, a.authnType, a.newClient)
	if err != nil {
		return nil, err
	}
	return readToken(client)
}

// IamAuthenticator authenticates with authn-iam using AWS credentials
type IamAuthenticator struct {
	cloudAuthenticator
}

func NewIamAuthenticator(authnURL string) *IamAuthenticator {
	return &IamAuthenticator{newCloudAuthenticator(authnURL, "iam")}
}

func readToken(client conjurClient) ([]byte, error) {
	token, err := client.InternalAuthenticate()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", messages.CSPFK010E, err)
	}
	return token, nil
}

// AzureAuthenticator authenticates with authn-azure using Azure credentials
type AzureAuthenticator struct {
	cloudAuthenticator
}

func NewAzureAuthenticator(authnURL string) *AzureAuthenticator {
	return &AzureAuthenticator{newCloudAuthenticator(authnURL, "azure")}
}

// GcpAuthenticator authenticates with authn-gcp using GCP credentials
type GcpAuthenticator struct {
	cloudAuthenticator
}

func NewGcpAuthenticator(authnURL string) *GcpAuthenticator {
	return &GcpAuthenticator{newCloudAuthenticator(authnURL, "gcp")}
}
