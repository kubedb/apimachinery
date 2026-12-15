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

func mariaDBWithAliases(aliases ...dbapi.ServiceAlias) *dbapi.MariaDB {
	db := &dbapi.MariaDB{}
	for _, a := range aliases {
		db.Spec.ServiceTemplates = append(db.Spec.ServiceTemplates, dbapi.MariaDBNamedServiceTemplateSpec{Alias: dbapi.MariaDBServiceAlias(a)})
	}
	return db
}

func TestMariaDBServiceTemplateAliasWarnings(t *testing.T) {
	v := amv.WithServiceTemplateAliasWarnings(passValidator{}, mariaDBServiceAliases...)

	for _, alias := range []dbapi.ServiceAlias{
		dbapi.PrimaryServiceAlias,
		dbapi.StandbyServiceAlias,
		dbapi.StatsServiceAlias,
		dbapi.MaxScaleServiceAlias,
	} {
		warnings, err := v.ValidateCreate(context.TODO(), mariaDBWithAliases(alias))
		if err != nil {
			t.Fatalf("alias %q: unexpected error: %v", alias, err)
		}
		if len(warnings) != 0 {
			t.Errorf("alias %q is used by MariaDB but got warnings: %v", alias, warnings)
		}
	}

	warnings, err := v.ValidateCreate(context.TODO(), mariaDBWithAliases("bogus"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warnings) != 1 {
		t.Errorf("want 1 warning for an unknown alias, got %v", warnings)
	}
}
