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
	"fmt"
	"slices"
	"sort"
	"strings"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	utilversion "k8s.io/apimachinery/pkg/util/version"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"
)

// MilvusDCDRSupportedOpsTypes are the ops request types with a DC-DR implementation, in the order
// they are listed to users.
var MilvusDCDRSupportedOpsTypes = []MilvusOpsRequestType{
	MilvusOpsRequestTypeRestart,
	MilvusOpsRequestTypeVerticalScaling,
	MilvusOpsRequestTypeHorizontalScaling,
	MilvusOpsRequestTypeReconfigure,
	MilvusOpsRequestTypeRotateAuth,
	MilvusOpsRequestTypeReconfigureTLS,
	MilvusOpsRequestTypeUpdateVersion,
	MilvusOpsRequestTypeVolumeExpansion,
}

// milvusDCDRNeverSupported are the types a DC-DR Milvus refuses by design, with the reason.
var milvusDCDRNeverSupported = map[MilvusOpsRequestType]string{
	MilvusOpsRequestTypeStorageMigration: "it moves the data through Jobs and PersistentVolumes of the hub cluster, " +
		"while the volumes of a DC-DR Milvus are in the spoke clusters",
}

// MilvusDCDROpsRefusal returns why a DC-DR Milvus cannot run this ops request, or "" when it can
// (or when the database is not DC-DR). It is meant for a request that has not started: a running
// one changes the spec these checks read.
func MilvusDCDROpsRefusal(db *olddbapi.Milvus, req *MilvusOpsRequest) string {
	if db == nil || req == nil || !db.IsDCDR() {
		return ""
	}
	t := req.Spec.Type
	if why, ok := milvusDCDRNeverSupported[t]; ok {
		return fmt.Sprintf("%s is not supported for a DC-DR Milvus: %s", t, why)
	}
	switch t {
	case MilvusOpsRequestTypeVerticalScaling:
		if vs := req.Spec.VerticalScaling; vs != nil && vs.Mode == VerticalScalingModeInPlace {
			return "VerticalScaling with mode InPlace is not supported for a DC-DR Milvus: the pods run in the spoke " +
				"clusters and can only be replaced, not resized, from the hub; use mode Restart"
		}
	case MilvusOpsRequestTypeVolumeExpansion:
		if ve := req.Spec.VolumeExpansion; ve != nil && ve.Mode == VolumeExpansionModeOffline {
			return "VolumeExpansion with mode Offline is not supported for a DC-DR Milvus: it recreates pods and " +
				"volumes in the hub cluster; use mode Online"
		}
	case MilvusOpsRequestTypeReconfigureTLS:
		if why := milvusDCDRTLSRefusal(db, req.Spec.TLS); why != "" {
			return why
		}
	case MilvusOpsRequestTypeHorizontalScaling:
		if !db.IsDistributed() {
			return "HorizontalScaling is not supported for a Standalone DC-DR Milvus: each data center runs one pod"
		}
		targets, err := MilvusDCDRScaleTargets(db, req.Spec.HorizontalScaling)
		if err != nil {
			return "HorizontalScaling of a DC-DR Milvus: " + err.Error()
		}
		var up, down bool
		for _, s := range targets {
			up = up || s.Desired > s.Current
			down = down || s.Desired < s.Current
		}
		if up && down {
			return "HorizontalScaling of a DC-DR Milvus cannot scale some node types up and others down at once: " +
				"use one request for each direction"
		}
	}
	if slices.Contains(MilvusDCDRSupportedOpsTypes, t) {
		return ""
	}
	names := make([]string, 0, len(MilvusDCDRSupportedOpsTypes))
	for _, s := range MilvusDCDRSupportedOpsTypes {
		names = append(names, string(s))
	}
	return fmt.Sprintf("%s is not supported for a DC-DR Milvus yet (supported: %s): its pods run in the spoke clusters",
		t, strings.Join(names, ", "))
}

func milvusDCDRTLSRefusal(db *olddbapi.Milvus, tls *MilvusTLSSpec) string {
	const both = "both data centers replicate to each other and cannot change at the same moment"
	if db.Spec.TLS == nil {
		return "ReconfigureTLS on a DC-DR Milvus without TLS is not supported: " + both + "; create the database with spec.tls"
	}
	if tls == nil {
		return ""
	}
	if tls.Remove {
		return "ReconfigureTLS with remove is not supported for a DC-DR Milvus: " + both
	}
	if ref := tls.IssuerRef; ref != nil {
		cur := db.Spec.TLS.IssuerRef
		if cur == nil || cur.Name != ref.Name || cur.Kind != ref.Kind || ptr.Deref(cur.APIGroup, "") != ptr.Deref(ref.APIGroup, "") {
			return "ReconfigureTLS cannot change the issuer of a DC-DR Milvus: during the restarts the data centers " +
				"would trust different certificate authorities and replication would stop"
		}
	}
	if (tls.External != nil && tls.External.Mode != tlsMode(db.Spec.TLS.External)) ||
		(tls.Internal != nil && tls.Internal.Mode != tlsMode(db.Spec.TLS.Internal)) {
		return "ReconfigureTLS cannot change the TLS mode of a DC-DR Milvus: " + both
	}
	return ""
}

func tlsMode(p *olddbapi.ProtocolTLSConfig) olddbapi.TLSMode {
	if p == nil || p.Mode == "" {
		return olddbapi.TLSModeDisabled
	}
	return p.Mode
}

// MilvusDCDRScaleTarget is one PetSet kind of a DC-DR Milvus and its replicas in every data center.
// +k8s:deepcopy-gen=false
// +k8s:openapi-gen=false
type MilvusDCDRScaleTarget struct {
	NodeType olddbapi.MilvusNodeRoleType
	// Group is the node group, or "" for the role's own PetSet.
	Group   string
	Current int32
	Desired int32
}

// MilvusDCDRScaleTargets lists what a HorizontalScaling request sets. Every data center runs the
// same number of pods.
func MilvusDCDRScaleTargets(db *olddbapi.Milvus, hs *MilvusHorizontalScalingSpec) ([]MilvusDCDRScaleTarget, error) {
	if hs == nil || hs.Topology == nil {
		return nil, fmt.Errorf("spec.horizontalScaling.topology is required")
	}
	if !db.IsDistributed() || db.Spec.Topology.Distributed == nil {
		return nil, fmt.Errorf("the Milvus is not in Distributed mode")
	}
	t := hs.Topology
	var out []MilvusDCDRScaleTarget
	for _, r := range []struct {
		role olddbapi.MilvusNodeRoleType
		want *int32
	}{
		{olddbapi.MilvusNodeRoleMixCoord, t.MixCoord},
		{olddbapi.MilvusNodeRoleDataNode, t.DataNode},
		{olddbapi.MilvusNodeRoleQueryNode, t.QueryNode},
		{olddbapi.MilvusNodeRoleStreamingNode, t.StreamingNode},
		{olddbapi.MilvusNodeRoleProxy, t.Proxy},
	} {
		if r.want == nil {
			continue
		}
		if *r.want <= 0 {
			return nil, fmt.Errorf("the replicas of %s must be positive", r.role)
		}
		if len(db.GetNodeGroups(r.role)) > 0 {
			return nil, fmt.Errorf("%s has node groups: scale them with spec.horizontalScaling.topology.groups", r.role)
		}
		node, dataNode := db.GetNodeSpec(r.role)
		var cur *int32
		switch {
		case node != nil:
			cur = node.Replicas
		case dataNode != nil:
			cur = dataNode.Replicas
		default:
			return nil, fmt.Errorf("the Milvus has no %s", r.role)
		}
		out = append(out, MilvusDCDRScaleTarget{NodeType: r.role, Current: ptr.Deref(cur, 1), Desired: *r.want})
	}
	seen := map[string]bool{}
	for _, g := range t.Groups {
		if g.Replicas <= 0 {
			return nil, fmt.Errorf("the replicas of group %s/%s must be positive", g.NodeType, g.Group)
		}
		key := string(g.NodeType) + "/" + g.Group
		if seen[key] {
			return nil, fmt.Errorf("group %s is listed twice", key)
		}
		seen[key] = true
		groups := db.GetNodeGroups(g.NodeType)
		i := slices.IndexFunc(groups, func(ng olddbapi.MilvusNodeGroup) bool { return ng.Name == g.Group })
		if i < 0 {
			return nil, fmt.Errorf("the Milvus has no group %s", key)
		}
		out = append(out, MilvusDCDRScaleTarget{
			NodeType: g.NodeType, Group: g.Group, Current: ptr.Deref(groups[i].Replicas, 1), Desired: g.Replicas,
		})
	}
	return out, nil
}

var milvusDCDRMinVersion = utilversion.MustParseGeneric("2.6.16")

// MilvusDCDRUpdateVersionRefusal returns why a DC-DR Milvus cannot move from current to target, or
// "". The same version is accepted: it finishes an update that stopped halfway.
func MilvusDCDRUpdateVersionRefusal(current, target *catalog.MilvusVersion) string {
	cur, err := utilversion.ParseGeneric(current.Spec.Version)
	if err != nil {
		return fmt.Sprintf("cannot parse version %q: %v", current.Spec.Version, err)
	}
	next, err := utilversion.ParseGeneric(target.Spec.Version)
	if err != nil {
		return fmt.Sprintf("cannot parse version %q: %v", target.Spec.Version, err)
	}
	switch {
	case target.Spec.Coordinator.Image == "":
		return fmt.Sprintf("MilvusVersion %s has no spec.coordinator.image, which a DC-DR Milvus needs", target.Name)
	case current.Spec.DCDR.Seed.Image != "" && target.Spec.DCDR.Seed.Image == "":
		return fmt.Sprintf("MilvusVersion %s has no spec.dcDR.seed.image: a data center could not be rebuilt after a failover", target.Name)
	case next.LessThan(milvusDCDRMinVersion):
		return fmt.Sprintf("DC-DR needs Milvus %s or later", milvusDCDRMinVersion)
	case next.LessThan(cur):
		return fmt.Sprintf("a DC-DR Milvus cannot be downgraded from %s to %s", cur, next)
	case next.Major() != cur.Major() || next.Minor() != cur.Minor():
		return fmt.Sprintf("a DC-DR Milvus cannot move from %s to %s yet: only patch updates are supported, "+
			"because the data centers replicate between the two versions during the update", cur, next)
	}
	return ""
}

// Settings of milvus.yaml that KubeDB owns in a DC-DR Milvus, normalized like milvusConfigKey.
var (
	milvusDCDRProtectedSections = []string{"etcd", "minio", "tls", "internaltls"}
	milvusDCDRProtectedKeys     = map[string]bool{
		"msgchannel.channameprefix.cluster":     true, // the identity of the data center in replication
		"rootcoord.dmlchannelnum":               true, // must be equal in every data center
		"datacoord.import.enablel0import":       true, // the rebuild of a data center needs it
		"quotaandlimits.enabled":                true, // the write fence works through the quota center
		"quotaandlimits.limitwriting.forcedeny": true, // the write fence
		"mq.type":                               true,
		"woodpecker.storage.type":               true,
		"common.security.authorizationenabled":  true,
		"common.security.tlsmode":               true,
		"common.security.internaltlsenabled":    true,
		"proxy.port":                            true,
		"proxy.internalport":                    true, // the coordinator locks the writes there
		"proxy.http.port":                       true,
		"proxy.http.enabled":                    true,
	}
)

// milvusConfigKey normalizes a path of milvus.yaml the way Milvus does: the case, "_" and "/" of a
// key do not matter.
func milvusConfigKey(path string) string {
	return strings.NewReplacer("_", "", "/", "").Replace(strings.ToLower(path))
}

// MilvusDCDRProtectedConfigKeys returns, sorted, the settings of a milvus.yaml that KubeDB owns in
// a DC-DR Milvus. Changing one would stop the replication, open the write fence or lose data.
func MilvusDCDRProtectedConfigKeys(config string) ([]string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(config), &doc); err != nil {
		return nil, fmt.Errorf("cannot parse milvus.yaml: %w", err)
	}
	found := map[string]bool{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		if path != "" {
			key := milvusConfigKey(path)
			section, _, _ := strings.Cut(key, ".")
			if milvusDCDRProtectedKeys[key] || slices.Contains(milvusDCDRProtectedSections, section) {
				found[path] = true
				return
			}
		}
		if m, ok := v.(map[string]any); ok {
			for k, c := range m {
				p := k
				if path != "" {
					p = path + "." + k
				}
				walk(p, c)
			}
		}
	}
	walk("", doc)
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}
