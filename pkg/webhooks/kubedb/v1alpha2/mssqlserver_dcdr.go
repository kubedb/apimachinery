/*
Copyright AppsCode Inc. and Contributors

Licensed under the AppsCode Community License 1.0.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    https://github.com/appscode/licenses/raw/1.0.0/AppsCode-Community-1.0.0.md

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha2

import (
	"context"
	"fmt"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	psapi "kubeops.dev/petset/apis/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// validateDistributedMSSQLServer checks a distributed MSSQLServer against its PlacementPolicy. A
// distributed MSSQLServer is always a DC-DR one: every data center runs its own Availability Group
// and a distributed Availability Group joins them.
func (w *MSSQLServerCustomWebhook) validateDistributedMSSQLServer(ctx context.Context, db *olddbapi.MSSQLServer) error {
	if !db.Spec.Distributed || db.DeletionTimestamp != nil {
		return nil
	}
	if !db.IsDCDRDistributed() {
		return fmt.Errorf("a distributed mssqlserver needs the %s=true annotation", dbapi.DCDREnabledAnnotation)
	}
	name := db.DCDRPlacementPolicyName()
	if name == "" {
		return fmt.Errorf("spec.podTemplate.spec.podPlacementPolicy is required for distributed mssqlserver")
	}
	pp := psapi.PlacementPolicy{}
	if err := w.DefaultClient.Get(ctx, client.ObjectKey{Name: name}, &pp); err != nil {
		return err
	}
	return validateDCDRMSSQLServer(db, &pp)
}

// validateDCDRMSSQLServer checks a DC-DR MSSQLServer against its PlacementPolicy.
func validateDCDRMSSQLServer(db *olddbapi.MSSQLServer, pp *psapi.PlacementPolicy) error {
	csc := pp.Spec.ClusterSpreadConstraint
	if csc == nil {
		return fmt.Errorf("spec.clusterSpreadConstraint is required in PlacementPolicy %q for distributed mssqlserver", pp.Name)
	}
	if csc.FailoverPolicy == nil {
		return fmt.Errorf("PlacementPolicy %q must set clusterSpreadConstraint.failoverPolicy for distributed mssqlserver", pp.Name)
	}
	if csc.Slice.SliceName == "" {
		return fmt.Errorf("PlacementPolicy %q must set clusterSpreadConstraint.slice.sliceName: the data centers reach each other through KubeSlice", pp.Name)
	}
	var dataCenters []string
	var placed []olddbapi.MSSQLServerDCDRDataCenter
	for _, r := range csc.DistributionRules {
		if r.Role != "" && r.Role != psapi.DCRoleMember {
			if len(r.ReplicaIndices) > 0 {
				return fmt.Errorf("PlacementPolicy %q: %s data center %q must not run mssqlserver replicas", pp.Name, r.Role, r.ClusterName)
			}
			continue
		}
		dataCenters = append(dataCenters, r.ClusterName)
		placed = append(placed, olddbapi.MSSQLServerDCDRDataCenter{Name: r.ClusterName, Ordinals: r.ReplicaIndices})
	}
	if err := db.ValidateDCDR(dataCenters); err != nil {
		return err
	}
	sizes, err := olddbapi.MSSQLServerDCDRReplicasPerDC(placed, ptr.Deref(db.Spec.Replicas, 0))
	if err != nil {
		return fmt.Errorf("PlacementPolicy %q: %w", pp.Name, err)
	}
	if err := olddbapi.ValidateMSSQLServerDCDRReplicasPerDC(sizes); err != nil {
		return fmt.Errorf("PlacementPolicy %q: %w", pp.Name, err)
	}
	// Backup and restore of a DC-DR database are not supported yet: the log backups must follow the
	// data center that accepts writes.
	if db.Spec.Archiver != nil {
		return fmt.Errorf("spec.archiver is not supported for a distributed mssqlserver yet")
	}
	if db.Spec.Init != nil && db.Spec.Init.Archiver != nil {
		return fmt.Errorf("spec.init.archiver is not supported for a distributed mssqlserver yet")
	}
	return nil
}

// validateDCDRMSSQLServerUpdate rejects the changes a DC-DR MSSQLServer cannot take: the layout of
// every data center (PetSets, Availability Groups, Services) depends on them, and no ops request
// moves a DC-DR database between layouts yet.
func validateDCDRMSSQLServerUpdate(oldObj, newObj *olddbapi.MSSQLServer) field.ErrorList {
	var allErr field.ErrorList
	if oldObj.IsDCDRDistributed() != newObj.IsDCDRDistributed() || oldObj.Spec.Distributed != newObj.Spec.Distributed {
		allErr = append(allErr, field.Forbidden(field.NewPath("spec").Child("distributed"),
			fmt.Sprintf("spec.distributed and the %s annotation of a mssqlserver are immutable", dbapi.DCDREnabledAnnotation)))
	}
	if !oldObj.IsDCDRDistributed() {
		return allErr
	}
	if oldObj.DCDRPlacementPolicyName() != newObj.DCDRPlacementPolicyName() {
		allErr = append(allErr, field.Forbidden(field.NewPath("spec").Child("podTemplate").Child("spec").Child("podPlacementPolicy"),
			"the PlacementPolicy of a distributed mssqlserver is immutable"))
	}
	if ptr.Deref(oldObj.Spec.Replicas, 0) != ptr.Deref(newObj.Spec.Replicas, 0) {
		allErr = append(allErr, field.Forbidden(field.NewPath("spec").Child("replicas"),
			"spec.replicas of a distributed mssqlserver can not be changed yet"))
	}
	return allErr
}
