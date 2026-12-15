//go:build edge

package conjur

import (
	"os"
	"testing"

	"github.com/cyberark/conjur-api-go/conjurapi"
	"github.com/cyberark/conjur-api-go/conjurapi/authn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEdgeBatchRetrieval runs V2 batch retrieval against a real Edge, the
// server that rejected the stable V2 Accept header in the field. It needs these
// variables and is skipped from the normal test run by the "edge" build tag:
//
//	EDGE_URL         URL of the Edge, including /api
//	EDGE_ACCOUNT     Conjur account
//	EDGE_CA_CERT     PEM certificate that signs the Edge's TLS certificate
//	EDGE_HOST_LOGIN  host that may read the variable, as host/<id>
//	EDGE_HOST_KEY    API key of that host
//	EDGE_VARIABLE    ID of a variable that has a value
//	EDGE_VALUE       the value the variable holds
func TestEdgeBatchRetrieval(t *testing.T) {
	env := func(name string) string {
		value := os.Getenv(name)
		require.NotEmpty(t, value, "%s must be set", name)
		return value
	}

	config := conjurapi.Config{
		ApplianceURL: env("EDGE_URL"),
		Account:      env("EDGE_ACCOUNT"),
		SSLCert:      env("EDGE_CA_CERT"),
		Environment:  conjurapi.EnvironmentSaaS,
	}
	client, err := conjurapi.NewClientFromKey(config, authn.LoginPair{
		Login:  env("EDGE_HOST_LOGIN"),
		APIKey: env("EDGE_HOST_KEY"),
	})
	require.NoError(t, err)

	wrapper := &conjurClientWrapper{client: client, useV2: shouldUseV2(client)}
	require.True(t, wrapper.useV2, "the SDK should choose V2 batch retrieval for a SaaS environment")

	variableID := env("EDGE_VARIABLE")
	fullID := config.Account + ":variable:" + variableID

	// Call the V2 path directly. RetrieveBatchSecretsSafe falls back to V1 on
	// some errors, which would hide a rejected Accept header.
	secrets, err := wrapper.retrieveBatchSecretsV2([]string{fullID})
	require.NoError(t, err)
	assert.Equal(t, []byte(env("EDGE_VALUE")), secrets[fullID])
}
