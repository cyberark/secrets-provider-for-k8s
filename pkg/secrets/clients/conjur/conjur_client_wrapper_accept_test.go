package conjur

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cyberark/conjur-api-go/conjurapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	betaV2Accept   = "application/x.secretsmgr.v2beta+json"
	stableV2Accept = "application/x.secretsmgr.v2+json"
)

// TestRetrieveBatchSecretsV2SendsBetaAccept checks the Accept header that V2
// batch retrieval sends. Servers that still register the batch route as beta,
// such as older Edge releases, answer 400 to any other value.
func TestRetrieveBatchSecretsV2SendsBetaAccept(t *testing.T) {
	var gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept = r.Header.Get("Accept")
		if gotAccept != betaV2Accept {
			http.Error(w, "missing the "+betaV2Accept+" accept header", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"secrets": []map[string]any{
				{"id": "data/secrets/test_secret", "value": "supersecret", "status": http.StatusOK},
			},
		}))
	}))
	defer server.Close()

	client, err := conjurapi.NewClientFromToken(conjurapi.Config{
		ApplianceURL: server.URL,
		Account:      "myacct",
		Environment:  conjurapi.EnvironmentSaaS,
	}, freshAccessToken())
	require.NoError(t, err)

	wrapper := &conjurClientWrapper{client: client, useV2: true}
	secrets, err := wrapper.retrieveBatchSecretsV2([]string{"myacct:variable:data/secrets/test_secret"})

	assert.Equal(t, betaV2Accept, gotAccept, "Accept header sent on V2 batch retrieval, want %q (stable value is %q)", betaV2Accept, stableV2Accept)
	require.NoError(t, err)
	assert.Equal(t, []byte("supersecret"), secrets["myacct:variable:data/secrets/test_secret"])
}

// freshAccessToken returns an access token the SDK accepts without refreshing
// it: base64 fields, and a payload with an iat of now.
func freshAccessToken() string {
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	payload := fmt.Sprintf(`{"sub":"host/test","iat":%d}`, time.Now().Unix())
	return fmt.Sprintf(`{"protected":%q,"payload":%q,"signature":%q}`, encode("{}"), encode(payload), encode("sig"))
}
