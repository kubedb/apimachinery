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
	"strings"
	"testing"

	v1 "kubedb.dev/apimachinery/apis/kubedb/v1"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ofst "kmodules.xyz/offshoot-api/api/v2"
)

func dcdrTestDB() *MSSQLServer {
	return &MSSQLServer{
		ObjectMeta: metav1.ObjectMeta{Name: "ms-1", Namespace: "demo", Annotations: map[string]string{v1.DCDREnabledAnnotation: "true"}},
		Spec: MSSQLServerSpec{
			Distributed: true,
			Replicas:    ptr.To[int32](4),
			Topology:    &MSSQLServerTopology{Mode: ptr.To(MSSQLServerModeAvailabilityGroup)},
			PodTemplate: &ofst.PodTemplateSpec{Spec: ofst.PodSpec{PodPlacementPolicy: &core.LocalObjectReference{Name: "pp"}}},
		},
	}
}

func TestMSSQLServerDCDRNames(t *testing.T) {
	db := dcdrTestDB()
	checks := map[string]string{
		db.PetSetNameForDC("dc-a"):                                "ms-1-dc-a",
		db.GoverningServiceNameForDC("dc-a"):                      "ms-1-dc-a-pods",
		db.PrimaryServiceNameForDC("dc-a"):                        "ms-1-dc-a",
		db.DCDRConfigName():                                       "ms-1-dcdr",
		db.AvailabilityGroupNameForDC("dc-a"):                     "ms1dca",
		db.DCDRDistributedAGName():                                "ms1dag",
		db.DCDRPrimaryServiceSliceHost("dc-a", "slice.local"):     "ms-1-dc-a.demo.svc.slice.local",
		db.DCDRPodSliceHost("dc-a", "ms-1-dc-a-0", "slice.local"): "ms-1-dc-a-0.ms-1-dc-a-pods.demo.svc.slice.local",
	}
	for got, want := range checks {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if !db.IsDCDRDistributed() {
		t.Fatal("distributed with the annotation must be DC-DR")
	}
	delete(db.Annotations, v1.DCDREnabledAnnotation)
	if db.IsDCDRDistributed() {
		t.Fatal("without the annotation it must not be DC-DR")
	}
}

func TestMSSQLServerValidateDCDR(t *testing.T) {
	if err := dcdrTestDB().ValidateDCDR([]string{"dc-a", "dc-b"}); err != nil {
		t.Fatalf("valid: %v", err)
	}
	cases := map[string]struct {
		mutate func(*MSSQLServer)
		dcs    []string
		want   string
	}{
		"one dc":       {nil, []string{"dc-a"}, "exactly 2"},
		"three dcs":    {nil, []string{"dc-a", "dc-b", "dc-c"}, "exactly 2"},
		"same ag name": {nil, []string{"dc-a", "dca"}, "same Availability Group name"},
		"arbiter name": {nil, []string{"arbiter-1", "dc-b"}, "arbiter"},
		"not ag":       {func(m *MSSQLServer) { m.Spec.Topology = nil }, []string{"dc-a", "dc-b"}, "topology.mode"},
		"arbiter":      {func(m *MSSQLServer) { m.Spec.Arbiter = &ArbiterSpec{} }, []string{"dc-a", "dc-b"}, "spec.arbiter"},
		"no placement": {func(m *MSSQLServer) { m.Spec.PodTemplate = nil }, []string{"dc-a", "dc-b"}, "podPlacementPolicy"},
	}
	for name, c := range cases {
		db := dcdrTestDB()
		if c.mutate != nil {
			c.mutate(db)
		}
		err := db.ValidateDCDR(c.dcs)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, c.want)
		}
	}
}

func TestMSSQLServerDCDRReplicasPerDC(t *testing.T) {
	dcs := []MSSQLServerDCDRDataCenter{{Name: "a", Ordinals: []int32{0, 1, 2}}, {Name: "b", Ordinals: []int32{3, 4, 5}}}
	sizes, err := MSSQLServerDCDRReplicasPerDC(dcs, 4)
	if err != nil || sizes["a"] != 3 || sizes["b"] != 1 {
		t.Fatalf("got %v, %v", sizes, err)
	}
	if err := ValidateMSSQLServerDCDRReplicasPerDC(sizes); err != nil {
		t.Fatalf("3+1 is valid: %v", err)
	}
	if sizes, _ := MSSQLServerDCDRReplicasPerDC(dcs, 5); ValidateMSSQLServerDCDRReplicasPerDC(sizes) == nil {
		t.Fatal("3+2 must be rejected: an even data center has no raft majority")
	}
	if _, err := MSSQLServerDCDRReplicasPerDC(dcs, 7); err == nil {
		t.Fatal("an unplaced replica must be rejected")
	}
	if _, err := MSSQLServerDCDRReplicasPerDC(append(dcs, MSSQLServerDCDRDataCenter{Name: "c", Ordinals: []int32{0}}), 4); err == nil {
		t.Fatal("a replica placed twice must be rejected")
	}
}
