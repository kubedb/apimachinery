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
	"testing"

	apps "k8s.io/api/apps/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
	psapi "kubeops.dev/petset/apis/apps/v1"
	pslister "kubeops.dev/petset/client/listers/apps/v1"
)

func TestDistributedRedisClusterReplicasAreReady(t *testing.T) {
	db := &Redis{
		ObjectMeta: metav1.ObjectMeta{Name: "rd", Namespace: "demo"},
		Spec: RedisSpec{
			Mode:        RedisModeCluster,
			Distributed: true,
			Cluster:     &RedisClusterSpec{Shards: ptr.To[int32](2), Replicas: ptr.To[int32](2)},
		},
	}

	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	addReadyPetSets := func(dc string) {
		view := db.ForDataCenter(dc, 2, "")
		for shard := 0; shard < 2; shard++ {
			ps := &psapi.PetSet{
				ObjectMeta: metav1.ObjectMeta{Name: view.ShardPetSetNameForDC(dc, shard), Namespace: db.Namespace, Labels: view.OffshootLabels()},
				Spec:       psapi.PetSetSpec{Replicas: ptr.To[int32](2)},
				Status:     apps.StatefulSetStatus{ReadyReplicas: 2},
			}
			if err := indexer.Add(ps); err != nil {
				t.Fatal(err)
			}
		}
	}
	lister := pslister.NewPetSetLister(indexer)
	ready := func() bool {
		t.Helper()
		ok, _, err := db.ReplicasAreReady(lister)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	// Only the active data center is built, and the DR status is not written yet: the
	// two ready shard PetSets of one data center must not count as all of them.
	addReadyPetSets("dca")
	if ready() {
		t.Fatal("want not ready before the data center status is written")
	}

	// The status lists two data centers, so 2 shards x 2 data centers = 4 PetSets.
	db.Status.DisasterRecovery = &RedisDisasterRecoveryStatus{DataCenters: []RedisDCStatus{{ClusterName: "dca"}, {ClusterName: "dcb"}}}
	if ready() {
		t.Fatal("want not ready while the standby data center has no PetSets")
	}
	addReadyPetSets("dcb")
	if !ready() {
		t.Fatal("want ready with every shard PetSet of both data centers ready")
	}
}
