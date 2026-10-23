package mocks

import (
	"context"
	"errors"

	"gopkg.in/yaml.v3"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// K8sSecrets represents a collection of Kubernetes Secrets to be populated
// into the mock Kubernetes client's database. The logical hierarchy
// represented by this structure is:
//   - Each Kubernetes Secret contains a 'Data' field.
//   - Each 'Data' field contains one or more entries that are key/value pairs.
//   - The value in each 'Data' field entry can be a nested set of
//     key/value pairs. In particular, for the entry with the key
//     'conjur-info', the value is expected to be a mapping of application
//     secret names to the corresponding Conjur variable ID (or policy path)
//     that should be used to retrieve the secret value.
type K8sSecrets map[string]k8sSecretData
type k8sSecretData map[string]k8sSecretDataValues
type k8sSecretDataValues map[string]interface{}

const mockDefaultNamespace = "someNamespace"

// KubeSecretsClient implements a mock Kubernetes client for testing
// Kubernetes Secrets access by the Secrets Provider. This client provides:
// - A Kubernetes Secret retrieve function
// - A Kubernetes Secret update function
// Kubernetes Secrets are populated for this mock client via the
// AddSecret method. Retrieval and update errors can be simulated
// for testing by mapping 'ErrOnRetrieve' and 'ErrOnUpdate'
// (respectively) to a custom error.
type KubeSecretsClient struct {
	// Mocks a K8s database. Maps k8s secret names to K8s secrets.
	database      map[string]K8sSecretsContent
	ErrOnRetrieve error
	ErrOnUpdate   error
	// Captures the last UpdateSecret call for assertions in tests.
	LastUpdateSecretName     string
	LastUpdateOriginalSecret *v1.Secret
}

type K8sSecretsContent struct {
	annotations map[string]string
	data        map[string][]byte
}

// NewKubeSecretsClient creates an instance of a KubeSecretsClient
func NewKubeSecretsClient() *KubeSecretsClient {
	return &KubeSecretsClient{
		database:      map[string]K8sSecretsContent{},
		ErrOnRetrieve: nil,
		ErrOnUpdate:   nil,
	}
}

// AddSecret adds a Kubernetes Secret to the mock Kubernetes Secrets client's
// database.
func (c *KubeSecretsClient) AddSecret(
	secretName string,
	annotations map[string]string,
	secretData k8sSecretData,
) {
	// Convert string values to YAML format
	yamlizedSecretData := map[string][]byte{}
	for key, value := range secretData {
		yamlValue, err := yaml.Marshal(value)
		if err != nil {
			panic(err)
		}
		yamlizedSecretData[key] = yamlValue
	}

	c.database[secretName] = K8sSecretsContent{
		annotations: annotations,
		data:        yamlizedSecretData,
	}
}

// RetrieveSecret retrieves a Kubernetes Secret from the mock Kubernetes
// Secrets client's database.
func (c *KubeSecretsClient) RetrieveSecret(_ context.Context, _ string, secretName string) (*v1.Secret, error) {

	if c.ErrOnRetrieve != nil {
		return nil, c.ErrOnRetrieve
	}

	// Check if the secret exists in the mock K8s DB
	secretContent, ok := c.database[secretName]
	if !ok {
		return nil, errors.New("custom error")
	}

	return &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        secretName,
			Namespace:   mockDefaultNamespace,
			Annotations: secretContent.annotations,
		},
		Data: secretContent.data,
	}, nil
}

// UpdateSecret updates a Kubernetes Secret in the mock Kubernetes
// Secrets client's database.
func (c *KubeSecretsClient) UpdateSecret(
	_ context.Context,
	_ string, secretName string,
	originalK8sSecret *v1.Secret,
	stringDataEntriesMap map[string][]byte) error {

	if c.ErrOnUpdate != nil {
		return c.ErrOnUpdate
	}

	for key, value := range stringDataEntriesMap {
		originalK8sSecret.Data[key] = value
	}

	c.LastUpdateSecretName = secretName
	if originalK8sSecret != nil {
		c.LastUpdateOriginalSecret = originalK8sSecret.DeepCopy()
	} else {
		c.LastUpdateOriginalSecret = nil
	}

	content := c.database[secretName]
	content.data = originalK8sSecret.Data
	c.database[secretName] = content

	return nil
}

// ListSecrets retrieves a Kubernetes Secrets list from the mock Kubernetes
// Secrets client's database.
func (c *KubeSecretsClient) ListSecrets(_ context.Context, _ string) (*v1.SecretList, error) {

	if c.ErrOnRetrieve != nil {
		return nil, c.ErrOnRetrieve
	}

	secretList := &v1.SecretList{}
	// Return all secret objects from the mock K8s DB
	for secretName, secretContent := range c.database {
		secretList.Items = append(secretList.Items, v1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:        secretName,
				Namespace:   mockDefaultNamespace,
				Annotations: secretContent.annotations,
			},
			Data: secretContent.data,
		})
	}

	return secretList, nil
}

// InspectSecret provides a way for unit tests to view the 'Data' field
// content of a Kubernetes Secret by reading this content directly from
// the mock client's database.
func (c *KubeSecretsClient) InspectSecret(secretName string) map[string][]byte {
	return c.database[secretName].data
}
