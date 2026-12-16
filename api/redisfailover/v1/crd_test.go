package v1_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
)

func TestConditionsKeepReasonUnderTheGeneratedCRD(t *testing.T) {
	raw, err := os.ReadFile("../../../manifests/databases.spotahome.com_redisfailovers.yaml")
	require.NoError(t, err)
	crd := &apiextensionsv1.CustomResourceDefinition{}
	require.NoError(t, yaml.Unmarshal(raw, crd))

	assert.Equal(t, redisfailoverv1.CRDName, crd.Name)
	assert.True(t, redisfailoverv1.ConditionsKeepReason(crd))
}

// The condition schema of the v5.3.0 CRD, which declares only these three
// fields.
func TestConditionsKeepReasonUnderTheV5_3_0CRD(t *testing.T) {
	assert.False(t, redisfailoverv1.ConditionsKeepReason(crdWithConditionFields("type", "status", "message")))
}

func TestConditionsKeepReasonWithoutAStatusSchema(t *testing.T) {
	crd := crdWithConditionFields()
	delete(crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties, "status")

	assert.False(t, redisfailoverv1.ConditionsKeepReason(crd))
}

func crdWithConditionFields(fields ...string) *apiextensionsv1.CustomResourceDefinition {
	properties := map[string]apiextensionsv1.JSONSchemaProps{}
	for _, f := range fields {
		properties[f] = apiextensionsv1.JSONSchemaProps{Type: "string"}
	}
	return &apiextensionsv1.CustomResourceDefinition{
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name: "v1",
				Schema: &apiextensionsv1.CustomResourceValidation{
					OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
						Properties: map[string]apiextensionsv1.JSONSchemaProps{
							"status": {Properties: map[string]apiextensionsv1.JSONSchemaProps{
								"conditions": {Items: &apiextensionsv1.JSONSchemaPropsOrArray{
									Schema: &apiextensionsv1.JSONSchemaProps{Properties: properties},
								}},
							}},
						},
					},
				},
			}},
		},
	}
}
