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

package v1

import (
	"reflect"
	"testing"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ofstv2 "kmodules.xyz/offshoot-api/api/v2"
	psapi "kubeops.dev/petset/apis/apps/v1"
)

func TestRedisDataCenterGroups(t *testing.T) {
	pp := &psapi.PlacementPolicy{Spec: psapi.PlacementPolicySpec{ClusterSpreadConstraint: &psapi.ClusterSpreadConstraint{
		DistributionRules: []psapi.DistributionRule{
			{ClusterName: "dcb", ReplicaIndices: []int32{5, 3, 4}},
			{ClusterName: "dcw", Role: psapi.DCRoleArbiter},
			{ClusterName: "dca", ReplicaIndices: []int32{2, 0, 1, 9}}, // 9 is beyond replicas
			{ClusterName: "dcx", ReplicaIndices: []int32{7}},          // only beyond replicas
		},
	}}}
	got := RedisDataCenterGroups(pp, 6)
	want := []RedisDCGroup{
		{DC: "dcb", Ordinals: []int32{3, 4, 5}},
		{DC: "dca", Ordinals: []int32{0, 1, 2}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
	if RedisDataCenterGroups(nil, 3) != nil {
		t.Fatal("nil PlacementPolicy must give no groups")
	}
}

func TestRedisForDataCenter(t *testing.T) {
	rd := Redis{
		ObjectMeta: metav1.ObjectMeta{Name: "rd", Namespace: "demo"},
		Spec: RedisSpec{
			Mode:        RedisModeSentinel,
			Distributed: true,
			Replicas:    ptr.To(int32(6)),
			PodTemplate: ofstPodTemplateWithPolicy("rd-2dc"),
		},
	}
	view := rd.ForDataCenter("dca", 3, "rd-2dc-dca")

	if rd.DataCenter() != "" || *rd.Spec.Replicas != 6 || rd.Spec.PodTemplate.Spec.PodPlacementPolicy.Name != "rd-2dc" {
		t.Fatal("ForDataCenter must not change the original")
	}
	checks := map[string][2]string{
		"DataCenter":           {view.DataCenter(), "dca"},
		"PetSetName":           {view.PetSetName(), "rd-dca"},
		"GoverningServiceName": {view.GoverningServiceName(), "rd-pods-dca"},
		"ServiceName":          {view.ServiceName(), "rd"},
		"BaseNameForShard":     {view.BaseNameForShard(), "rd-dca-shard"},
		"PetSetNameWithShard":  {view.PetSetNameWithShard(1), "rd-dca-shard1"},
		"hub PetSetName":       {rd.PetSetName(), "rd"},
		"hub governing":        {rd.GoverningServiceName(), "rd-pods"},
		"PrimarySliceHost":     {rd.PrimarySliceHost(), "rd.demo.svc.slice.local"},
		"DCStateConfigMapName": {rd.DCStateConfigMapName(), "rd-dc-state"},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s: want %q, got %q", name, c[1], c[0])
		}
	}
	if *view.Spec.Replicas != 3 || view.Spec.PodTemplate.Spec.PodPlacementPolicy.Name != "rd-2dc-dca" {
		t.Fatalf("view replicas/policy not set: %d %s", *view.Spec.Replicas, view.Spec.PodTemplate.Spec.PodPlacementPolicy.Name)
	}
	if view.OffshootSelectors()[RedisDataCenterLabel] != "dca" {
		t.Fatal("the view selector must carry the data center label")
	}
	if _, ok := rd.OffshootSelectors()[RedisDataCenterLabel]; ok {
		t.Fatal("the hub selector must not carry the data center label")
	}

	cl := rd.DeepCopy()
	cl.Spec.Mode = RedisModeCluster
	cl.Spec.Cluster = &RedisClusterSpec{Shards: ptr.To(int32(3)), Replicas: ptr.To(int32(4))}
	cv := cl.ForDataCenter("dcb", 2, "p")
	if *cv.Spec.Cluster.Replicas != 2 || *cl.Spec.Cluster.Replicas != 4 {
		t.Fatal("Cluster mode view must set spec.cluster.replicas on a copy")
	}
	if cl.TotalReplicas() != 4 {
		t.Fatalf("TotalReplicas in Cluster mode: want 4, got %d", cl.TotalReplicas())
	}
}

func TestRedisSentinelForDataCenter(t *testing.T) {
	sen := RedisSentinel{ObjectMeta: metav1.ObjectMeta{Name: "sen", Namespace: "demo"}, Spec: RedisSentinelSpec{Distributed: true}}
	view := sen.ForDataCenter("dca", 3, "p-dca")
	if view.PetSetName() != "sen-dca" || view.GoverningServiceName() != "sen-pods-dca" || sen.PetSetName() != "sen" {
		t.Fatalf("unexpected names %s %s %s", view.PetSetName(), view.GoverningServiceName(), sen.PetSetName())
	}
	if view.OffshootSelectors()[RedisDataCenterLabel] != "dca" || *view.Spec.Replicas != 3 {
		t.Fatal("sentinel view selector/replicas not set")
	}
}

func ofstPodTemplateWithPolicy(name string) ofstv2.PodTemplateSpec {
	var pt ofstv2.PodTemplateSpec
	pt.Spec.PodPlacementPolicy = &core.LocalObjectReference{Name: name}
	return pt
}
