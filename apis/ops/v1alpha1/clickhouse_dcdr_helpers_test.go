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

package v1alpha1

import (
	"strings"
	"testing"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestClickHouseDCDROpsRefusal(t *testing.T) {
	dcdr := &olddbapi.ClickHouse{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{dbapi.DCDREnabledAnnotation: "true"}},
		Spec:       olddbapi.ClickHouseSpec{Distributed: true, TLS: &olddbapi.ClickHouseTLSConfig{}},
	}
	noTLS := dcdr.DeepCopy()
	noTLS.Spec.TLS = nil
	plain := &olddbapi.ClickHouse{}
	req := func(t ClickHouseOpsRequestType, mut ...func(*ClickHouseOpsRequestSpec)) *ClickHouseOpsRequest {
		r := &ClickHouseOpsRequest{Spec: ClickHouseOpsRequestSpec{Type: t}}
		for _, m := range mut {
			m(&r.Spec)
		}
		return r
	}
	tests := []struct {
		name    string
		db      *olddbapi.ClickHouse
		req     *ClickHouseOpsRequest
		refused bool
		substr  string
	}{
		{"restart allowed", dcdr, req(ClickHouseOpsRequestTypeRestart), false, ""},
		{"update version allowed", dcdr, req(ClickHouseOpsRequestTypeUpdateVersion), false, ""},
		{"rotate auth allowed", dcdr, req(ClickHouseOpsRequestTypeRotateAuth), false, ""},
		{"reconfigure allowed", dcdr, req(ClickHouseOpsRequestTypeReconfigure), false, ""},
		{"not dc-dr: anything goes", plain, req(ClickHouseOpsRequestTypeStorageMigration), false, ""},
		{"distributed without the annotation is not dc-dr", &olddbapi.ClickHouse{Spec: olddbapi.ClickHouseSpec{Distributed: true}}, req(ClickHouseOpsRequestTypeStorageMigration), false, ""},
		{"storage migration never", dcdr, req(ClickHouseOpsRequestTypeStorageMigration), true, "spoke clusters"},
		{"horizontal scaling not yet", dcdr, req(ClickHouseOpsRequestTypeHorizontalScaling), true, "PlacementPolicy"},
		{"vertical scaling in place", dcdr, req(ClickHouseOpsRequestTypeVerticalScaling, func(s *ClickHouseOpsRequestSpec) {
			s.VerticalScaling = &ClickHouseVerticalScalingSpec{Mode: VerticalScalingModeInPlace}
		}), true, "mode Restart"},
		{"vertical scaling restart", dcdr, req(ClickHouseOpsRequestTypeVerticalScaling, func(s *ClickHouseOpsRequestSpec) {
			s.VerticalScaling = &ClickHouseVerticalScalingSpec{Mode: VerticalScalingModeRestart}
		}), false, ""},
		{"volume expansion offline", dcdr, req(ClickHouseOpsRequestTypeVolumeExpansion, func(s *ClickHouseOpsRequestSpec) {
			s.VolumeExpansion = &ClickHouseVolumeExpansionSpec{Mode: VolumeExpansionModeOffline}
		}), true, "mode Online"},
		{"volume expansion online", dcdr, req(ClickHouseOpsRequestTypeVolumeExpansion, func(s *ClickHouseOpsRequestSpec) {
			s.VolumeExpansion = &ClickHouseVolumeExpansionSpec{Mode: VolumeExpansionModeOnline}
		}), false, ""},
		{"tls remove", dcdr, req(ClickHouseOpsRequestTypeReconfigureTLS, func(s *ClickHouseOpsRequestSpec) {
			s.TLS = &ClickHouseTLSSpec{TLSSpec: TLSSpec{Remove: true}}
		}), true, "interserver"},
		{"tls rotate", dcdr, req(ClickHouseOpsRequestTypeReconfigureTLS, func(s *ClickHouseOpsRequestSpec) {
			s.TLS = &ClickHouseTLSSpec{TLSSpec: TLSSpec{RotateCertificates: true}}
		}), false, ""},
		{"tls enable", noTLS, req(ClickHouseOpsRequestTypeReconfigureTLS, func(s *ClickHouseOpsRequestSpec) {
			s.TLS = &ClickHouseTLSSpec{}
		}), true, "spec.tls"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			why := ClickHouseDCDROpsRefusal(tc.db, tc.req)
			if (why != "") != tc.refused {
				t.Fatalf("refused=%v, want %v (%q)", why != "", tc.refused, why)
			}
			if tc.substr != "" && !strings.Contains(why, tc.substr) {
				t.Fatalf("%q does not mention %q", why, tc.substr)
			}
		})
	}
}
