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
	"reflect"
	"strings"
	"testing"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	core "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	kmapi "kmodules.xyz/client-go/api/v1"
)

func dcdrMilvusForOps() *olddbapi.Milvus {
	node := func(n int32) *olddbapi.MilvusNode { return &olddbapi.MilvusNode{Replicas: ptr.To(n)} }
	db := &olddbapi.Milvus{Spec: olddbapi.MilvusSpec{
		Distributed: true,
		TLS: &olddbapi.MilvusTLSConfig{
			TLSConfig: kmapi.TLSConfig{IssuerRef: &core.TypedLocalObjectReference{APIGroup: ptr.To("cert-manager.io"), Kind: "Issuer", Name: "ca"}},
			External:  &olddbapi.ProtocolTLSConfig{Mode: olddbapi.TLSModeTLS},
		},
		Topology: &olddbapi.MilvusTopology{
			Mode: ptr.To(olddbapi.MilvusMode("Distributed")),
			Distributed: &olddbapi.MilvusDistributedSpec{
				MixCoord: node(1),
				DataNode: node(1),
				QueryNode: &olddbapi.MilvusNode{Groups: []olddbapi.MilvusNodeGroup{
					{Name: "cpu", Replicas: ptr.To(int32(2))}, {Name: "gpu", Replicas: ptr.To(int32(1))},
				}},
				Proxy:         node(2),
				StreamingNode: &olddbapi.MilvusDataNode{MilvusNode: *node(3)},
			},
		},
	}}
	return db
}

func TestMilvusDCDROpsRefusal(t *testing.T) {
	db := dcdrMilvusForOps()
	noTLS := db.DeepCopy()
	noTLS.Spec.TLS = nil
	standalone := db.DeepCopy()
	standalone.Spec.Topology = nil
	plain := db.DeepCopy()
	plain.Spec.Distributed = false
	req := func(t MilvusOpsRequestType, mut ...func(*MilvusOpsRequestSpec)) *MilvusOpsRequest {
		r := &MilvusOpsRequest{Spec: MilvusOpsRequestSpec{Type: t}}
		for _, m := range mut {
			m(&r.Spec)
		}
		return r
	}
	tls := func(s MilvusTLSSpec) func(*MilvusOpsRequestSpec) {
		return func(r *MilvusOpsRequestSpec) { r.TLS = &s }
	}
	scale := func(s MilvusHorizontalScalingTopologySpec) func(*MilvusOpsRequestSpec) {
		return func(r *MilvusOpsRequestSpec) { r.HorizontalScaling = &MilvusHorizontalScalingSpec{Topology: &s} }
	}
	issuer := func(name string) MilvusTLSSpec {
		s := MilvusTLSSpec{}
		s.IssuerRef = &core.TypedLocalObjectReference{APIGroup: ptr.To("cert-manager.io"), Kind: "Issuer", Name: name}
		return s
	}
	mode := MilvusTLSSpec{}
	mode.External = &olddbapi.ProtocolTLSConfig{Mode: olddbapi.TLSModeMTLS}

	tests := []struct {
		name    string
		db      *olddbapi.Milvus
		req     *MilvusOpsRequest
		refused bool
		substr  string
	}{
		{"restart", db, req(MilvusOpsRequestTypeRestart), false, ""},
		{"reconfigure", db, req(MilvusOpsRequestTypeReconfigure), false, ""},
		{"rotate auth", db, req(MilvusOpsRequestTypeRotateAuth), false, ""},
		{"update version", db, req(MilvusOpsRequestTypeUpdateVersion), false, ""},
		{"storage migration never", db, req(MilvusOpsRequestTypeStorageMigration), true, "spoke clusters"},
		{"distributed topology alone is not DC-DR", plain, req(MilvusOpsRequestTypeStorageMigration), false, ""},
		{"unknown type", db, req("Other"), true, "supported: Restart"},
		{"vertical scaling in place", db, req(MilvusOpsRequestTypeVerticalScaling, func(s *MilvusOpsRequestSpec) {
			s.VerticalScaling = &MilvusVerticalScalingSpec{Mode: VerticalScalingModeInPlace}
		}), true, "mode Restart"},
		{"vertical scaling restart", db, req(MilvusOpsRequestTypeVerticalScaling, func(s *MilvusOpsRequestSpec) {
			s.VerticalScaling = &MilvusVerticalScalingSpec{Mode: VerticalScalingModeRestart}
		}), false, ""},
		{"volume expansion offline", db, req(MilvusOpsRequestTypeVolumeExpansion, func(s *MilvusOpsRequestSpec) {
			s.VolumeExpansion = &MilvusVolumeExpansionSpec{Mode: VolumeExpansionModeOffline}
		}), true, "mode Online"},
		{"volume expansion online", db, req(MilvusOpsRequestTypeVolumeExpansion, func(s *MilvusOpsRequestSpec) {
			s.VolumeExpansion = &MilvusVolumeExpansionSpec{Mode: VolumeExpansionModeOnline}
		}), false, ""},
		{"tls rotate", db, req(MilvusOpsRequestTypeReconfigureTLS, tls(MilvusTLSSpec{RotateCertificates: true})), false, ""},
		{"tls same issuer", db, req(MilvusOpsRequestTypeReconfigureTLS, tls(issuer("ca"))), false, ""},
		{"tls other issuer", db, req(MilvusOpsRequestTypeReconfigureTLS, tls(issuer("other"))), true, "issuer"},
		{"tls other mode", db, req(MilvusOpsRequestTypeReconfigureTLS, tls(mode)), true, "TLS mode"},
		{"tls remove", db, req(MilvusOpsRequestTypeReconfigureTLS, tls(MilvusTLSSpec{Remove: true})), true, "remove"},
		{"tls enable", noTLS, req(MilvusOpsRequestTypeReconfigureTLS, tls(issuer("ca"))), true, "spec.tls"},
		{"scale standalone", standalone, req(MilvusOpsRequestTypeHorizontalScaling, scale(MilvusHorizontalScalingTopologySpec{})), true, "Standalone"},
		{"scale up two roles", db, req(MilvusOpsRequestTypeHorizontalScaling, scale(MilvusHorizontalScalingTopologySpec{
			Proxy: ptr.To(int32(3)), StreamingNode: ptr.To(int32(4)),
		})), false, ""},
		{"scale up and down", db, req(MilvusOpsRequestTypeHorizontalScaling, scale(MilvusHorizontalScalingTopologySpec{
			Proxy: ptr.To(int32(3)), StreamingNode: ptr.To(int32(2)),
		})), true, "one request for each direction"},
		{"scale a role with groups", db, req(MilvusOpsRequestTypeHorizontalScaling, scale(MilvusHorizontalScalingTopologySpec{
			QueryNode: ptr.To(int32(3)),
		})), true, "node groups"},
		{"scale an unknown group", db, req(MilvusOpsRequestTypeHorizontalScaling, scale(MilvusHorizontalScalingTopologySpec{
			Groups: []MilvusScalingGroupTarget{{NodeType: olddbapi.MilvusNodeRoleQueryNode, Group: "x", Replicas: 2}},
		})), true, "no group"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			why := MilvusDCDROpsRefusal(tc.db, tc.req)
			if (why != "") != tc.refused {
				t.Fatalf("refused=%v, want %v (%q)", why != "", tc.refused, why)
			}
			if !strings.Contains(why, tc.substr) {
				t.Fatalf("%q does not mention %q", why, tc.substr)
			}
		})
	}
}

func TestMilvusDCDRScaleTargets(t *testing.T) {
	got, err := MilvusDCDRScaleTargets(dcdrMilvusForOps(), &MilvusHorizontalScalingSpec{Topology: &MilvusHorizontalScalingTopologySpec{
		StreamingNode: ptr.To(int32(1)),
		Groups:        []MilvusScalingGroupTarget{{NodeType: olddbapi.MilvusNodeRoleQueryNode, Group: "cpu", Replicas: 1}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []MilvusDCDRScaleTarget{
		{NodeType: olddbapi.MilvusNodeRoleStreamingNode, Current: 3, Desired: 1},
		{NodeType: olddbapi.MilvusNodeRoleQueryNode, Group: "cpu", Current: 2, Desired: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestMilvusDCDRUpdateVersionRefusal(t *testing.T) {
	v := func(version, coordinator, seed string) *catalog.MilvusVersion {
		out := &catalog.MilvusVersion{}
		out.Name = version
		out.Spec.Version = version
		out.Spec.Coordinator.Image = coordinator
		out.Spec.DCDR.Seed.Image = seed
		return out
	}
	tests := []struct {
		name            string
		current, target *catalog.MilvusVersion
		substr          string
	}{
		{"patch", v("2.6.16", "c", ""), v("2.6.27", "c", ""), ""},
		{"same", v("2.6.27", "c", "s"), v("2.6.27", "c", "s"), ""},
		{"no coordinator", v("2.6.16", "c", ""), v("2.6.27", "", ""), "coordinator.image"},
		{"loses the seed image", v("2.6.16", "c", "s"), v("2.6.27", "c", ""), "seed.image"},
		{"too old", v("2.6.16", "c", ""), v("2.6.11", "c", ""), "2.6.16"},
		{"downgrade", v("2.6.27", "c", ""), v("2.6.16", "c", ""), "downgraded"},
		{"minor", v("3.0.0", "c", ""), v("3.1.0", "c", ""), "patch updates"},
		{"major", v("2.6.27", "c", ""), v("3.0.0", "c", ""), "patch updates"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			why := MilvusDCDRUpdateVersionRefusal(tt.current, tt.target)
			if (why != "") != (tt.substr != "") || !strings.Contains(why, tt.substr) {
				t.Fatalf("got %q, want it to mention %q", why, tt.substr)
			}
		})
	}
}

func TestMilvusDCDRProtectedConfigKeys(t *testing.T) {
	tests := []struct {
		name, config string
		want         []string
	}{
		{"empty", "", []string{}},
		{"normal keys", "log:\n  level: debug\nquotaAndLimits:\n  dml:\n    enabled: true\nproxy:\n  maxTaskNum: 1024\n", []string{}},
		{"fence", "quotaAndLimits:\n  limitWriting:\n    forceDeny: false\n", []string{"quotaAndLimits.limitWriting.forceDeny"}},
		{"flat key", "quotaAndLimits.limitWriting.forceDeny: false\n", []string{"quotaAndLimits.limitWriting.forceDeny"}},
		{"other case and underscores", "rootcoord:\n  dml_channel_num: 4\n", []string{"rootcoord.dml_channel_num"}},
		{"sections", "etcd:\n  rootPath: x\nMinio:\n  bucketName: b\n", []string{"Minio", "etcd"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := MilvusDCDRProtectedConfigKeys(tt.config)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tt.want)
			}
		})
	}
	if _, err := MilvusDCDRProtectedConfigKeys("a: [b"); err == nil {
		t.Error("bad YAML must be an error")
	}
}
