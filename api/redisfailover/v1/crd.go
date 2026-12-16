package v1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

// CRDName is the name of the CustomResourceDefinition for RedisFailover.
const CRDName = RFNamePlural + ".databases.spotahome.com"

// ConditionsKeepReason tells whether the API server keeps the reason of each
// condition under this CRD.
//
// The CRD of v5.3.0 and earlier releases declares only a type, a status and
// a message for each condition, and the API server drops every other field
// without an error. The operator must know this, because a reason it writes
// then reads back empty, and a comparison on the reason would find a change on
// every pass.
func ConditionsKeepReason(crd *apiextensionsv1.CustomResourceDefinition) bool {
	for _, v := range crd.Spec.Versions {
		if v.Name != version || v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
			continue
		}
		status, ok := v.Schema.OpenAPIV3Schema.Properties["status"]
		if !ok {
			return false
		}
		conditions, ok := status.Properties["conditions"]
		if !ok || conditions.Items == nil || conditions.Items.Schema == nil {
			return false
		}
		_, ok = conditions.Items.Schema.Properties["reason"]
		return ok
	}
	return false
}
