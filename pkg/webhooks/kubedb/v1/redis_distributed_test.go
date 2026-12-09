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
	"strings"
	"testing"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	psapi "kubeops.dev/petset/apis/apps/v1"
)

var testSlice = psapi.KubeSliceConfig{ProjectNamespace: "kubeslice-demo", SliceName: "demo-slice"}

func redisTestPlacementPolicy(csc *psapi.ClusterSpreadConstraint) *psapi.PlacementPolicy {
	return &psapi.PlacementPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "pp"},
		Spec:       psapi.PlacementPolicySpec{ClusterSpreadConstraint: csc},
	}
}

func twoDCRules(a, b []int32) []psapi.DistributionRule {
	return []psapi.DistributionRule{
		{ClusterName: "dca", ReplicaIndices: a},
		{ClusterName: "dcb", ReplicaIndices: b},
		{ClusterName: "dcw", Role: psapi.DCRoleArbiter},
	}
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("want error containing %q, got %v", want, err)
	}
}

func TestValidateDistributedPlacementPolicy(t *testing.T) {
	tests := []struct {
		name     string
		csc      *psapi.ClusterSpreadConstraint
		replicas int32
		wantErr  string
		wantDCs  []string
	}{
		{
			name:    "missing clusterSpreadConstraint",
			wantErr: "clusterSpreadConstraint' is required",
		},
		{
			name:     "missing slice name",
			csc:      &psapi.ClusterSpreadConstraint{DistributionRules: twoDCRules([]int32{0}, []int32{1})},
			replicas: 2,
			wantErr:  "sliceName' is required",
		},
		{
			name:     "DC failover is accepted",
			csc:      &psapi.ClusterSpreadConstraint{Slice: testSlice, FailoverPolicy: &psapi.FailoverPolicy{Mode: psapi.FailoverModeTwoDC}, DistributionRules: twoDCRules([]int32{0}, []int32{1})},
			replicas: 2,
			wantDCs:  []string{"dca", "dcb"},
		},
		{
			name:     "uncovered replica index",
			csc:      &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{0}, []int32{1})},
			replicas: 3,
			wantErr:  "replica index 2",
		},
		{
			name:     "index in two data centers",
			csc:      &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{0, 1}, []int32{1})},
			replicas: 2,
			wantErr:  "both dca and dcb",
		},
		{
			name: "cluster in two rules",
			csc: &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: []psapi.DistributionRule{
				{ClusterName: "dca", ReplicaIndices: []int32{0, 1}},
				{ClusterName: "dca", ReplicaIndices: []int32{2, 3}},
			}},
			replicas: 4,
			wantErr:  "lists cluster dca in more than one distribution rule",
		},
		{
			name:     "index twice in one data center",
			csc:      &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{0, 1, 1}, []int32{2, 3})},
			replicas: 4,
			wantErr:  "lists replica index 1 twice for data center dca",
		},
		{
			name:     "negative index",
			csc:      &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{-1, 0}, []int32{1})},
			replicas: 2,
			wantErr:  "negative replica index -1",
		},
		{
			name: "one Member data center is not distributed",
			csc: &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: []psapi.DistributionRule{
				{ClusterName: "dca", ReplicaIndices: []int32{0, 1}},
				{ClusterName: "dcw", Role: psapi.DCRoleArbiter},
			}},
			replicas: 2,
			wantErr:  "at least 2 Member data centers",
		},
		{
			name: "arbiter with indices",
			csc: &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: []psapi.DistributionRule{
				{ClusterName: "dca", ReplicaIndices: []int32{0}},
				{ClusterName: "dcw", Role: psapi.DCRoleArbiter, ReplicaIndices: []int32{1}},
			}},
			replicas: 2,
			wantErr:  "Arbiter",
		},
		{
			name: "cluster name is not a DNS label",
			csc: &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: []psapi.DistributionRule{
				{ClusterName: "DC_A", ReplicaIndices: []int32{0}},
				{ClusterName: "dcb", ReplicaIndices: []int32{1}},
			}},
			replicas: 2,
			wantErr:  "DNS label",
		},
		{
			name:     "valid, the arbiter is skipped",
			csc:      &psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{0, 1, 2}, []int32{3, 4, 5})},
			replicas: 6,
			wantDCs:  []string{"dca", "dcb"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			groups, err := validateDistributedPlacementPolicy(redisTestPlacementPolicy(tt.csc), "redis", tt.replicas)
			wantErr(t, err, tt.wantErr)
			if tt.wantDCs != nil {
				if got := dataCenterNames(groups); strings.Join(got, ",") != strings.Join(tt.wantDCs, ",") {
					t.Fatalf("want data centers %v, got %v", tt.wantDCs, got)
				}
			}
		})
	}
}

func testRedis(mode dbapi.RedisMode, replicas int32) *dbapi.Redis {
	rd := &dbapi.Redis{
		ObjectMeta: metav1.ObjectMeta{Name: "rd", Namespace: "demo"},
		Spec:       dbapi.RedisSpec{Mode: mode, Distributed: true, Replicas: ptr.To(replicas)},
	}
	if mode == dbapi.RedisModeCluster {
		rd.Spec.Cluster = &dbapi.RedisClusterSpec{Shards: ptr.To(int32(3)), Replicas: ptr.To(replicas)}
	}
	return rd
}

func TestValidateDistributedRedisPlacement(t *testing.T) {
	tests := []struct {
		name    string
		redis   *dbapi.Redis
		rules   []psapi.DistributionRule
		wantErr string
	}{
		{
			name:  "sentinel mode, 3 pods per data center",
			redis: testRedis(dbapi.RedisModeSentinel, 6),
			rules: twoDCRules([]int32{0, 1, 2}, []int32{3, 4, 5}),
		},
		{
			name:    "standalone needs exactly one pod per data center",
			redis:   testRedis(dbapi.RedisModeStandalone, 3),
			rules:   twoDCRules([]int32{0, 1}, []int32{2}),
			wantErr: "one pod per data center",
		},
		{
			name:  "standalone, one pod per data center",
			redis: testRedis(dbapi.RedisModeStandalone, 2),
			rules: twoDCRules([]int32{0}, []int32{1}),
		},
		{
			name:  "cluster mode, 2 pods per shard per data center",
			redis: testRedis(dbapi.RedisModeCluster, 4),
			rules: twoDCRules([]int32{0, 1}, []int32{2, 3}),
		},
		{
			name: "pod name too long",
			redis: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeCluster, 2)
				rd.Name = strings.Repeat("r", 55)
				return rd
			}(),
			rules:   twoDCRules([]int32{0}, []int32{1}),
			wantErr: "not a valid DNS label",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pp := redisTestPlacementPolicy(&psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: tt.rules})
			_, err := validateDistributedRedisPlacement(tt.redis, pp)
			wantErr(t, err, tt.wantErr)
		})
	}
}

func TestValidateDistributedSentinelPlacement(t *testing.T) {
	sen := &dbapi.RedisSentinel{
		ObjectMeta: metav1.ObjectMeta{Name: "sen", Namespace: "demo"},
		Spec:       dbapi.RedisSentinelSpec{Distributed: true, Replicas: ptr.To(int32(5))},
	}
	pp := redisTestPlacementPolicy(&psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{0, 1, 2}, []int32{3, 4})})
	err := validateDistributedSentinelPlacement(sen, pp)
	wantErr(t, err, "odd number of sentinels")

	sen.Spec.Replicas = ptr.To(int32(6))
	pp = redisTestPlacementPolicy(&psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{0, 1, 2}, []int32{3, 4, 5})})
	err = validateDistributedSentinelPlacement(sen, pp)
	wantErr(t, err, "")
}

func TestValidateActiveDataCenterAndSameDCs(t *testing.T) {
	rd := testRedis(dbapi.RedisModeSentinel, 2)
	groups := []dbapi.RedisDCGroup{{DC: "dca", Ordinals: []int32{0}}, {DC: "dcb", Ordinals: []int32{1}}}

	wantErr(t, validateActiveDataCenter(rd, groups), "")
	rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dcz"}
	wantErr(t, validateActiveDataCenter(rd, groups), "not one of the Member data centers")
	rd.Annotations[dbapi.RedisActiveDCAnnotation] = "dcb"
	wantErr(t, validateActiveDataCenter(rd, groups), "")

	sen := &dbapi.RedisSentinel{ObjectMeta: metav1.ObjectMeta{Name: "sen", Namespace: "demo"}}
	wantErr(t, validateSameDataCenters(rd, groups, sen, []dbapi.RedisDCGroup{{DC: "dcb"}, {DC: "dca"}}), "")
	wantErr(t, validateSameDataCenters(rd, groups, sen, []dbapi.RedisDCGroup{{DC: "dca"}}), "must match")
}

func TestValidateDistributedImmutable(t *testing.T) {
	wantErr(t, validateDistributedImmutable("redis", true, true), "")
	wantErr(t, validateDistributedImmutable("redis", false, true), "can not be changed")
}

func TestSinglePodPerShardWarnings(t *testing.T) {
	groups := []dbapi.RedisDCGroup{
		{DC: "dca", Ordinals: []int32{0, 1}},
		{DC: "dcb", Ordinals: []int32{2}},
	}
	w := singlePodPerShardWarnings(groups)
	if len(w) != 1 || !strings.Contains(w[0], "data center dcb runs one pod per shard") {
		t.Fatalf("warnings = %v", w)
	}
	if w := singlePodPerShardWarnings(groups[:1]); len(w) != 0 {
		t.Fatalf("want no warning for two pods per shard, got %v", w)
	}
}

func TestValidateDistributedHalt(t *testing.T) {
	wantErr(t, validateDistributedHalt("redis", false, dbapi.DeletionPolicyWipeOut), "")
	wantErr(t, validateDistributedHalt("redis", true, dbapi.DeletionPolicyWipeOut), "'spec.halted' is not supported")
	wantErr(t, validateDistributedHalt("redis", false, dbapi.DeletionPolicyHalt), "deletionPolicy: Halt")
}

func TestValidateDistributedRedisUpdate(t *testing.T) {
	withPP := func(rd *dbapi.Redis, name string) *dbapi.Redis {
		rd.Spec.PodTemplate.Spec.PodPlacementPolicy = &core.LocalObjectReference{Name: name}
		return rd
	}
	tests := []struct {
		name     string
		old, new *dbapi.Redis
		wantErr  string
	}{
		{
			name: "no change",
			old:  withPP(testRedis(dbapi.RedisModeSentinel, 6), "pp"),
			new:  withPP(testRedis(dbapi.RedisModeSentinel, 6), "pp"),
		},
		{
			name: "distributed turned off",
			old:  testRedis(dbapi.RedisModeSentinel, 6),
			new: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Spec.Distributed = false
				return rd
			}(),
			wantErr: "'spec.distributed' of a redis can not be changed",
		},
		{
			name:    "placement policy changed",
			old:     withPP(testRedis(dbapi.RedisModeSentinel, 6), "pp"),
			new:     withPP(testRedis(dbapi.RedisModeSentinel, 6), "pp2"),
			wantErr: "podPlacementPolicy' of a distributed redis can not be changed",
		},
		{
			name:    "replicas changed",
			old:     testRedis(dbapi.RedisModeSentinel, 6),
			new:     testRedis(dbapi.RedisModeSentinel, 8),
			wantErr: "'spec.replicas' of a distributed redis",
		},
		{
			name:    "cluster replicas changed",
			old:     testRedis(dbapi.RedisModeCluster, 4),
			new:     testRedis(dbapi.RedisModeCluster, 6),
			wantErr: "'spec.cluster.replicas'",
		},
		{
			name: "cluster shards changed",
			old:  testRedis(dbapi.RedisModeCluster, 4),
			new: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeCluster, 4)
				rd.Spec.Cluster.Shards = ptr.To(int32(4))
				return rd
			}(),
			wantErr: "'spec.cluster.shards'",
		},
		{
			name: "active data center pinned for the first time",
			old:  testRedis(dbapi.RedisModeSentinel, 6),
			new: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dca"}
				return rd
			}(),
		},
		{
			name: "active data center changed",
			old: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dca"}
				return rd
			}(),
			new: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dcb"}
				return rd
			}(),
			wantErr: "can not be changed or removed once set",
		},
		{
			name: "active data center moved in a DC failover",
			old: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dca"}
				rd.Status.DisasterRecovery = &dbapi.RedisDisasterRecoveryStatus{ActiveDC: "dca", Phase: dbapi.RedisDRPhaseFailingOver}
				return rd
			}(),
			new: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dcb"}
				return rd
			}(),
		},
		{
			name: "active data center removed in a DC failover",
			old: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dca"}
				rd.Status.DisasterRecovery = &dbapi.RedisDisasterRecoveryStatus{ActiveDC: "dca", Phase: dbapi.RedisDRPhaseFailingOver}
				return rd
			}(),
			new:     testRedis(dbapi.RedisModeSentinel, 6),
			wantErr: "can not be changed or removed once set",
		},
		{
			name: "active data center removed",
			old: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 6)
				rd.Annotations = map[string]string{dbapi.RedisActiveDCAnnotation: "dca"}
				return rd
			}(),
			new:     testRedis(dbapi.RedisModeSentinel, 6),
			wantErr: "can not be changed or removed once set",
		},
		{
			name: "not distributed: replicas may change",
			old: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 3)
				rd.Spec.Distributed = false
				return rd
			}(),
			new: func() *dbapi.Redis {
				rd := testRedis(dbapi.RedisModeSentinel, 5)
				rd.Spec.Distributed = false
				return rd
			}(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantErr(t, validateDistributedRedisUpdate(tt.old, tt.new), tt.wantErr)
		})
	}
}

func TestValidateDistributedSentinelUpdate(t *testing.T) {
	sen := func(replicas int32, pp string) *dbapi.RedisSentinel {
		s := &dbapi.RedisSentinel{
			ObjectMeta: metav1.ObjectMeta{Name: "sen", Namespace: "demo"},
			Spec:       dbapi.RedisSentinelSpec{Distributed: true, Replicas: ptr.To(replicas)},
		}
		s.Spec.PodTemplate.Spec.PodPlacementPolicy = &core.LocalObjectReference{Name: pp}
		return s
	}
	wantErr(t, validateDistributedSentinelUpdate(sen(6, "pp"), sen(6, "pp")), "")
	wantErr(t, validateDistributedSentinelUpdate(sen(6, "pp"), sen(6, "pp2")), "podPlacementPolicy' of a distributed redis sentinel")
	wantErr(t, validateDistributedSentinelUpdate(sen(6, "pp"), sen(8, "pp")), "'spec.replicas' of a distributed redis sentinel")
}

func TestUnusedReplicaIndexWarnings(t *testing.T) {
	pp := redisTestPlacementPolicy(&psapi.ClusterSpreadConstraint{Slice: testSlice, DistributionRules: twoDCRules([]int32{0, 1}, []int32{2, 3})})
	if w := unusedReplicaIndexWarnings(pp, 4); len(w) != 0 {
		t.Fatalf("want no warning, got %v", w)
	}
	w := unusedReplicaIndexWarnings(pp, 3)
	if len(w) != 1 || !strings.Contains(w[0], "data center dcb the replica indices [3]") {
		t.Fatalf("warnings = %v", w)
	}
}
