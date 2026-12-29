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
	"strings"
	"testing"

	catalogapi "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"

	core "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
)

func tdePGVersion(ciphers ...string) *catalogapi.PostgresVersion {
	v := &catalogapi.PostgresVersion{}
	v.Name = "17.9-percona"
	v.Spec.TDE = &catalogapi.PostgresVersionTDE{Supported: true, Ciphers: ciphers}
	return v
}

func tdeDB(replicas int32, kp dbapi.TDEKeyProvider, cipher string) *dbapi.Postgres {
	db := &dbapi.Postgres{}
	db.Spec.Replicas = ptr.To(replicas)
	db.Spec.TDE = &dbapi.PostgresTDESpec{KeyProvider: kp, Cipher: cipher}
	return db
}

func TestValidateTDE(t *testing.T) {
	vault := dbapi.TDEKeyProvider{Vault: &dbapi.TDEVaultProvider{Address: "http://v:8200", MountPath: "secret", TokenSecretRef: core.LocalObjectReference{Name: "tok"}}}
	file := func(p string) dbapi.TDEKeyProvider {
		return dbapi.TDEKeyProvider{File: &dbapi.TDEFileProvider{Path: p}}
	}

	tests := []struct {
		name    string
		db      *dbapi.Postgres
		pgv     *catalogapi.PostgresVersion
		wantErr string
	}{
		{name: "no ciphers listed accepts aes_256", db: tdeDB(3, vault, "aes_256"), pgv: tdePGVersion()},
		{name: "listed cipher accepted", db: tdeDB(3, vault, "aes_128"), pgv: tdePGVersion("aes_128")},
		{name: "empty cipher defaults to aes_128", db: tdeDB(3, vault, ""), pgv: tdePGVersion("aes_128")},
		{name: "aes_256 rejected when version lists only aes_128", db: tdeDB(3, vault, "aes_256"), pgv: tdePGVersion("aes_128"), wantErr: "not supported by PostgresVersion"},
		{name: "file keyring under /var/pv", db: tdeDB(1, file("/var/pv/keyring.per"), "aes_128"), pgv: tdePGVersion()},
		{name: "file keyring in a subdirectory", db: tdeDB(1, file("/var/pv/tde-keyring/keyring.per"), "aes_128"), pgv: tdePGVersion()},
		{name: "relative keyring path", db: tdeDB(1, file("keyring.per"), "aes_128"), pgv: tdePGVersion(), wantErr: "absolute path"},
		{name: "keyring path with dot dot", db: tdeDB(1, file("/var/pv/../etc/k"), "aes_128"), pgv: tdePGVersion(), wantErr: "clean absolute path"},
		{name: "keyring outside the volume", db: tdeDB(1, file("/tmp/k"), "aes_128"), pgv: tdePGVersion(), wantErr: "under /var/pv/"},
		{name: "keyring inside the data directory", db: tdeDB(1, file("/var/pv/data/k"), "aes_128"), pgv: tdePGVersion(), wantErr: "data directory"},
		{name: "keyring is the data directory", db: tdeDB(1, file("/var/pv/data"), "aes_128"), pgv: tdePGVersion(), wantErr: "data directory"},
		{name: "file keyring with archiver", db: func() *dbapi.Postgres {
			d := tdeDB(1, file("/var/pv/keyring.per"), "aes_128")
			d.Spec.Archiver = &dbapi.Archiver{}
			return d
		}(), pgv: tdePGVersion(), wantErr: "spec.archiver is not supported"},
		{name: "file keyring with replicas", db: tdeDB(3, file("/var/pv/keyring.per"), "aes_128"), pgv: tdePGVersion(), wantErr: "single replica"},
	}
	wh := &PostgresCustomWebhook{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := wh.validateTDE(tt.db, tt.pgv)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
