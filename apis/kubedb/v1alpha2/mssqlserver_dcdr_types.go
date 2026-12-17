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
	"fmt"
	"regexp"
	"strings"
	"time"

	v1 "kubedb.dev/apimachinery/apis/kubedb/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	meta_util "kmodules.xyz/client-go/meta"
)

// MSSQLServer cross data center disaster recovery (DC-DR).
//
// A DC-DR MSSQLServer runs one Availability Group per data center, each in its own PetSet
// (<db>-<dc>) on its own OCM managed cluster, and joins them with one distributed Availability
// Group. The data center that may accept writes is decided outside the database by the
// dr-controlplane primary-DC Lease; the mssql-coordinator of every data center reads it from a
// local marker ConfigMap and fails closed.
//
// The hub keeps the MSSQLServer, the PetSets and the certificates. Everything a spoke needs is
// delivered through ManifestWorks, including a ConfigMap (DCDRConfigName) that carries the facts the
// coordinator would otherwise read from the MSSQLServer object (MSSQLServerDCDRConfig).

const (
	// MSSQLServerDCDRLocalRoleLabel is the role of a pod in the Availability Group of its own data
	// center: "primary" or "secondary". The coordinator sets it on every pod. kubedb.com/role is
	// "primary" only on the pod that accepts writes (the primary of the active data center); the
	// primary of a standby data center forwards the distributed Availability Group to its secondaries
	// and is "secondary" there, but "primary" here.
	MSSQLServerDCDRLocalRoleLabel = "dr.kubedb.com/local-role"

	// MSSQLServerDCDRAcceptFailoverDataLossAnnotation names the data center a human allows to take
	// over although its last known lag is over spec.disasterRecovery.bestEffortCrossDCLagBytes, or
	// unknown. The operator relays it to the coordinators (MSSQLServerDCDRConfig).
	MSSQLServerDCDRAcceptFailoverDataLossAnnotation = "dr.kubedb.com/accept-failover-data-loss"

	// MSSQLServerDCDRConfigKey is the key of DCDRConfigName that holds MSSQLServerDCDRConfig as JSON.
	MSSQLServerDCDRConfigKey = "config.json"

	// MSSQLServerDCDRFailoverNamespace is the namespace of the primary-DC Leases on the hub and of the
	// marker ConfigMaps in the spokes.
	MSSQLServerDCDRFailoverNamespace = "dc-failover"
	// MSSQLServerDCDRDefaultMarkerName is the primary-DC Lease and marker of the global scope.
	MSSQLServerDCDRDefaultMarkerName = "primary-dc"

	// Environment of the mssql, mssql-coordinator and exporter containers of a DC-DR PetSet.
	EnvMSSQLDCDREnabled    = "DC_DR_ENABLED"
	EnvMSSQLDCName         = "DC_NAME"
	EnvMSSQLDCDRConfig     = "DC_DR_CONFIG"
	EnvMSSQLDCDRPetSetName = "DC_DR_PETSET_NAME"
	EnvMSSQLDCDRAGName     = "DC_DR_AG_NAME"

	// MSSQLServerDCDRMaxReplicasPerDC is the most replicas an Availability Group of one data center
	// can have (one primary and eight secondaries).
	MSSQLServerDCDRMaxReplicasPerDC = 9
	// MSSQLServerDCDRDataCenters is the number of member data centers: a distributed Availability
	// Group joins exactly two Availability Groups.
	MSSQLServerDCDRDataCenters = 2
)

// MSSQLServerDCDRSpec holds the DC-DR options of a distributed MSSQLServer.
type MSSQLServerDCDRSpec struct {
	// BestEffortCrossDCLagBytes is the largest cross data center lag, the log the active data center
	// has not sent to a standby data center yet (log_send_queue_size of the distributed Availability
	// Group), at which the standby data center counts as protecting the database, and at which it may
	// take over in an unplanned failover without the dr.kubedb.com/accept-failover-data-loss
	// annotation. A data center whose last lag is over the budget, or unknown, does not promote itself
	// and the database stays down until a human accepts the loss. Unset means no budget: the data
	// center named by the primary-DC Lease always takes over. 0 demands a fully caught up survivor.
	// +optional
	// +kubebuilder:validation:Minimum=0
	BestEffortCrossDCLagBytes *int64 `json:"bestEffortCrossDCLagBytes,omitempty"`
}

// MSSQLServerDisasterRecoveryStatus reports the per data center DC-DR view of a distributed
// MSSQLServer.
//
// Protected reports whether a standby data center receives the distributed Availability Group within
// the lag budget, as of a fresh observation.
type MSSQLServerDisasterRecoveryStatus struct {
	v1.DisasterRecoveryCommonStatus `json:",inline"`

	// DataCenters is the per data center view, one entry per Member data center.
	// +optional
	DataCenters []MSSQLServerDCStatus `json:"dataCenters,omitempty"`
}

// MSSQLServerDCStatus is one data center's view inside a distributed MSSQLServer.
type MSSQLServerDCStatus struct {
	// ClusterName is the data center, named by its OCM managed cluster (the clusterName of its
	// PlacementPolicy distributionRule).
	ClusterName string `json:"clusterName"`

	// Role is Member.
	// +optional
	Role string `json:"role,omitempty"`

	// AvailabilityGroup is the Availability Group of this data center.
	// +optional
	AvailabilityGroup string `json:"availabilityGroup,omitempty"`

	// Primary is the primary pod of this data center's Availability Group: the writable primary in the
	// active data center, the forwarder of the distributed Availability Group in a standby data center.
	// +optional
	Primary string `json:"primary,omitempty"`

	// DistributedAGRole is the role of this data center's Availability Group in the distributed
	// Availability Group: PRIMARY, SECONDARY, or empty when it has not joined.
	// +optional
	DistributedAGRole string `json:"distributedAGRole,omitempty"`

	// Writable is true when Primary was observed to be the primary of the distributed Availability
	// Group, which is the only replica that accepts writes.
	// +optional
	Writable bool `json:"writable,omitempty"`

	// WritableObservedAt is when Writable was last established by probing Primary.
	// +optional
	WritableObservedAt *metav1.Time `json:"writableObservedAt,omitempty"`

	// SynchronizationState is the least synchronized state of this data center's databases in the
	// distributed Availability Group, as the active data center sees it: SYNCHRONIZING,
	// NOT SYNCHRONIZING, REVERTING, INITIALIZING, or None for the active data center.
	// +optional
	SynchronizationState string `json:"synchronizationState,omitempty"`

	// LagBytes is how much log the active data center has not sent to this data center yet, summed
	// over the databases (log_send_queue_size).
	// +optional
	LagBytes *int64 `json:"lagBytes,omitempty"`

	// LagObservedAt is when LagBytes was last measured.
	// +optional
	LagObservedAt *metav1.Time `json:"lagObservedAt,omitempty"`

	// NotReadyPods names the pods of this data center that do not answer or are not part of its
	// Availability Group.
	// +optional
	NotReadyPods []string `json:"notReadyPods,omitempty"`

	// Healthy is true when every pod of this data center answers and is part of its Availability Group.
	// +optional
	Healthy bool `json:"healthy,omitempty"`
}

// MSSQLServerWritableObservationTTL is how long a MSSQLServerDCStatus.WritableObservedAt stamp stays
// usable as evidence.
const MSSQLServerWritableObservationTTL = 5 * time.Minute

// WritablePrimaryConfirmed reports whether this data center is positively observed, recently, to
// hold the writable primary.
func (d *MSSQLServerDCStatus) WritablePrimaryConfirmed(now time.Time) bool {
	if d == nil || !d.Writable || d.Primary == "" || d.WritableObservedAt == nil {
		return false
	}
	return now.Sub(d.WritableObservedAt.Time) <= MSSQLServerWritableObservationTTL
}

// IsDCDRDistributed reports whether this MSSQLServer is a cross data center disaster recovery
// deployment: a distributed database opted in with the dr.kubedb.com/enabled annotation.
func (m *MSSQLServer) IsDCDRDistributed() bool {
	return m.Spec.Distributed && m.Annotations[v1.DCDREnabledAnnotation] == "true"
}

// DCDRPlacementPolicyName is the PlacementPolicy that places a DC-DR MSSQLServer: the one named in
// its pod template.
func (m *MSSQLServer) DCDRPlacementPolicyName() string {
	if m.Spec.PodTemplate != nil && m.Spec.PodTemplate.Spec.PodPlacementPolicy != nil {
		return m.Spec.PodTemplate.Spec.PodPlacementPolicy.Name
	}
	return ""
}

// PetSetNameForDC is the PetSet that runs the Availability Group of data center dc.
func (m *MSSQLServer) PetSetNameForDC(dc string) string {
	return meta_util.NameWithSuffix(m.OffshootName(), dc)
}

// GoverningServiceNameForDC is the headless Service of the PetSet of data center dc. It selects the
// pods of that data center only, so peer DNS stays inside the data center.
func (m *MSSQLServer) GoverningServiceNameForDC(dc string) string {
	return meta_util.NameWithSuffix(m.PetSetNameForDC(dc), "pods")
}

// PrimaryServiceNameForDC selects the primary of the Availability Group of data center dc (by
// MSSQLServerDCDRLocalRoleLabel). It is exported across the slice and is the LISTENER_URL of that
// Availability Group in the distributed Availability Group, so a failover inside the data center
// needs no change to the distributed Availability Group.
func (m *MSSQLServer) PrimaryServiceNameForDC(dc string) string {
	return m.PetSetNameForDC(dc)
}

// DCDRConfigName is the ConfigMap delivered to every data center that holds MSSQLServerDCDRConfig.
func (m *MSSQLServer) DCDRConfigName() string {
	return meta_util.NameWithSuffix(m.OffshootName(), "dcdr")
}

var mssqlAGNameUnsafe = regexp.MustCompile(`[^a-zA-Z0-9]+`)

// AvailabilityGroupNameForDC is the Availability Group of data center dc. Every data center has its
// own, because the distributed Availability Group joins two Availability Groups of different names.
func (m *MSSQLServer) AvailabilityGroupNameForDC(dc string) string {
	return m.AvailabilityGroupName() + mssqlAGNameUnsafe.ReplaceAllString(dc, "")
}

// DCDRDistributedAGName is the distributed Availability Group that joins the data centers.
func (m *MSSQLServer) DCDRDistributedAGName() string {
	return m.AvailabilityGroupName() + "dag"
}

// DCDRPrimaryServiceSliceHost is the cross cluster (KubeSlice) name of PrimaryServiceNameForDC.
func (m *MSSQLServer) DCDRPrimaryServiceSliceHost(dc, sliceDomain string) string {
	return fmt.Sprintf("%s.%s.svc.%s", m.PrimaryServiceNameForDC(dc), m.Namespace, sliceDomain)
}

// DCDRPodSliceHost is the cross cluster (KubeSlice) name of one pod of data center dc, published by
// its per-pod ServiceExport.
func (m *MSSQLServer) DCDRPodSliceHost(dc, pod, sliceDomain string) string {
	return fmt.Sprintf("%s.%s.%s.svc.%s", pod, m.GoverningServiceNameForDC(dc), m.Namespace, sliceDomain)
}

// DCDRBestEffortCrossDCLagBytes returns spec.disasterRecovery.bestEffortCrossDCLagBytes, nil when unset.
func (m *MSSQLServer) DCDRBestEffortCrossDCLagBytes() *int64 {
	if m.Spec.DisasterRecovery == nil {
		return nil
	}
	return m.Spec.DisasterRecovery.BestEffortCrossDCLagBytes
}

// ValidateDCDR checks the DC-DR constraints that need only the object and the Member data centers of
// its placement.
func (m *MSSQLServer) ValidateDCDR(dataCenters []string) error {
	if !m.IsDCDRDistributed() {
		return nil
	}
	if !m.IsAvailabilityGroup() {
		return fmt.Errorf("DC-DR requires spec.topology.mode=%s", MSSQLServerModeAvailabilityGroup)
	}
	if m.Spec.Arbiter != nil {
		return fmt.Errorf("DC-DR does not support spec.arbiter: give every data center an odd number of replicas")
	}
	if IsVirtualAuthSecretReferred(m.Spec.AuthSecret) {
		return fmt.Errorf("DC-DR does not support a virtual auth secret")
	}
	if m.DCDRPlacementPolicyName() == "" {
		return fmt.Errorf("DC-DR requires spec.podTemplate.spec.podPlacementPolicy")
	}
	// A SQL Server distributed Availability Group joins exactly two Availability Groups.
	if len(dataCenters) != MSSQLServerDCDRDataCenters {
		return fmt.Errorf("DC-DR needs exactly %d member data centers with replicas, got %d", MSSQLServerDCDRDataCenters, len(dataCenters))
	}
	seen := map[string]string{}
	for _, dc := range dataCenters {
		// the coordinator runs a pod as an arbiter when its host name contains "arbiter"
		if strings.Contains(strings.ToLower(m.PetSetNameForDC(dc)), "arbiter") {
			return fmt.Errorf("data center %q: the name of the database or the data center must not contain \"arbiter\"", dc)
		}
		ag := strings.ToLower(m.AvailabilityGroupNameForDC(dc))
		if prev, ok := seen[ag]; ok {
			if prev == dc {
				return fmt.Errorf("data center %q is listed twice in the placement", dc)
			}
			return fmt.Errorf("data centers %q and %q give the same Availability Group name %q", prev, dc, ag)
		}
		seen[ag] = dc
	}
	return nil
}

// MSSQLServerDCDRDataCenter is a Member data center of a DC-DR placement and the database ordinals
// (PlacementPolicy replicaIndices) it holds.
// +k8s:deepcopy-gen=false
// +k8s:openapi-gen=false
type MSSQLServerDCDRDataCenter struct {
	Name     string
	Ordinals []int32
}

// MSSQLServerDCDRReplicasPerDC returns the Availability Group size of every Member data center for a
// database of `replicas` replicas: the number of its ordinals below replicas.
func MSSQLServerDCDRReplicasPerDC(dataCenters []MSSQLServerDCDRDataCenter, replicas int32) (map[string]int32, error) {
	owner := map[int32]string{}
	sizes := map[string]int32{}
	for _, dc := range dataCenters {
		sizes[dc.Name] += 0
		for _, o := range dc.Ordinals {
			if prev, ok := owner[o]; ok {
				return nil, fmt.Errorf("replica index %d is placed in both %q and %q", o, prev, dc.Name)
			}
			owner[o] = dc.Name
			if o < replicas {
				sizes[dc.Name]++
			}
		}
	}
	for o := int32(0); o < replicas; o++ {
		if _, ok := owner[o]; !ok {
			return nil, fmt.Errorf("replica index %d (of spec.replicas=%d) is not placed in any data center", o, replicas)
		}
	}
	return sizes, nil
}

// ValidateMSSQLServerDCDRReplicasPerDC checks the per data center Availability Group sizes. Each runs
// its own raft group without an arbiter, so it needs an odd size: 1 (a DR data center without HA) or
// 3 to MSSQLServerDCDRMaxReplicasPerDC.
func ValidateMSSQLServerDCDRReplicasPerDC(sizes map[string]int32) error {
	for dc, n := range sizes {
		switch {
		case n == 0:
			return fmt.Errorf("data center %q has no replica below spec.replicas", dc)
		case n%2 == 0:
			return fmt.Errorf("data center %q would have %d replicas: each data center runs its own leader election without an arbiter, use an odd number", dc, n)
		case n > MSSQLServerDCDRMaxReplicasPerDC:
			return fmt.Errorf("data center %q would have %d replicas, the most an Availability Group can have is %d", dc, n, MSSQLServerDCDRMaxReplicasPerDC)
		}
	}
	return nil
}

// MSSQLServerDCDRConfig is what the coordinators of a DC-DR MSSQLServer read from DCDRConfigName in
// their own cluster, where neither the MSSQLServer nor the PetSets exist. The operator writes it on
// every reconcile, so a change reaches the coordinators without a restart.
// +k8s:deepcopy-gen=false
// +k8s:openapi-gen=false
type MSSQLServerDCDRConfig struct {
	// Database is the MSSQLServer as the operator last reconciled it (metadata and spec, no status).
	Database MSSQLServer `json:"database"`

	// DistributedAG is the name of the distributed Availability Group.
	DistributedAG string `json:"distributedAG"`

	// MarkerNamespace and MarkerName locate the marker ConfigMap the dr-controlplane agent projects
	// into every data center.
	MarkerNamespace string `json:"markerNamespace"`
	MarkerName      string `json:"markerName"`

	// DataCenters are the Member data centers, sorted by name.
	DataCenters []MSSQLServerDCDRConfigDataCenter `json:"dataCenters"`

	// LagBudgetBytes is spec.disasterRecovery.bestEffortCrossDCLagBytes.
	// +optional
	LagBudgetBytes *int64 `json:"lagBudgetBytes,omitempty"`

	// AcceptFailoverDataLoss is the data center named by the
	// dr.kubedb.com/accept-failover-data-loss annotation, if any.
	// +optional
	AcceptFailoverDataLoss string `json:"acceptFailoverDataLoss,omitempty"`
}

// MSSQLServerDCDRConfigDataCenter is one Member data center of MSSQLServerDCDRConfig.
// +k8s:deepcopy-gen=false
// +k8s:openapi-gen=false
type MSSQLServerDCDRConfigDataCenter struct {
	// Name is the data center (OCM managed cluster) name.
	Name string `json:"name"`
	// AvailabilityGroup is the Availability Group of the data center.
	AvailabilityGroup string `json:"availabilityGroup"`
	// PetSet is the PetSet of the data center; its pods are <petSet>-<ordinal>.
	PetSet string `json:"petSet"`
	// GoverningService is the headless Service of the data center's PetSet.
	GoverningService string `json:"governingService"`
	// Replicas is the size of the data center's Availability Group.
	Replicas int32 `json:"replicas"`
	// ListenerHost is the cross cluster name of the data center's primary Service; the
	// LISTENER_URL of its Availability Group is tcp://<ListenerHost>:5022.
	ListenerHost string `json:"listenerHost"`
}

// DataCenter returns the entry of data center dc.
func (c *MSSQLServerDCDRConfig) DataCenter(dc string) (*MSSQLServerDCDRConfigDataCenter, bool) {
	for i := range c.DataCenters {
		if c.DataCenters[i].Name == dc {
			return &c.DataCenters[i], true
		}
	}
	return nil, false
}
