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
	"context"
	"fmt"
	"sort"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"

	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	psapi "kubeops.dev/petset/apis/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// A distributed Redis runs one PetSet (per shard in Cluster mode) per Member data center
// (see apis/kubedb/v1/redis_distributed_helpers.go). The PlacementPolicy splits the replica
// indices 0..N-1 across the data centers; a data center runs as many pods (per shard in
// Cluster mode) as it has indices.

// minDistributedDataCenters is the smallest number of Member data centers a distributed
// Redis can run in. One data center is a plain Redis.
const minDistributedDataCenters = 2

func getPlacementPolicy(kc client.Client, kind string, ref *core.LocalObjectReference) (*psapi.PlacementPolicy, error) {
	if ref == nil || ref.Name == "" {
		return nil, fmt.Errorf("'spec.podTemplate.spec.podPlacementPolicy' is required for distributed %s", kind)
	}
	pp := &psapi.PlacementPolicy{}
	if err := kc.Get(context.TODO(), client.ObjectKey{Name: ref.Name}, pp); err != nil {
		return nil, err
	}
	return pp, nil
}

// validateDistributedPlacementPolicy checks the parts of a PlacementPolicy every
// distributed Redis or RedisSentinel needs, and returns its Member data centers.
// replicas is the total replica count the policy splits across the data centers.
func validateDistributedPlacementPolicy(pp *psapi.PlacementPolicy, kind string, replicas int32) ([]dbapi.RedisDCGroup, error) {
	csc := pp.Spec.ClusterSpreadConstraint
	if csc == nil {
		return nil, fmt.Errorf("'spec.clusterSpreadConstraint' is required in PlacementPolicy %s for distributed %s", pp.Name, kind)
	}
	if csc.Slice.SliceName == "" {
		return nil, fmt.Errorf("'spec.clusterSpreadConstraint.slice.sliceName' is required in PlacementPolicy %s for distributed %s", pp.Name, kind)
	}
	if csc.FailoverPolicy != nil {
		return nil, fmt.Errorf("PlacementPolicy %s sets 'spec.clusterSpreadConstraint.failoverPolicy' (automatic DC failover), which distributed %s does not support yet", pp.Name, kind)
	}
	owner := map[int32]string{}
	for _, rule := range csc.DistributionRules {
		if rule.ClusterName == "" {
			return nil, fmt.Errorf("PlacementPolicy %s has a distribution rule without clusterName", pp.Name)
		}
		if errs := validation.IsDNS1123Label(rule.ClusterName); len(errs) > 0 {
			return nil, fmt.Errorf("PlacementPolicy %s: clusterName %q is used in object names and must be a DNS label: %v", pp.Name, rule.ClusterName, errs)
		}
		if rule.Role == psapi.DCRoleArbiter && len(rule.ReplicaIndices) > 0 {
			return nil, fmt.Errorf("PlacementPolicy %s: Arbiter data center %s must not have replicaIndices", pp.Name, rule.ClusterName)
		}
		for _, idx := range rule.ReplicaIndices {
			if prev, ok := owner[idx]; ok && prev != rule.ClusterName {
				return nil, fmt.Errorf("PlacementPolicy %s assigns replica index %d to both %s and %s", pp.Name, idx, prev, rule.ClusterName)
			}
			owner[idx] = rule.ClusterName
		}
	}
	for i := int32(0); i < replicas; i++ {
		if _, ok := owner[i]; !ok {
			return nil, fmt.Errorf("PlacementPolicy %s does not place replica index %d of distributed %s on any cluster", pp.Name, i, kind)
		}
	}
	groups := dbapi.RedisDataCenterGroups(pp, replicas)
	if len(groups) < minDistributedDataCenters {
		return nil, fmt.Errorf("distributed %s needs at least %d Member data centers in PlacementPolicy %s, got %d",
			kind, minDistributedDataCenters, pp.Name, len(groups))
	}
	return groups, nil
}

// validateDistributedRedisPlacement checks the per data center layout of a distributed
// Redis against its PlacementPolicy and returns its Member data centers.
func validateDistributedRedisPlacement(redis *dbapi.Redis, pp *psapi.PlacementPolicy) ([]dbapi.RedisDCGroup, error) {
	groups, err := validateDistributedPlacementPolicy(pp, "redis", redis.TotalReplicas())
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		pods := int32(len(g.Ordinals))
		if redis.Spec.Mode == dbapi.RedisModeStandalone && pods != 1 {
			return nil, fmt.Errorf("distributed standalone redis runs one pod per data center, but PlacementPolicy %s gives data center %s %d replica indices", pp.Name, g.DC, pods)
		}
		// The longest pod name of the data center must fit in a DNS label, the pod's
		// hostname. Cluster mode pods are <db>-<dc>-shard<N>-<i>.
		longest := fmt.Sprintf("%s-%d", redis.PetSetNameForDC(g.DC), pods-1)
		if redis.Spec.Mode == dbapi.RedisModeCluster && redis.Spec.Cluster != nil {
			longest = fmt.Sprintf("%s-%d", redis.ShardPetSetNameForDC(g.DC, int(ptr.Deref(redis.Spec.Cluster.Shards, 1))-1), pods-1)
		}
		for _, name := range []string{longest, redis.GoverningServiceNameForDC(g.DC)} {
			if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
				return nil, fmt.Errorf("name %q of distributed redis %s/%s in data center %s is not a valid DNS label: %v; use a shorter database or cluster name",
					name, redis.Namespace, redis.Name, g.DC, errs)
			}
		}
	}
	return groups, nil
}

// validateDistributedSentinelPlacement checks the per data center layout of a
// distributed RedisSentinel: every data center elects its own master, so each needs an
// odd number of sentinels to reach a majority on its own.
func validateDistributedSentinelPlacement(sentinel *dbapi.RedisSentinel, pp *psapi.PlacementPolicy) ([]dbapi.RedisDCGroup, error) {
	groups, err := validateDistributedPlacementPolicy(pp, "redis sentinel", ptr.Deref(sentinel.Spec.Replicas, 1))
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if len(g.Ordinals)%2 == 0 {
			return nil, fmt.Errorf("distributed redis sentinel %s/%s needs an odd number of sentinels in every data center, but PlacementPolicy %s gives data center %s %d",
				sentinel.Namespace, sentinel.Name, pp.Name, g.DC, len(g.Ordinals))
		}
		name := fmt.Sprintf("%s-%d", sentinel.PetSetNameForDC(g.DC), len(g.Ordinals)-1)
		if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
			return nil, fmt.Errorf("pod name %q of distributed redis sentinel %s/%s is not a valid DNS label: %v", name, sentinel.Namespace, sentinel.Name, errs)
		}
	}
	return groups, nil
}

func dataCenterNames(groups []dbapi.RedisDCGroup) []string {
	names := make([]string, 0, len(groups))
	for _, g := range groups {
		names = append(names, g.DC)
	}
	sort.Strings(names)
	return names
}

func (w RedisCustomWebhook) validateDistributedRedis(redis *dbapi.Redis) error {
	// A deletion must never be blocked because the PlacementPolicy was removed first.
	if redis.DeletionTimestamp != nil {
		return nil
	}
	if !redis.Spec.Distributed {
		return w.validateNonDistributedRedisSentinel(redis)
	}
	if redis.Spec.Mode == dbapi.RedisModeCluster {
		if redis.Spec.Cluster == nil {
			return fmt.Errorf("'spec.cluster' is required for distributed redis in Cluster mode")
		}
		if redis.Spec.Cluster.Announce != nil {
			return fmt.Errorf("'spec.cluster.announce' can not be used with distributed redis; the nodes announce their slice addresses")
		}
	}
	pp, err := getPlacementPolicy(w.DefaultClient, "redis", redis.Spec.PodTemplate.Spec.PodPlacementPolicy)
	if err != nil {
		return err
	}
	groups, err := validateDistributedRedisPlacement(redis, pp)
	if err != nil {
		return err
	}
	if err := validateActiveDataCenter(redis, groups); err != nil {
		return err
	}

	if redis.Spec.Mode != dbapi.RedisModeSentinel || redis.Spec.SentinelRef == nil {
		return nil
	}
	// The Redis pods read the sentinel's auth and client certificate Secrets on the
	// spokes, where only the Redis namespace's Secrets are shipped.
	if redis.Spec.SentinelRef.Namespace != redis.Namespace {
		return fmt.Errorf("distributed redis %s/%s must use a RedisSentinel in its own namespace, got %s",
			redis.Namespace, redis.Name, redis.Spec.SentinelRef.Namespace)
	}
	var sentinel dbapi.RedisSentinel
	err = w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name:      redis.Spec.SentinelRef.Name,
		Namespace: redis.Spec.SentinelRef.Namespace,
	}, &sentinel)
	if err != nil {
		return err
	}
	if !sentinel.Spec.Distributed {
		return fmt.Errorf("distributed redis %s/%s must use a distributed RedisSentinel, but %s/%s is not distributed",
			redis.Namespace, redis.Name, sentinel.Namespace, sentinel.Name)
	}
	// Each data center's Redis group is monitored by the sentinels of the same data
	// center, so both must run in exactly the same data centers.
	spp, err := getPlacementPolicy(w.DefaultClient, "redis sentinel", sentinel.Spec.PodTemplate.Spec.PodPlacementPolicy)
	if err != nil {
		return err
	}
	return validateSameDataCenters(redis, groups, &sentinel, dbapi.RedisDataCenterGroups(spp, ptr.Deref(sentinel.Spec.Replicas, 1)))
}

// distributedRedisWarnings returns the admission warnings of a valid distributed Redis.
func (w RedisCustomWebhook) distributedRedisWarnings(redis *dbapi.Redis) admission.Warnings {
	if !redis.Spec.Distributed || redis.Spec.Mode != dbapi.RedisModeCluster || redis.DeletionTimestamp != nil {
		return nil
	}
	pp, err := getPlacementPolicy(w.DefaultClient, "redis", redis.Spec.PodTemplate.Spec.PodPlacementPolicy)
	if err != nil {
		return nil
	}
	return singlePodPerShardWarnings(dbapi.RedisDataCenterGroups(pp, redis.TotalReplicas()))
}

// singlePodPerShardWarnings warns about the data centers of a distributed Cluster mode
// Redis that run one pod per shard. All data centers form one Redis Cluster whose
// masters all run in the active data center, and the replicas in the other data
// centers never fail over on their own. So while such a data center is active, a shard
// whose master fails stays down until the pod is back. Which data center is active is
// decided by the operator, so every data center is checked.
func singlePodPerShardWarnings(groups []dbapi.RedisDCGroup) admission.Warnings {
	var out admission.Warnings
	for _, g := range groups {
		if len(g.Ordinals) < 2 {
			out = append(out, fmt.Sprintf("data center %s runs one pod per shard: while it is the active data center, a shard whose master fails "+
				"stays down until the pod restarts, because replicas in other data centers never take over on their own; give it at least 2 replica indices", g.DC))
		}
	}
	return out
}

// validateActiveDataCenter rejects a pinned active data center that is not a Member
// data center of the PlacementPolicy.
func validateActiveDataCenter(redis *dbapi.Redis, groups []dbapi.RedisDCGroup) error {
	active := redis.ActiveDataCenter()
	if active == "" {
		return nil
	}
	for _, g := range groups {
		if g.DC == active {
			return nil
		}
	}
	return fmt.Errorf("annotation %s=%s names a data center that is not one of the Member data centers %v",
		dbapi.RedisActiveDCAnnotation, active, dataCenterNames(groups))
}

func validateSameDataCenters(redis *dbapi.Redis, rdGroups []dbapi.RedisDCGroup, sentinel *dbapi.RedisSentinel, senGroups []dbapi.RedisDCGroup) error {
	rdDCs, senDCs := dataCenterNames(rdGroups), dataCenterNames(senGroups)
	if fmt.Sprint(rdDCs) != fmt.Sprint(senDCs) {
		return fmt.Errorf("distributed redis %s/%s runs in data centers %v but its RedisSentinel %s/%s runs in %v; they must match",
			redis.Namespace, redis.Name, rdDCs, sentinel.Namespace, sentinel.Name, senDCs)
	}
	return nil
}

// validateNonDistributedRedisSentinel rejects a non-distributed Redis that refers to a
// distributed RedisSentinel: the sentinels on the spokes can not reach its pods.
func (w RedisCustomWebhook) validateNonDistributedRedisSentinel(redis *dbapi.Redis) error {
	if redis.Spec.Mode != dbapi.RedisModeSentinel || redis.Spec.SentinelRef == nil {
		return nil
	}
	var sentinel dbapi.RedisSentinel
	err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name:      redis.Spec.SentinelRef.Name,
		Namespace: redis.Spec.SentinelRef.Namespace,
	}, &sentinel)
	if err != nil {
		// ValidateForSentinel reports a missing sentinel; nothing to compare here.
		return client.IgnoreNotFound(err)
	}
	if sentinel.Spec.Distributed {
		return fmt.Errorf("redis %s/%s is not distributed but RedisSentinel %s/%s is; both must be distributed or neither",
			redis.Namespace, redis.Name, sentinel.Namespace, sentinel.Name)
	}
	return nil
}

func (w RedisSentinelCustomWebhook) validateDistributedSentinel(sentinel *dbapi.RedisSentinel) error {
	if !sentinel.Spec.Distributed || sentinel.DeletionTimestamp != nil {
		return nil
	}
	pp, err := getPlacementPolicy(w.DefaultClient, "redis sentinel", sentinel.Spec.PodTemplate.Spec.PodPlacementPolicy)
	if err != nil {
		return err
	}
	_, err = validateDistributedSentinelPlacement(sentinel, pp)
	return err
}

// validateDistributedImmutable rejects turning distributed mode on or off: a single
// cluster database and a per data center one have different PetSets, Services and
// storage, so one can not be converted into the other in place.
func validateDistributedImmutable(kind string, oldDistributed, newDistributed bool) error {
	if oldDistributed != newDistributed {
		return fmt.Errorf("'spec.distributed' of a %s can not be changed", kind)
	}
	return nil
}
