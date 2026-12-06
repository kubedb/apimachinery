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

package v1alpha1

import (
	"testing"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"

	"k8s.io/utils/ptr"
)

func TestDCDRScale(t *testing.T) {
	placed := []dbapi.MySQLDCDRDataCenter{{Name: "spoke-1", Ordinals: []int32{0, 1, 2}}, {Name: "spoke-2", Ordinals: []int32{3, 4, 5}}}
	cases := []struct {
		name     string
		member   *int32
		targets  map[string]int32
		replicas int32
		wantErr  bool
	}{
		{"neither", nil, nil, 0, true},
		{"both", ptr.To[int32](6), map[string]int32{"spoke-1": 5}, 0, true},
		{"member equals current", ptr.To[int32](6), nil, 0, true},
		{"member down to placed indices", ptr.To[int32](4), nil, 4, false},
		{"member beyond placed indices", ptr.To[int32](8), nil, 0, true},
		{"dataCenters up", nil, map[string]int32{"spoke-1": 5}, 8, false},
		{"dataCenters down", nil, map[string]int32{"spoke-2": 1}, 4, false},
		{"dataCenters no change", nil, map[string]int32{"spoke-1": 3}, 0, true},
		{"dataCenters up and down", nil, map[string]int32{"spoke-1": 5, "spoke-2": 1}, 0, true},
	}
	for _, c := range cases {
		_, replicas, err := dcdrScale(placed, 6, c.member, c.targets)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v", c.name, err)
			continue
		}
		if !c.wantErr && replicas != c.replicas {
			t.Errorf("%s: replicas = %d, want %d", c.name, replicas, c.replicas)
		}
	}
}
