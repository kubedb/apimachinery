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
	"reflect"
	"testing"
)

func TestMySQLVersionUpdateConstraintsFor(t *testing.T) {
	str := func(s string) *string { return &s }
	sa := []string{">= 8.0.31, <= 8.4.8"}
	gr := []string{">= 8.0.31, <= 8.4.8"}
	icAllow := []string{">= 8.0.31, <= 8.0.36", ">= 8.2.0, <= 8.4.8"}
	icDeny := []string{"8.1.0"}

	withIC := MySQLVersion{Spec: MySQLVersionSpec{UpdateConstraints: MySQLUpdateConstraints{
		Allowlist: MySQLVersionAllowlist{Standalone: sa, GroupReplication: gr, InnoDBCluster: icAllow},
		Denylist:  MySQLVersionDenylist{InnoDBCluster: icDeny},
	}}}
	withoutIC := MySQLVersion{Spec: MySQLVersionSpec{UpdateConstraints: MySQLUpdateConstraints{
		Allowlist: MySQLVersionAllowlist{Standalone: sa, GroupReplication: gr},
	}}}

	cases := []struct {
		name        string
		v           MySQLVersion
		mode        *string
		allow, deny []string
	}{
		{"standalone", withIC, nil, sa, nil},
		{"group replication", withIC, str("GroupReplication"), gr, nil},
		{"semi-sync uses groupReplication", withIC, str("SemiSync"), gr, nil},
		{"innodb cluster uses its own lists", withIC, str("InnoDBCluster"), icAllow, icDeny},
		{"innodb cluster falls back to groupReplication", withoutIC, str("InnoDBCluster"), gr, nil},
	}
	for _, c := range cases {
		allow, deny := c.v.UpdateConstraintsFor(c.mode)
		if !reflect.DeepEqual(allow, c.allow) || !reflect.DeepEqual(deny, c.deny) {
			t.Errorf("%s: got (%v, %v), want (%v, %v)", c.name, allow, deny, c.allow, c.deny)
		}
	}
}
