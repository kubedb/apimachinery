/*
Copyright AppsCode Inc. and Contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha2

import (
	"context"
	"testing"

	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func TestDB2ValidateDelete(t *testing.T) {
	for policy, blocked := range map[olddbapi.DeletionPolicy]bool{
		olddbapi.DeletionPolicyDoNotTerminate: true,
		olddbapi.DeletionPolicyHalt:           false,
		olddbapi.DeletionPolicyDelete:         false,
		olddbapi.DeletionPolicyWipeOut:        false,
		"":                                    false,
	} {
		t.Run(string(policy), func(t *testing.T) {
			_, err := (&DB2CustomWebhook{}).ValidateDelete(context.Background(), &olddbapi.DB2{Spec: olddbapi.DB2Spec{DeletionPolicy: policy}})
			if blocked != (err != nil) {
				t.Fatalf("policy %q: want blocked=%v, got %v", policy, blocked, err)
			}
			if blocked && !apierrors.IsInvalid(err) {
				t.Fatalf("want an Invalid API error, got %v", err)
			}
		})
	}
}
