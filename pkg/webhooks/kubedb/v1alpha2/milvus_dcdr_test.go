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
	"testing"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	core "k8s.io/api/core/v1"
	mona "kmodules.xyz/monitoring-agent-api/api/v1"
	ofstv2 "kmodules.xyz/offshoot-api/api/v2"
)

func dcdrDataCenter(name, etcd, secret string) olddbapi.MilvusDataCenterSpec {
	return olddbapi.MilvusDataCenterSpec{
		Name:          name,
		MetaStorage:   &olddbapi.MetaStorageSpec{ExternallyManaged: true, Endpoints: []string{etcd}},
		ObjectStorage: &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: secret}},
	}
}

func dcdrMilvus() *olddbapi.Milvus {
	db := &olddbapi.Milvus{}
	db.Name = "mv"
	db.Spec.Distributed = true
	db.Spec.PodTemplate = &ofstv2.PodTemplateSpec{}
	db.Spec.PodTemplate.Spec.PodPlacementPolicy = &core.LocalObjectReference{Name: "milvus-pp"}
	db.Spec.DisasterRecovery = &olddbapi.MilvusDCDRSpec{DataCenters: []olddbapi.MilvusDataCenterSpec{
		dcdrDataCenter("spoke-1", "http://etcd-a:2379", "s3-a"),
		dcdrDataCenter("spoke-2", "http://etcd-b:2379", "s3-b"),
	}}
	return db
}

func TestMilvusValidateDCDRVersionOnCreate(t *testing.T) {
	tests := []struct {
		version string
		dcdr    bool
		wantErr bool
	}{
		{"2.6.16", true, true},
		{"2.6.27", true, true},
		{"3.0.0", true, true},
		{"3.0.3", true, true},
		{"3.0.4", true, false},
		{"3.0.7", true, false},
		{"3.1.0", true, false},
		{"2.6.11", true, false}, // milvusValidateDCDR refuses it
		{"3.0.0", false, false},
	}
	for _, tt := range tests {
		db := dcdrMilvus()
		db.Spec.Distributed = tt.dcdr
		v := &catalog.MilvusVersion{Spec: catalog.MilvusVersionSpec{Version: tt.version}}
		if errs := milvusValidateDCDRVersionOnCreate(db, v); (len(errs) > 0) != tt.wantErr {
			t.Errorf("version %s, DC-DR %v: wantErr=%v, got %v", tt.version, tt.dcdr, tt.wantErr, errs)
		}
		// An existing database must stay editable on the versions this one refuses for a new database.
		if errs := milvusValidateDCDR(dcdrMilvus(), v); tt.wantErr && len(errs) > 0 {
			t.Errorf("version %s: an existing DC-DR Milvus is refused: %v", tt.version, errs)
		}
	}
	if errs := milvusValidateDCDRVersionOnCreate(dcdrMilvus(), nil); len(errs) > 0 {
		t.Errorf("no version: %v", errs)
	}
}

func TestMilvusValidateDCDR(t *testing.T) {
	v := func(s string) *catalog.MilvusVersion {
		return &catalog.MilvusVersion{Spec: catalog.MilvusVersionSpec{Version: s}}
	}
	tests := []struct {
		name    string
		mutate  func(db *olddbapi.Milvus)
		version string
		wantErr bool
	}{
		{"valid", func(db *olddbapi.Milvus) {}, "2.6.26", false},
		{"old version", func(db *olddbapi.Milvus) {}, "2.6.15", true},
		{"no placement policy", func(db *olddbapi.Milvus) { db.Spec.PodTemplate.Spec.PodPlacementPolicy = nil }, "2.6.26", true},
		{"no disasterRecovery", func(db *olddbapi.Milvus) { db.Spec.DisasterRecovery = nil }, "2.6.26", true},
		{"one data center", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters = db.Spec.DisasterRecovery.DataCenters[:1]
		}, "2.6.26", true},
		{"duplicate data center", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[1].Name = "spoke-1"
		}, "2.6.26", true},
		{"shared etcd", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[1].MetaStorage.Endpoints = []string{"http://etcd-a:2379"}
		}, "2.6.26", true},
		{"internal etcd", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[0].MetaStorage.ExternallyManaged = false
		}, "2.6.26", true},
		{"no object storage", func(db *olddbapi.Milvus) { db.Spec.DisasterRecovery.DataCenters[0].ObjectStorage = nil }, "2.6.26", true},
		{"archiver", func(db *olddbapi.Milvus) { db.Spec.Archiver = &olddbapi.Archiver{} }, "2.6.26", true},
		{"monitor", func(db *olddbapi.Milvus) { db.Spec.Monitor = &mona.AgentSpec{} }, "2.6.26", false},
		{"tls", func(db *olddbapi.Milvus) { db.Spec.TLS = &olddbapi.MilvusTLSConfig{} }, "2.6.26", false},
		{"one-way external tls", func(db *olddbapi.Milvus) {
			db.Spec.TLS = &olddbapi.MilvusTLSConfig{External: &olddbapi.ProtocolTLSConfig{Mode: olddbapi.TLSModeTLS}}
		}, "2.6.26", false},
		{"external mtls", func(db *olddbapi.Milvus) {
			db.Spec.TLS = &olddbapi.MilvusTLSConfig{External: &olddbapi.ProtocolTLSConfig{Mode: olddbapi.TLSModeMTLS}}
		}, "2.6.26", true},
		{"security disabled", func(db *olddbapi.Milvus) { db.Spec.DisableSecurity = true }, "2.6.26", true},
		{"disasterRecovery without distributed", func(db *olddbapi.Milvus) { db.Spec.Distributed = false }, "2.6.26", true},
		{"unused shared object storage", func(db *olddbapi.Milvus) {
			db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: "s3"}}
		}, "2.6.26", true},
		{"shared object storage", func(db *olddbapi.Milvus) {
			db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: "s3"}}
			db.Spec.DisasterRecovery.DataCenters[0].ObjectStorage = nil
			db.Spec.DisasterRecovery.DataCenters[1].ObjectStorage = nil
		}, "2.6.26", false},
		{"one own, one shared", func(db *olddbapi.Milvus) {
			db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: "s3"}}
			db.Spec.DisasterRecovery.DataCenters[1].ObjectStorage = nil
		}, "2.6.26", false},
		{"own storage names the shared secret", func(db *olddbapi.Milvus) {
			db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: "s3-a"}}
			db.Spec.DisasterRecovery.DataCenters[1].ObjectStorage = nil
		}, "2.6.26", true},
		{"same secret in two data centers", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[1].ObjectStorage.ConfigSecret.Name = "s3-a"
		}, "2.6.26", true},
		{"shared object storage without a secret", func(db *olddbapi.Milvus) {
			db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{}
			db.Spec.DisasterRecovery.DataCenters[0].ObjectStorage = nil
		}, "2.6.26", true},
		{"not DC-DR without object storage", func(db *olddbapi.Milvus) {
			db.Spec.Distributed = false
			db.Spec.DisasterRecovery = nil
		}, "2.6.26", true},
		{"not DC-DR with object storage", func(db *olddbapi.Milvus) {
			db.Spec.Distributed = false
			db.Spec.DisasterRecovery = nil
			db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: "s3"}}
		}, "2.6.26", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := dcdrMilvus()
			tt.mutate(db)
			errs := milvusValidateDCDR(db, v(tt.version))
			if (len(errs) > 0) != tt.wantErr {
				t.Fatalf("wantErr=%v, got %v", tt.wantErr, errs)
			}
		})
	}
}

func TestMilvusValidateDCDRImmutability(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(db *olddbapi.Milvus)
		wantErr bool
	}{
		{"unchanged", func(db *olddbapi.Milvus) {}, false},
		{"tunable changed", func(db *olddbapi.Milvus) {
			n := int64(60)
			db.Spec.DisasterRecovery.MaxFailoverLagSeconds = &n
		}, false},
		{"distributed turned off", func(db *olddbapi.Milvus) { db.Spec.Distributed = false }, true},
		{"data center added", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters = append(db.Spec.DisasterRecovery.DataCenters, dcdrDataCenter("spoke-3", "http://etcd-c:2379", "s3-c"))
		}, true},
		{"meta storage defaulted", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[0].MetaStorage.StorageType = olddbapi.StorageTypeDurable
		}, false},
		{"meta storage changed", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[0].MetaStorage.Endpoints = []string{"http://etcd-x:2379"}
		}, true},
		{"object storage changed", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[0].ObjectStorage.ConfigSecret.Name = "other"
		}, true},
		{"placement changed", func(db *olddbapi.Milvus) {
			db.Spec.PodTemplate.Spec.PodPlacementPolicy = &core.LocalObjectReference{Name: "other"}
		}, true},
		{"tls turned on", func(db *olddbapi.Milvus) { db.Spec.TLS = &olddbapi.MilvusTLSConfig{} }, true},
		{"own storage moved to shared", func(db *olddbapi.Milvus) {
			db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: "s3-a"}}
			db.Spec.DisasterRecovery.DataCenters[0].ObjectStorage = nil
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old, db := dcdrMilvus(), dcdrMilvus()
			tt.mutate(db)
			errs := milvusValidateDCDRImmutability(old, db)
			if (len(errs) > 0) != tt.wantErr {
				t.Fatalf("wantErr=%v, got %v", tt.wantErr, errs)
			}
		})
	}
}

func sharedDCDRMilvus() *olddbapi.Milvus {
	db := dcdrMilvus()
	db.Spec.ObjectStorage = &olddbapi.ObjectStorageSpec{ConfigSecret: &core.LocalObjectReference{Name: "s3"}}
	db.Spec.DisasterRecovery.DataCenters[1].ObjectStorage = nil
	return db
}

func TestMilvusValidateDCDRSharedImmutability(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(db *olddbapi.Milvus)
		wantErr bool
	}{
		{"unchanged", func(db *olddbapi.Milvus) {}, false},
		{"shared storage changed", func(db *olddbapi.Milvus) { db.Spec.ObjectStorage.ConfigSecret.Name = "other" }, true},
		{"shared moved to own", func(db *olddbapi.Milvus) {
			db.Spec.DisasterRecovery.DataCenters[1].ObjectStorage = db.Spec.ObjectStorage.DeepCopy()
			db.Spec.ObjectStorage = nil
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old, db := sharedDCDRMilvus(), sharedDCDRMilvus()
			tt.mutate(db)
			errs := milvusValidateDCDRImmutability(old, db)
			if (len(errs) > 0) != tt.wantErr {
				t.Fatalf("wantErr=%v, got %v", tt.wantErr, errs)
			}
		})
	}
}

func TestMilvusDCDRSharedObjectStorage(t *testing.T) {
	db := sharedDCDRMilvus()
	if db.DCDRSharedObjectStorage("spoke-1") || !db.DCDRSharedObjectStorage("spoke-2") || db.DCDRSharedObjectStorage("nope") {
		t.Errorf("DCDRSharedObjectStorage: spoke-1 has its own storage, spoke-2 uses the shared one")
	}
	for dc, want := range map[string]string{"spoke-1": "s3-a", "spoke-2": "s3"} {
		view, err := db.ForDataCenter(dc)
		if err != nil || view.Spec.ObjectStorage.ConfigSecret.Name != want {
			t.Errorf("ForDataCenter(%s) object storage = %v, %v; want %s", dc, view.Spec.ObjectStorage, err, want)
		}
	}
}

func TestMilvusDCDRNames(t *testing.T) {
	db := dcdrMilvus()
	db.Namespace = "demo"
	if got := db.DCDRClusterID("Spoke_1"); got != "mv-spoke-1" {
		t.Errorf("DCDRClusterID = %q", got)
	}
	if got := db.DCDRPetSetName("spoke-1", olddbapi.MilvusNodeRoleProxy, ""); got != "mv-spoke-1-proxy" {
		t.Errorf("DCDRPetSetName = %q", got)
	}
	if got := db.DCDRPetSetName("spoke-1", "", ""); got != "mv-spoke-1" {
		t.Errorf("standalone DCDRPetSetName = %q", got)
	}
	if got := db.DCDRServiceAddress("spoke-2"); got != "mv-spoke-2.demo.svc.slice.local:19530" {
		t.Errorf("DCDRServiceAddress = %q", got)
	}
	if got := db.DCDRPchannels("spoke-1"); len(got) != olddbapi.MilvusDCDRDMLChannelNum || got[3] != "mv-spoke-1-rootcoord-dml_3" {
		t.Errorf("DCDRPchannels = %v", got)
	}
	if got := db.DCDRStateConfigMapName(); got != "mv-dcdr-state" {
		t.Errorf("DCDRStateConfigMapName = %q", got)
	}
	if got := db.DCDRAcceptFailoverConfigMapName(); got != "accept-failover-demo-mv" {
		t.Errorf("DCDRAcceptFailoverConfigMapName = %q", got)
	}
	if db.DCDRSwitchoverAbortRequested() {
		t.Errorf("abort without the annotation")
	}
	db.Annotations = map[string]string{olddbapi.MilvusDCDRSwitchoverAbortAnnotation: ""}
	if !db.DCDRSwitchoverAbortRequested() {
		t.Errorf("abort is matched by presence")
	}
	dcView, err := db.ForDataCenter("spoke-2")
	if err != nil || dcView.Spec.ObjectStorage.ConfigSecret.Name != "s3-b" {
		t.Errorf("ForDataCenter = %v, %v", dcView, err)
	}
	if _, err := db.ForDataCenter("nope"); err == nil {
		t.Errorf("ForDataCenter of an unknown data center must fail")
	}
}

func TestMilvusValidateDCDRTLSImmutability(t *testing.T) {
	tls := func(issuer string, mode olddbapi.TLSMode) *olddbapi.Milvus {
		db := dcdrMilvus()
		db.Spec.TLS = &olddbapi.MilvusTLSConfig{External: &olddbapi.ProtocolTLSConfig{Mode: mode}}
		db.Spec.TLS.IssuerRef = &core.TypedLocalObjectReference{Kind: "Issuer", Name: issuer}
		return db
	}
	renamed := tls("ca", olddbapi.TLSModeTLS)
	renamed.Spec.TLS.Internal = &olddbapi.ProtocolTLSConfig{Mode: olddbapi.TLSModeDisabled} // the default
	tests := []struct {
		name    string
		old, db *olddbapi.Milvus
		wantErr bool
	}{
		{"no tls", dcdrMilvus(), dcdrMilvus(), false},
		{"unchanged but defaulted", tls("ca", olddbapi.TLSModeTLS), renamed, false},
		{"turned off", tls("ca", olddbapi.TLSModeTLS), dcdrMilvus(), true},
		{"other issuer", tls("ca", olddbapi.TLSModeTLS), tls("other", olddbapi.TLSModeTLS), true},
		{"other mode", tls("ca", olddbapi.TLSModeTLS), tls("ca", olddbapi.TLSModeMTLS), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if errs := milvusValidateDCDRTLSImmutability(tt.old, tt.db); (len(errs) > 0) != tt.wantErr {
				t.Fatalf("wantErr=%v, got %v", tt.wantErr, errs)
			}
		})
	}
}

func TestMilvusDCDRCertificateDNSNames(t *testing.T) {
	db := dcdrMilvus()
	db.Namespace = "demo"
	names := map[string]bool{}
	for _, n := range db.DCDRCertificateDNSNames() {
		names[n] = true
	}
	for _, want := range []string{"mv", "mv.demo.svc", "mv.demo.svc.slice.local", "mv-spoke-1.demo.svc.slice.local", "mv-spoke-2.demo.svc.cluster.local"} {
		if !names[want] {
			t.Errorf("%s is missing from %v", want, names)
		}
	}
	if len(names) != 12 {
		t.Errorf("got %d names, want 12", len(names))
	}
}
