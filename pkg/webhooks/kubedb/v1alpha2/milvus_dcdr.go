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
	"reflect"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	"kubedb.dev/apimachinery/apis/kubedb"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	"k8s.io/apimachinery/pkg/util/validation/field"
	utilversion "k8s.io/apimachinery/pkg/util/version"
)

// milvusDCDRMinVersion is the first Milvus release whose CDC supports switchover and force promote.
var milvusDCDRMinVersion = utilversion.MustParseGeneric("2.6.16")

// milvusDCDRMinNewVersion is the first Milvus release whose standby keeps a replicated transaction when
// its commit cannot be written at once. Every 2.6 release and 3.0.0 to 3.0.3 lose that commit without an
// error, and the standby refuses all writes after its next restart.
var milvusDCDRMinNewVersion = utilversion.MustParseGeneric("3.0.4")

// milvusValidateDCDRVersionOnCreate refuses a new DC-DR Milvus on a release that can lose replicated
// commits. An existing one is left alone, so it can still be edited and updated.
func milvusValidateDCDRVersionOnCreate(db *olddbapi.Milvus, milvusVersion *catalog.MilvusVersion) field.ErrorList {
	if !db.IsDCDR() || milvusVersion == nil {
		return nil
	}
	v, err := utilversion.ParseGeneric(milvusVersion.Spec.Version)
	// milvusValidateDCDR reports a version that cannot be parsed or is older than milvusDCDRMinVersion.
	if err != nil || v.LessThan(milvusDCDRMinVersion) || !v.LessThan(milvusDCDRMinNewVersion) {
		return nil
	}
	return field.ErrorList{field.Invalid(field.NewPath("spec", "version"), db.Spec.Version,
		fmt.Sprintf("a new DC-DR Milvus needs Milvus %s or later: older releases can lose replicated transactions in the standby data center", milvusDCDRMinNewVersion))}
}

func milvusValidateDCDR(db *olddbapi.Milvus, milvusVersion *catalog.MilvusVersion) field.ErrorList {
	spec := field.NewPath("spec")
	drPath := spec.Child("disasterRecovery")
	if !db.IsDCDR() {
		var errs field.ErrorList
		if db.Spec.DisasterRecovery != nil {
			errs = append(errs, field.Forbidden(drPath, "spec.disasterRecovery is only used with spec.distributed"))
		}
		if db.Spec.ObjectStorage == nil {
			errs = append(errs, field.Required(spec.Child("objectStorage"), "spec.objectStorage is required"))
		}
		return errs
	}

	var errs field.ErrorList
	shared := ""
	if st := db.Spec.ObjectStorage; st != nil {
		if st.ConfigSecret == nil || st.ConfigSecret.Name == "" {
			errs = append(errs, field.Required(spec.Child("objectStorage", "configSecret"), "the shared object storage needs a configSecret"))
		} else {
			shared = st.ConfigSecret.Name
		}
		if st.TLS != nil {
			errs = append(errs, milvusValidateObjectStorageTLS(st.TLS, spec.Child("objectStorage", "tls"))...)
		}
	}
	if milvusVersion != nil {
		if v, err := utilversion.ParseGeneric(milvusVersion.Spec.Version); err != nil {
			errs = append(errs, field.Invalid(spec.Child("version"), db.Spec.Version, fmt.Sprintf("cannot parse Milvus version %q: %v", milvusVersion.Spec.Version, err)))
		} else if v.LessThan(milvusDCDRMinVersion) {
			errs = append(errs, field.Invalid(spec.Child("version"), db.Spec.Version, fmt.Sprintf("DC-DR needs Milvus %s or later", milvusDCDRMinVersion)))
		}
	}
	if db.Spec.PodTemplate == nil || db.Spec.PodTemplate.Spec.PodPlacementPolicy == nil || db.Spec.PodTemplate.Spec.PodPlacementPolicy.Name == "" {
		errs = append(errs, field.Required(spec.Child("podTemplate", "spec", "podPlacementPolicy"),
			"a DC-DR Milvus names the PlacementPolicy that lists its data centers"))
	}
	if db.GetAnnotations()[kubedb.MilvusWALAnnotation] == kubedb.MilvusWALRocksMQ {
		errs = append(errs, field.Forbidden(field.NewPath("metadata", "annotations").Key(kubedb.MilvusWALAnnotation),
			"DC-DR needs the Woodpecker write-ahead log"))
	}
	// Not supported for a DC-DR Milvus yet: each needs per data center handling.
	unsupported := []struct {
		set  bool
		path *field.Path
	}{
		{db.Spec.Archiver != nil, spec.Child("archiver")},
		{db.Spec.Init != nil && db.Spec.Init.Archiver != nil, spec.Child("init", "archiver")},
		{db.Spec.Halted, spec.Child("halted")},
		{olddbapi.IsVirtualAuthSecretReferred(db.Spec.AuthSecret), spec.Child("authSecret")},
	}
	for _, u := range unsupported {
		if u.set {
			errs = append(errs, field.Forbidden(u.path, "not supported for a DC-DR Milvus (spec.distributed)"))
		}
	}
	if db.Spec.TLS != nil && dcdrTLSMode(db.Spec.TLS.External) == olddbapi.TLSModeMTLS {
		// Milvus then asks for a client certificate on its REST port too, which milvus-backup cannot
		// send: its restore fails, so an old primary could never be rebuilt after a failover.
		errs = append(errs, field.Forbidden(spec.Child("tls", "external", "mode"),
			"mTLS is not supported for a DC-DR Milvus: a data center could not be rebuilt after a failover; use TLS"))
	}
	if db.Spec.DisableSecurity {
		errs = append(errs, field.Forbidden(spec.Child("disableSecurity"),
			"a DC-DR Milvus needs authentication: CDC connects to the peer data centers with a dedicated user"))
	}

	dr := db.Spec.DisasterRecovery
	if dr == nil {
		return append(errs, field.Required(drPath, "spec.disasterRecovery is required with spec.distributed"))
	}
	dcsPath := drPath.Child("dataCenters")
	if len(dr.DataCenters) < 2 {
		errs = append(errs, field.Invalid(dcsPath, len(dr.DataCenters), "a DC-DR Milvus needs at least two data centers"))
	}
	seen := map[string]bool{}
	etcds := map[string]string{}
	secrets := map[string]string{}
	usesShared := false
	for i, dc := range dr.DataCenters {
		p := dcsPath.Index(i)
		if dc.Name == "" {
			errs = append(errs, field.Required(p.Child("name"), "name is the OCM managed cluster of the data center"))
		} else if seen[dc.Name] {
			errs = append(errs, field.Duplicate(p.Child("name"), dc.Name))
		}
		seen[dc.Name] = true

		ms := dc.MetaStorage
		switch {
		case ms == nil:
			errs = append(errs, field.Required(p.Child("metaStorage"), "each data center needs its own meta etcd"))
		case !ms.ExternallyManaged || len(ms.Endpoints) == 0:
			errs = append(errs, field.Invalid(p.Child("metaStorage"), dc.Name,
				"the meta etcd of a data center must be externally managed, with endpoints reachable from that data center"))
		default:
			if olddbapi.IsVirtualAuthSecretReferred(ms.AuthSecret) {
				errs = append(errs, field.Forbidden(p.Child("metaStorage", "authSecret"), "virtual secrets are not supported for an external meta etcd"))
			}
			key := fmt.Sprintf("%v", ms.Endpoints)
			if other, ok := etcds[key]; ok {
				errs = append(errs, field.Invalid(p.Child("metaStorage", "endpoints"), ms.Endpoints,
					fmt.Sprintf("data center %s uses the same meta etcd; each data center needs its own", other)))
			}
			etcds[key] = dc.Name
		}
		switch st := dc.ObjectStorage; {
		case st == nil && db.Spec.ObjectStorage == nil:
			errs = append(errs, field.Required(p.Child("objectStorage"), "set spec.objectStorage, shared by the data centers, or an object storage for this data center"))
		case st == nil:
			usesShared = true
		case st.ConfigSecret == nil || st.ConfigSecret.Name == "":
			errs = append(errs, field.Required(p.Child("objectStorage", "configSecret"), "the object storage of a data center needs a configSecret"))
		default:
			// The same secret means the same root path, which the data centers would overwrite.
			name := st.ConfigSecret.Name
			if name == shared {
				errs = append(errs, field.Invalid(p.Child("objectStorage", "configSecret", "name"), name,
					"this is the secret of spec.objectStorage; omit objectStorage to use the shared storage under a root path of its own"))
			} else if other, ok := secrets[name]; ok {
				errs = append(errs, field.Invalid(p.Child("objectStorage", "configSecret", "name"), name,
					fmt.Sprintf("data center %s uses the same object storage secret; each data center needs its own root path", other)))
			}
			secrets[name] = dc.Name
			if st.TLS != nil {
				errs = append(errs, milvusValidateObjectStorageTLS(st.TLS, p.Child("objectStorage", "tls"))...)
			}
		}
	}
	if db.Spec.ObjectStorage != nil && !usesShared && len(dr.DataCenters) > 0 {
		errs = append(errs, field.Forbidden(spec.Child("objectStorage"), "every data center sets its own object storage, so spec.objectStorage is not used"))
	}
	return errs
}

// dcdrMetaStorageDefaulted fills the defaults, so an update that omits them is no change.
func dcdrMetaStorageDefaulted(ms *olddbapi.MetaStorageSpec) *olddbapi.MetaStorageSpec {
	if ms == nil {
		return nil
	}
	out := ms.DeepCopy()
	if out.StorageType == "" {
		out.StorageType = olddbapi.StorageTypeDurable
	}
	return out
}

// dcdrObjectStorage is the object storage a data center uses: its own, or the shared one.
func dcdrObjectStorage(db *olddbapi.Milvus, dc olddbapi.MilvusDataCenterSpec) *olddbapi.ObjectStorageSpec {
	if dc.ObjectStorage != nil {
		return dc.ObjectStorage
	}
	return db.Spec.ObjectStorage
}

// milvusValidateDCDRImmutability keeps the data centers of a DC-DR Milvus fixed: each data center's
// cluster id prefixes its channel names, and its storage holds its copy of the data.
func milvusValidateDCDRImmutability(oldDB, db *olddbapi.Milvus) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	if oldDB.Spec.Distributed != db.Spec.Distributed {
		errs = append(errs, field.Forbidden(spec.Child("distributed"), "spec.distributed cannot be changed"))
	}
	if !oldDB.IsDCDR() || !db.IsDCDR() || oldDB.Spec.DisasterRecovery == nil || db.Spec.DisasterRecovery == nil {
		return errs
	}
	dcsPath := spec.Child("disasterRecovery", "dataCenters")
	if !reflect.DeepEqual(oldDB.DCDRDataCenterNames(), db.DCDRDataCenterNames()) {
		return append(errs, field.Forbidden(dcsPath, "the data centers of a DC-DR Milvus cannot be added, removed or reordered"))
	}
	for i := range db.Spec.DisasterRecovery.DataCenters {
		o, n := oldDB.Spec.DisasterRecovery.DataCenters[i], db.Spec.DisasterRecovery.DataCenters[i]
		if !reflect.DeepEqual(dcdrMetaStorageDefaulted(o.MetaStorage), dcdrMetaStorageDefaulted(n.MetaStorage)) {
			errs = append(errs, field.Forbidden(dcsPath.Index(i).Child("metaStorage"), "the meta etcd of a data center cannot be changed"))
		}
		if !reflect.DeepEqual(dcdrObjectStorage(oldDB, o), dcdrObjectStorage(db, n)) ||
			oldDB.DCDRSharedObjectStorage(o.Name) != db.DCDRSharedObjectStorage(n.Name) {
			errs = append(errs, field.Forbidden(dcsPath.Index(i).Child("objectStorage"),
				"the object storage of a data center, own or shared (spec.objectStorage), cannot be changed"))
		}
	}
	if oldDB.Spec.PodTemplate != nil && db.Spec.PodTemplate != nil &&
		!reflect.DeepEqual(oldDB.Spec.PodTemplate.Spec.PodPlacementPolicy, db.Spec.PodTemplate.Spec.PodPlacementPolicy) {
		errs = append(errs, field.Forbidden(spec.Child("podTemplate", "spec", "podPlacementPolicy"), "the PlacementPolicy of a DC-DR Milvus cannot be changed"))
	}
	return append(errs, milvusValidateDCDRTLSImmutability(oldDB, db)...)
}

// milvusValidateDCDRTLSImmutability keeps the TLS protocol of a DC-DR Milvus fixed: the data
// centers replicate to each other and cannot change it at the same moment.
func milvusValidateDCDRTLSImmutability(oldDB, db *olddbapi.Milvus) field.ErrorList {
	path := field.NewPath("spec", "tls")
	o, n := oldDB.Spec.TLS, db.Spec.TLS
	if o == nil && n == nil {
		return nil
	}
	if o == nil || n == nil {
		return field.ErrorList{field.Forbidden(path, "TLS of a DC-DR Milvus cannot be turned on or off after it is created")}
	}
	var errs field.ErrorList
	if !reflect.DeepEqual(o.IssuerRef, n.IssuerRef) {
		errs = append(errs, field.Forbidden(path.Child("issuerRef"), "the issuer of a DC-DR Milvus cannot be changed"))
	}
	if dcdrTLSMode(o.External) != dcdrTLSMode(n.External) {
		errs = append(errs, field.Forbidden(path.Child("external", "mode"), "the TLS mode of a DC-DR Milvus cannot be changed"))
	}
	if dcdrTLSMode(o.Internal) != dcdrTLSMode(n.Internal) {
		errs = append(errs, field.Forbidden(path.Child("internal", "mode"), "the TLS mode of a DC-DR Milvus cannot be changed"))
	}
	return errs
}

func dcdrTLSMode(p *olddbapi.ProtocolTLSConfig) olddbapi.TLSMode {
	if p == nil || p.Mode == "" {
		return olddbapi.TLSModeDisabled
	}
	return p.Mode
}
