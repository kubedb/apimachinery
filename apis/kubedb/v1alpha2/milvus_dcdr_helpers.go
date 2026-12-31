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
	"fmt"
	"strings"
	"time"

	"kubedb.dev/apimachinery/apis/kubedb"

	meta_util "kmodules.xyz/client-go/meta"
)

const (
	// MilvusDCDRClusterNameLabel is the OCM spoke cluster (data center) label on the pods of a per
	// data center PetSet.
	MilvusDCDRClusterNameLabel = "open-cluster-management.io/cluster-name"
	// MilvusDCDRActiveLabel marks the proxy (or standalone) pods of the active data center.
	MilvusDCDRActiveLabel = "dr.kubedb.com/active"

	MilvusDCDRSwitchoverToAnnotation           = "dr.kubedb.com/switchover-to"
	MilvusDCDRSwitchoverAbortAnnotation        = "dr.kubedb.com/switchover-abort"
	MilvusDCDRSwitchoverTimeoutAnnotation      = "dr.kubedb.com/switchover-timeout"
	MilvusDCDRSwitchoverStartedAnnotation      = "dr.kubedb.com/switchover-started"
	MilvusDCDRSwitchoverDrainedAnnotation      = "dr.kubedb.com/switchover-drained"
	MilvusDCDRAcceptFailoverDataLossAnnotation = "dr.kubedb.com/accept-failover-data-loss"
	MilvusDCDRAcceptRebuildDataLossAnnotation  = "dr.kubedb.com/accept-rebuild-data-loss"
	MilvusDCDRRebuildHoldAnnotation            = "dr.kubedb.com/rebuild-hold"
	// MilvusDCDRSwitchoverMaxLagSecondsAnnotation is the largest lag, in seconds, the target of a
	// switchover may have for the active data center to be quiesced. Default: DCDRMaxFailoverLagSeconds.
	// No write is lost whatever its value: the old primary demotes itself through its WAL.
	MilvusDCDRSwitchoverMaxLagSecondsAnnotation = "dr.kubedb.com/switchover-max-lag-seconds"
	// MilvusDCDRReseedAnnotation asks for a rebuild of the named standby data center from the active one,
	// for a standby that cannot follow it any more. It is removed when the rebuild is done. ClickHouse,
	// Elasticsearch and RabbitMQ use the same annotation.
	MilvusDCDRReseedAnnotation = "dr.kubedb.com/reseed"
	// MilvusDCDRStoppedDCAnnotation lists data centers whose Milvus PetSets the operator keeps at zero
	// replicas (comma separated).
	MilvusDCDRStoppedDCAnnotation = "dr.kubedb.com/stopped-dc"
	// MilvusDCDRStoppedCDCAnnotation lists data centers whose CDC the operator keeps at zero replicas,
	// so a seed runs before replication starts.
	MilvusDCDRStoppedCDCAnnotation = "dr.kubedb.com/stopped-cdc"

	// MilvusDCDRMinVersion is the first Milvus release whose CDC supports switchover and force promote.
	MilvusDCDRMinVersion = "2.6.16"
	// MilvusDCDRDMLChannelNum is rootCoord.dmlChannelNum of every data center.
	MilvusDCDRDMLChannelNum = 16
	// MilvusDCDRReplicationUser is the Milvus user CDC connects to the peer data centers with.
	MilvusDCDRReplicationUser = "kubedb_cdc"
	// MilvusDCDRDefaultMaxFailoverLagSeconds is the default of MaxFailoverLagSeconds.
	MilvusDCDRDefaultMaxFailoverLagSeconds = int64(30)
	// MilvusDCDRDefaultSwitchoverTimeout is the default of the switchover-timeout annotation.
	MilvusDCDRDefaultSwitchoverTimeout = 10 * time.Minute

	// MilvusDCDRCDCContainerName is the CDC container of the per data center CDC pod.
	MilvusDCDRCDCContainerName = "cdc"
	// MilvusDCDRAgentContainerName is the container, and the role, of the fence agent pods of releases
	// before the coordinator sidecar.
	MilvusDCDRAgentContainerName = "dcdr-agent"
	// MilvusDCDRCoordinatorContainerName is the coordinator sidecar of the mixcoord (Distributed)
	// or standalone pods of a data center: it fences, promotes and measures lag in that data center.
	MilvusDCDRCoordinatorContainerName = "milvus-coordinator"
	// MilvusDCDRStateConfigMapSuffix names the ConfigMap <db>-dcdr-state that the coordinator of a
	// data center keeps its role, lag evidence and promotion record in, in that data center.
	MilvusDCDRStateConfigMapSuffix = "dcdr-state"
	// MilvusDCDRRoleChangedAtAnnotation is touched on the ServiceExports of a Milvus when the
	// active data center changes, so KubeSlice re-reads them at once.
	MilvusDCDRRoleChangedAtAnnotation = "dcdr.kubedb.com/role-changed-at"
)

// Environment of the coordinator sidecar, the same names as the other KubeDB DC-DR coordinators.
const (
	MilvusDCDREnvEnabled   = "DC_DR_ENABLED"
	MilvusDCDREnvDCName    = "DC_NAME"
	MilvusDCDREnvNamespace = "DC_DR_NAMESPACE"
	MilvusDCDREnvMarker    = "DC_DR_MARKER"
)

// IsDCDR reports whether this Milvus is deployed for cross data center disaster recovery.
func (m *Milvus) IsDCDR() bool {
	return m.Spec.Distributed
}

// ExternalMode is the TLS mode of the client port, Disabled when it is not set.
func (t *MilvusTLSConfig) ExternalMode() TLSMode {
	if t == nil || t.External == nil || t.External.Mode == "" {
		return TLSModeDisabled
	}
	return t.External.Mode
}

// InternalMode is the TLS mode between the Milvus components, Disabled when it is not set.
func (t *MilvusTLSConfig) InternalMode() TLSMode {
	if t == nil || t.Internal == nil || t.Internal.Mode == "" {
		return TLSModeDisabled
	}
	return t.Internal.Mode
}

// DCDRDataCenter returns the storage spec of one data center, or nil.
func (m *Milvus) DCDRDataCenter(dc string) *MilvusDataCenterSpec {
	if m.Spec.DisasterRecovery == nil {
		return nil
	}
	for i := range m.Spec.DisasterRecovery.DataCenters {
		if m.Spec.DisasterRecovery.DataCenters[i].Name == dc {
			return &m.Spec.DisasterRecovery.DataCenters[i]
		}
	}
	return nil
}

// DCDRDataCenterNames returns the data centers in spec order.
func (m *Milvus) DCDRDataCenterNames() []string {
	if m.Spec.DisasterRecovery == nil {
		return nil
	}
	names := make([]string, 0, len(m.Spec.DisasterRecovery.DataCenters))
	for _, dc := range m.Spec.DisasterRecovery.DataCenters {
		names = append(names, dc.Name)
	}
	return names
}

// DCDRSharedObjectStorage reports whether a data center uses spec.objectStorage, under the root
// path <rootPath>/<dc>, instead of its own object storage.
func (m *Milvus) DCDRSharedObjectStorage(dc string) bool {
	spec := m.DCDRDataCenter(dc)
	return spec != nil && spec.ObjectStorage == nil && m.Spec.ObjectStorage != nil
}

// ForDataCenter returns a copy of this Milvus whose meta and object storage are those of one data
// center.
func (m *Milvus) ForDataCenter(dc string) (*Milvus, error) {
	spec := m.DCDRDataCenter(dc)
	if spec == nil {
		return nil, fmt.Errorf("data center %q is not listed in spec.disasterRecovery.dataCenters of Milvus %s/%s", dc, m.Namespace, m.Name)
	}
	out := m.DeepCopy()
	out.Spec.MetaStorage = spec.MetaStorage.DeepCopy()
	if spec.ObjectStorage != nil {
		out.Spec.ObjectStorage = spec.ObjectStorage.DeepCopy()
	}
	return out, nil
}

// DCDRClusterID is the Milvus cluster id (msgChannel.chanNamePrefix.cluster) of one data center.
func (m *Milvus) DCDRClusterID(dc string) string {
	return sanitizeClusterID(m.Name + "-" + dc)
}

func sanitizeClusterID(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return b.String()
}

// DCDRPchannels returns the physical channel names of one data center.
func (m *Milvus) DCDRPchannels(dc string) []string {
	out := make([]string, MilvusDCDRDMLChannelNum)
	for i := range out {
		out[i] = fmt.Sprintf("%s-rootcoord-dml_%d", m.DCDRClusterID(dc), i)
	}
	return out
}

// DCDRPetSetName is the PetSet of one role in one data center: <db>-<dc>-<role>[-<group>], or
// <db>-<dc> for a Standalone Milvus.
func (m *Milvus) DCDRPetSetName(dc string, nodeRole MilvusNodeRoleType, groupName string) string {
	name := meta_util.NameWithSuffix(m.OffshootName(), dc)
	if nodeRole != "" {
		name = meta_util.NameWithSuffix(name, string(nodeRole))
	}
	if groupName != "" {
		name = meta_util.NameWithSuffix(name, groupName)
	}
	return name
}

// DCDRCDCPetSetName is the CDC PetSet of one data center.
func (m *Milvus) DCDRCDCPetSetName(dc string) string {
	return m.DCDRPetSetName(dc, MilvusNodeRoleCDC, "")
}

// DCDRServiceName is the Service that reaches one data center's proxies, whatever its role.
func (m *Milvus) DCDRServiceName(dc string) string {
	return meta_util.NameWithSuffix(m.OffshootName(), dc)
}

// DCDRCertificateDNSNames are the names the server certificate of a DC-DR Milvus needs besides
// those of a normal one: clients and CDC reach <db> and every <db>-<dc> over the slice. The data
// centers cannot be changed, so the list never does either.
func (m *Milvus) DCDRCertificateDNSNames() []string {
	dcs := m.DCDRDataCenterNames()
	services := make([]string, 0, 1+len(dcs))
	services = append(services, m.ServiceName())
	for _, dc := range dcs {
		services = append(services, m.DCDRServiceName(dc))
	}
	names := make([]string, 0, 4*len(services))
	for _, svc := range services {
		name := svc + "." + m.Namespace + ".svc"
		names = append(names, svc, name, name+".cluster.local", name+"."+kubedb.KubeSliceDomainSuffix)
	}
	return names
}

// DCDRMetricsServiceName is the export that reaches the metrics port of every pod of one data center.
func (m *Milvus) DCDRMetricsServiceName(dc string) string {
	return meta_util.NameWithSuffix(m.DCDRServiceName(dc), "metrics")
}

// DCDRServiceAddress is the cross cluster address of one data center's proxies.
func (m *Milvus) DCDRServiceAddress(dc string) string {
	return fmt.Sprintf("%s.%s.svc.%s:%d", m.DCDRServiceName(dc), m.Namespace, kubedb.KubeSliceDomainSuffix, kubedb.MilvusGrpcPort)
}

// DCDRClientAddress is the cross cluster address clients use; it resolves to the active data
// center.
func (m *Milvus) DCDRClientAddress() string {
	return fmt.Sprintf("%s.%s.svc.%s:%d", m.ServiceName(), m.Namespace, kubedb.KubeSliceDomainSuffix, kubedb.MilvusGrpcPort)
}

// DCDRConfigSecretName is the rendered milvus.yaml of one data center.
func (m *Milvus) DCDRConfigSecretName(dc string) string {
	return meta_util.NameWithSuffix(m.ConfigSecretName(), dc)
}

// DCDRReplicationAuthSecretName holds the password of MilvusDCDRReplicationUser.
func (m *Milvus) DCDRReplicationAuthSecretName() string {
	return meta_util.NameWithSuffix(m.OffshootName(), "replication-auth")
}

// DCDRAgentConfigSecretName holds the peer list the fence agent of one data center demotes with.
func (m *Milvus) DCDRAgentConfigSecretName(dc string) string {
	return meta_util.NameWithSuffix(m.DCDRCDCPetSetName(dc), "agent")
}

// DCDRMaxFailoverLagSeconds returns MaxFailoverLagSeconds or its default.
func (m *Milvus) DCDRMaxFailoverLagSeconds() int64 {
	if m.Spec.DisasterRecovery != nil && m.Spec.DisasterRecovery.MaxFailoverLagSeconds != nil {
		return *m.Spec.DisasterRecovery.MaxFailoverLagSeconds
	}
	return MilvusDCDRDefaultMaxFailoverLagSeconds
}

// DCDRMaxRebuildLossSeconds returns MaxRebuildLossSeconds or its default, 0.
func (m *Milvus) DCDRMaxRebuildLossSeconds() int64 {
	if m.Spec.DisasterRecovery != nil && m.Spec.DisasterRecovery.MaxRebuildLossSeconds != nil {
		return *m.Spec.DisasterRecovery.MaxRebuildLossSeconds
	}
	return 0
}

// DCDRStateConfigMapName is the ConfigMap the coordinator of each data center records its state
// in, in the Milvus namespace of that data center.
func (m *Milvus) DCDRStateConfigMapName() string {
	return meta_util.NameWithSuffix(m.OffshootName(), MilvusDCDRStateConfigMapSuffix)
}

// DCDRAcceptFailoverConfigMapName is the ConfigMap, in the marker namespace of the surviving data
// center, whose presence lets its coordinator promote without evidence that it was caught up. The hub creates it
// from the dr.kubedb.com/accept-failover-data-loss annotation; with the hub down a human creates it.
func (m *Milvus) DCDRAcceptFailoverConfigMapName() string {
	return fmt.Sprintf("accept-failover-%s-%s", m.Namespace, m.Name)
}

// DCDRSwitchoverAbortRequested reports whether a switchover abort is requested: the annotation is
// matched by presence, whatever its value.
func (m *Milvus) DCDRSwitchoverAbortRequested() bool {
	_, ok := m.GetAnnotations()[MilvusDCDRSwitchoverAbortAnnotation]
	return ok
}

// DCDRStopped reports whether the annotation (MilvusDCDRStoppedDCAnnotation or
// MilvusDCDRStoppedCDCAnnotation) lists the data center.
func (m *Milvus) DCDRStopped(annotation, dc string) bool {
	for _, v := range strings.Split(m.GetAnnotations()[annotation], ",") {
		if strings.TrimSpace(v) == dc {
			return true
		}
	}
	return false
}

// DCDRStatusFor returns the status entry of one data center, or nil.
func (s *MilvusDisasterRecoveryStatus) DCDRStatusFor(dc string) *MilvusDCStatus {
	if s == nil {
		return nil
	}
	for i := range s.DataCenters {
		if s.DataCenters[i].ClusterName == dc {
			return &s.DataCenters[i]
		}
	}
	return nil
}
