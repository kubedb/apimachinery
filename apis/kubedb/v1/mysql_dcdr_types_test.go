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

package v1

import (
	"reflect"
	"testing"
	"time"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func dcdrMySQL() MySQL {
	m := MySQL{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "my",
			Namespace:   "demo",
			Annotations: map[string]string{DCDREnabledAnnotation: "true"},
		},
		Spec: MySQLSpec{
			Distributed: true,
			Topology: &MySQLTopology{
				Mode: ptr.To(MySQLModeGroupReplication),
			},
		},
	}
	m.Spec.PodTemplate.Spec.PodPlacementPolicy = &core.LocalObjectReference{Name: "my-dcdr"}
	return m
}

func TestMySQLIsDCDRDistributed(t *testing.T) {
	m := dcdrMySQL()
	if !m.IsDCDRDistributed() {
		t.Fatal("expected DC-DR distributed")
	}
	m.Annotations = nil
	if m.IsDCDRDistributed() {
		t.Fatal("annotation missing must not enable DC-DR")
	}
	m = dcdrMySQL()
	m.Spec.Distributed = false
	if m.IsDCDRDistributed() {
		t.Fatal("non distributed must not enable DC-DR")
	}
}

func TestMySQLDCNames(t *testing.T) {
	m := dcdrMySQL()
	if got, want := m.PetSetNameForDC("spoke-1"), m.OffshootName()+"-spoke-1"; got != want {
		t.Fatalf("petset name %q, want %q", got, want)
	}
	if got, want := m.GoverningServiceNameForDC("spoke-2"), m.OffshootName()+"-spoke-2-pods"; got != want {
		t.Fatalf("governing service %q, want %q", got, want)
	}
	if m.PetSetNameForDC("spoke-1") == m.PetSetNameForDC("spoke-2") {
		t.Fatal("two DCs must not share a PetSet name")
	}
	if ServerIDOffsetForDC(0) == ServerIDOffsetForDC(1) {
		t.Fatal("server_id offsets of two DCs must differ")
	}
}

func TestMySQLValidateDCDR(t *testing.T) {
	two := []string{"spoke-1", "spoke-2"}
	tests := []struct {
		name    string
		mutate  func(*MySQL)
		dcs     []string
		wantErr bool
	}{
		{"valid", func(m *MySQL) {}, two, false},
		{"not DC-DR is skipped", func(m *MySQL) { m.Annotations = nil; m.Spec.Topology = nil }, nil, false},
		{"not group replication", func(m *MySQL) { m.Spec.Topology.Mode = ptr.To(MySQLModeSemiSync) }, two, true},
		{"no topology", func(m *MySQL) { m.Spec.Topology = nil }, two, true},
		{"multi primary", func(m *MySQL) {
			m.Spec.Topology.Group = &MySQLGroupSpec{Mode: ptr.To(MySQLGroupModeMultiPrimary)}
		}, two, true},
		{"no placement policy", func(m *MySQL) { m.Spec.PodTemplate.Spec.PodPlacementPolicy = nil }, two, true},
		{"one data center", func(m *MySQL) {}, []string{"spoke-1"}, true},
		{"duplicate data center", func(m *MySQL) {}, []string{"spoke-1", "spoke-1"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := dcdrMySQL()
			tc.mutate(&m)
			err := m.ValidateDCDR(tc.dcs)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestMySQLWritablePrimaryConfirmed(t *testing.T) {
	now := time.Now()
	fresh := metav1.NewTime(now.Add(-time.Minute))
	stale := metav1.NewTime(now.Add(-2 * MySQLWritableObservationTTL))
	tests := []struct {
		name string
		dc   *MySQLDCStatus
		want bool
	}{
		{"nil", nil, false},
		{"fresh writable", &MySQLDCStatus{Primary: "my-spoke-1-0", Writable: true, WritableObservedAt: &fresh}, true},
		{"never probed", &MySQLDCStatus{Primary: "my-spoke-1-0", Writable: true}, false},
		{"stale", &MySQLDCStatus{Primary: "my-spoke-1-0", Writable: true, WritableObservedAt: &stale}, false},
		{"no primary", &MySQLDCStatus{Writable: true, WritableObservedAt: &fresh}, false},
		{"read only", &MySQLDCStatus{Primary: "my-spoke-1-0", WritableObservedAt: &fresh}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.dc.WritablePrimaryConfirmed(now); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMySQLDCDRGroupSizes(t *testing.T) {
	dcs := func(a, b []int32) []MySQLDCDRDataCenter {
		return []MySQLDCDRDataCenter{{Name: "spoke-1", Ordinals: a}, {Name: "spoke-2", Ordinals: b}}
	}
	tests := []struct {
		name       string
		dcs        []MySQLDCDRDataCenter
		replicas   int32
		want       map[string]int32
		wantErr    bool
		wantValErr bool
	}{
		{"3+3", dcs([]int32{0, 1, 2}, []int32{3, 4, 5}), 6, map[string]int32{"spoke-1": 3, "spoke-2": 3}, false, false},
		{"3+1", dcs([]int32{0, 1, 2}, []int32{3}), 4, map[string]int32{"spoke-1": 3, "spoke-2": 1}, false, false},
		{"3+1, room for 3 more", dcs([]int32{0, 1, 2}, []int32{3, 4, 5}), 4, map[string]int32{"spoke-1": 3, "spoke-2": 1}, false, false},
		{"scaled to 3+3", dcs([]int32{0, 1, 2}, []int32{3, 4, 5}), 6, map[string]int32{"spoke-1": 3, "spoke-2": 3}, false, false},
		{"3+2 refused", dcs([]int32{0, 1, 2}, []int32{3, 4, 5}), 5, map[string]int32{"spoke-1": 3, "spoke-2": 2}, false, true},
		{"1+1 refused (no HA DC)", dcs([]int32{0}, []int32{1}), 2, map[string]int32{"spoke-1": 1, "spoke-2": 1}, false, true},
		{"1+3 (DR DC first)", dcs([]int32{3}, []int32{0, 1, 2}), 4, map[string]int32{"spoke-1": 1, "spoke-2": 3}, false, false},
		{"ordinal not placed", dcs([]int32{0, 1, 2}, []int32{3}), 5, nil, true, false},
		{"ordinal placed twice", dcs([]int32{0, 1, 2}, []int32{2, 3}), 4, nil, true, false},
		{"DC with no member yet", dcs([]int32{0, 1, 2}, []int32{4, 5, 6}), 3, map[string]int32{"spoke-1": 3, "spoke-2": 0}, false, true},
		{"10 in one DC", dcs([]int32{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, []int32{10}), 11, map[string]int32{"spoke-1": 10, "spoke-2": 1}, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MySQLDCDRGroupSizes(tc.dcs, tc.replicas)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("size of %s = %d, want %d (all %v)", k, got[k], v, got)
				}
			}
			if vErr := ValidateDCDRGroupSizes(got); (vErr != nil) != tc.wantValErr {
				t.Fatalf("validate err=%v, wantErr=%v", vErr, tc.wantValErr)
			}
		})
	}
}

func TestDCDRScaledPlacement(t *testing.T) {
	placed := []MySQLDCDRDataCenter{{Name: "spoke-1", Ordinals: []int32{0, 1, 2}}, {Name: "spoke-2", Ordinals: []int32{3, 4, 5, 6}}}
	cases := []struct {
		name     string
		targets  map[string]int32
		want     []MySQLDCDRDataCenter
		replicas int32
		wantErr  bool
	}{
		{"scale up the first", map[string]int32{"spoke-1": 5}, []MySQLDCDRDataCenter{{"spoke-1", []int32{0, 1, 2, 6, 7}}, {"spoke-2", []int32{3, 4, 5}}}, 8, false},
		{"scale down the first", map[string]int32{"spoke-1": 1}, []MySQLDCDRDataCenter{{"spoke-1", []int32{0, 4, 5}}, {"spoke-2", []int32{1, 2, 3}}}, 4, false},
		{"scale down both", map[string]int32{"spoke-1": 1, "spoke-2": 1}, []MySQLDCDRDataCenter{{"spoke-1", []int32{0, 2, 3}}, {"spoke-2", []int32{1, 4, 5}}}, 2, false},
		{"up and down", map[string]int32{"spoke-1": 1, "spoke-2": 5}, nil, 0, true},
		{"unknown data center", map[string]int32{"spoke-3": 3}, nil, 0, true},
	}
	for _, c := range cases {
		got, replicas, err := DCDRScaledPlacement(placed, 6, c.targets)
		if (err != nil) != c.wantErr {
			t.Fatalf("%s: err = %v", c.name, err)
		}
		if c.wantErr {
			continue
		}
		if replicas != c.replicas || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v replicas=%d, want %v replicas=%d", c.name, got, replicas, c.want, c.replicas)
		}
		// the current replicas keep the current sizes, the new replicas give the targets
		before, _ := MySQLDCDRGroupSizes(got, 6)
		after, _ := MySQLDCDRGroupSizes(got, replicas)
		for dc, n := range map[string]int32{"spoke-1": 3, "spoke-2": 3} {
			if before[dc] != n {
				t.Errorf("%s: %s has %d at the current replicas, want %d", c.name, dc, before[dc], n)
			}
			if tn, ok := c.targets[dc]; ok && after[dc] != tn {
				t.Errorf("%s: %s has %d at the new replicas, want %d", c.name, dc, after[dc], tn)
			}
		}
	}
}
