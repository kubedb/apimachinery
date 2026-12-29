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
	"context"
	"testing"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	amv "kubedb.dev/apimachinery/pkg/validator"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// passValidator accepts every object, so only the serviceTemplate alias warnings are left.
type passValidator struct{}

func (passValidator) ValidateCreate(context.Context, runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

func (passValidator) ValidateUpdate(context.Context, runtime.Object, runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

func (passValidator) ValidateDelete(context.Context, runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

func mariaDBWithAliases(mode *dbapi.MariaDBMode, aliases ...dbapi.ServiceAlias) *dbapi.MariaDB {
	db := &dbapi.MariaDB{}
	if mode != nil {
		db.Spec.Topology = &dbapi.MariaDBTopology{Mode: mode}
	}
	for _, a := range aliases {
		db.Spec.ServiceTemplates = append(db.Spec.ServiceTemplates, dbapi.MariaDBNamedServiceTemplateSpec{Alias: dbapi.MariaDBServiceAlias(a)})
	}
	return db
}

func TestMariaDBServiceTemplateAliasWarnings(t *testing.T) {
	v := amv.WithServiceTemplateAliasWarningsFunc(passValidator{}, mariaDBServiceAliases)

	// Services per topology: Replication has {name}, {name}-standby, stats and the MaxScale
	// Service {name}-mx; Galera and standalone have only {name} and stats.
	modes := []struct {
		name string
		mode *dbapi.MariaDBMode
		used map[dbapi.ServiceAlias]bool
	}{
		{"standalone", nil, map[dbapi.ServiceAlias]bool{
			dbapi.PrimaryServiceAlias: true, dbapi.StatsServiceAlias: true,
		}},
		{"galera", ptr.To(dbapi.MariaDBModeGaleraCluster), map[dbapi.ServiceAlias]bool{
			dbapi.PrimaryServiceAlias: true, dbapi.StatsServiceAlias: true,
		}},
		{"replication", ptr.To(dbapi.MariaDBModeReplication), map[dbapi.ServiceAlias]bool{
			dbapi.PrimaryServiceAlias: true, dbapi.StandbyServiceAlias: true, dbapi.StatsServiceAlias: true, dbapi.MaxScaleServiceAlias: true,
		}},
	}
	aliases := []dbapi.ServiceAlias{
		dbapi.PrimaryServiceAlias, dbapi.StandbyServiceAlias, dbapi.StatsServiceAlias, dbapi.MaxScaleServiceAlias,
	}

	for _, m := range modes {
		for _, alias := range aliases {
			warnings, err := v.ValidateCreate(context.TODO(), mariaDBWithAliases(m.mode, alias))
			if err != nil {
				t.Fatalf("%s/%s: unexpected error: %v", m.name, alias, err)
			}
			wantWarnings := 0
			if !m.used[alias] {
				wantWarnings = 1
			}
			if len(warnings) != wantWarnings {
				t.Errorf("%s/%s: want %d warning(s), got %v", m.name, alias, wantWarnings, warnings)
			}
		}
	}

	// every template is checked, not only the first one
	warnings, err := v.ValidateUpdate(context.TODO(), nil,
		mariaDBWithAliases(ptr.To(dbapi.MariaDBModeGaleraCluster), dbapi.PrimaryServiceAlias, dbapi.MaxScaleServiceAlias, dbapi.StandbyServiceAlias))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warnings) != 2 {
		t.Errorf("galera with primary+maxscale+standby: want 2 warnings (maxscale, standby), got %v", warnings)
	}
}
