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

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	psapi "kubeops.dev/petset/apis/apps/v1"
)

// A PlacementPolicy in the failoverGroupRef shape decodes with an empty trigger into the vendored
// petset types. It must not block a DC-DR MariaDB (lab 2026-11-15: every update was refused with
// "trigger.scope must be Global or Group").
func TestValidateDCDRMariaDBFailoverGroupRefShape(t *testing.T) {
	db := &dbapi.MariaDB{ObjectMeta: metav1.ObjectMeta{Name: "md", Namespace: "demo", Annotations: map[string]string{dbapi.DCDREnabledAnnotation: "true"}}}
	db.Spec.Distributed = true
	db.Spec.Replicas = ptr.To[int32](6)
	db.Spec.Topology = &dbapi.MariaDBTopology{Mode: ptrMode(dbapi.MariaDBModeGaleraCluster)}
	db.Spec.PodTemplate.Spec.PodPlacementPolicy = &core.LocalObjectReference{Name: "md"}
	pp := &psapi.PlacementPolicy{ObjectMeta: metav1.ObjectMeta{Name: "md"}}
	pp.Spec.ClusterSpreadConstraint = &psapi.ClusterSpreadConstraint{
		DistributionRules: []psapi.DistributionRule{
			{ClusterName: "spoke-1", ReplicaIndices: []int32{0, 1, 2}, Role: psapi.DCRoleMember},
			{ClusterName: "spoke-2", ReplicaIndices: []int32{3, 4, 5}, Role: psapi.DCRoleMember},
			{ClusterName: "hub", Role: psapi.DCRoleArbiter},
		},
		FailoverPolicy: &psapi.FailoverPolicy{Mode: psapi.FailoverModeTwoDC},
	}
	if err := validateDCDRMariaDB(db, pp); err != nil {
		t.Fatalf("failoverGroupRef-shaped policy refused: %v", err)
	}
	pp.Spec.ClusterSpreadConstraint.FailoverPolicy = nil
	if err := validateDCDRMariaDB(db, pp); err == nil {
		t.Error("a policy without failoverPolicy must still be refused")
	}
}

func ptrMode(m dbapi.MariaDBMode) *dbapi.MariaDBMode { return &m }

// Adding or removing the DC-DR annotation on a live database would switch its layout, so it is
// refused in both directions; other updates of a DC-DR database are not affected by this check.
func TestDCDRAnnotationImmutable(t *testing.T) {
	dcdr := map[string]string{dbapi.DCDREnabledAnnotation: "true"}

	oldMy := &dbapi.MySQL{ObjectMeta: metav1.ObjectMeta{Name: "my", Namespace: "demo", Annotations: dcdr}}
	oldMy.Spec.Distributed = true
	newMy := oldMy.DeepCopy()
	newMy.Annotations = nil
	if err := validateUpdate(newMy, oldMy); err == nil {
		t.Error("mysql: removing the DC-DR annotation must be refused")
	}
	if err := validateUpdate(oldMy, newMy); err == nil {
		t.Error("mysql: adding the DC-DR annotation must be refused")
	}
	same := oldMy.DeepCopy()
	same.Annotations = map[string]string{dbapi.DCDREnabledAnnotation: "true", "x": "y"}
	if err := validateUpdate(same, oldMy); err != nil {
		t.Errorf("mysql: an unrelated annotation change was refused: %v", err)
	}

	w := MariaDBCustomWebhook{}
	oldMd := &dbapi.MariaDB{ObjectMeta: metav1.ObjectMeta{Name: "md", Namespace: "demo"}}
	oldMd.Spec.Distributed = true // a stretched Galera cluster
	newMd := oldMd.DeepCopy()
	newMd.Annotations = dcdr
	if err := w.validateUpdate(newMd, oldMd); err == nil {
		t.Error("mariadb: adding the DC-DR annotation to a stretched Galera cluster must be refused")
	}
	if err := w.validateUpdate(oldMd, newMd); err == nil {
		t.Error("mariadb: removing the DC-DR annotation must be refused")
	}
}
