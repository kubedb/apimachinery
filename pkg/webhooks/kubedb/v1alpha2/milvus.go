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
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	"kubedb.dev/apimachinery/apis/kubedb"
	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"
	amv "kubedb.dev/apimachinery/pkg/validator"

	"gomodules.xyz/x/arrays"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ofstv2 "kmodules.xyz/offshoot-api/api/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// SetupMilvusServerWebhookWithManager registers the webhook for Milvus in the manager.
func SetupMilvusWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).For(&olddbapi.Milvus{}).
		WithValidator(amv.WithServiceTemplateAliasWarnings(&MilvusCustomWebhook{mgr.GetClient()}, dbapi.PrimaryServiceAlias, dbapi.StatsServiceAlias)).
		WithDefaulter(&MilvusCustomWebhook{mgr.GetClient()}).
		Complete()
}

//+kubebuilder:webhook:path=/mutate-kubedb-com-v1alpha2-milvus,mutating=true,failurePolicy=fail,sideEffects=None,groups=kubedb.com,resources=milvuses,verbs=create;update,versions=v1alpha2,name=milvus.kb.io,admissionReviewVersions=v1

// +kubebuilder:object:generate=false
type MilvusCustomWebhook struct {
	DefaultClient client.Client
}

var _ webhook.CustomDefaulter = &MilvusCustomWebhook{}

// log is for logging in this package.
var milvuslog = logf.Log.WithName("milvus-resource")

// Default implements webhook.Defaulter so a webhook will be registered for the type
func (m *MilvusCustomWebhook) Default(ctx context.Context, obj runtime.Object) error {
	if isDeletionInProgress(obj) {
		return nil
	}
	db, ok := obj.(*olddbapi.Milvus)
	if !ok {
		return fmt.Errorf("expected a Milvus object, got a %T", obj)
	}

	milvuslog.Info("default", "name", db.Name)

	if err := dbapi.SetDefaultsInNamespace(ctx, m.DefaultClient, db.Namespace, &db.Spec, func() error { db.SetDefaults(m.DefaultClient); return nil }); err != nil {
		return err
	}
	return nil
}

var _ webhook.CustomValidator = &MilvusCustomWebhook{}

// ValidateCreate implements webhook.Validator so a webhook will be registered for the type
func (m *MilvusCustomWebhook) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(obj) {
		return nil, nil
	}
	if err := amv.ValidateNameUniqueness(ctx, m.DefaultClient, obj); err != nil {
		return nil, err
	}
	db, ok := obj.(*olddbapi.Milvus)
	if !ok {
		return nil, fmt.Errorf("expected a Milvus object, got a %T", obj)
	}

	milvuslog.Info("validate create", "name", db.Name)

	warnings, allErr := m.ValidateCreateOrUpdate(db)
	allErr = append(allErr, milvusValidateWALOnCreate(db)...)
	if db.IsDCDR() {
		// ValidateCreateOrUpdate reports a version that cannot be read.
		if v, err := m.milvusValidateVersion(db); err == nil {
			allErr = append(allErr, milvusValidateDCDRVersionOnCreate(db, v)...)
		}
	}
	if err := m.milvusValidateInternalMetaStorage(db); err != nil {
		allErr = append(allErr, err)
	}
	if len(allErr) == 0 {
		return warnings, nil
	}
	return warnings, apierrors.NewInvalid(schema.GroupKind{Group: kubedb.GroupName, Kind: olddbapi.ResourceKindMilvus}, db.Name, allErr)
}

// ValidateUpdate implements webhook.Validator so a webhook will be registered for the type
func (m *MilvusCustomWebhook) ValidateUpdate(ctx context.Context, old, newObj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(newObj) {
		return nil, nil
	}
	db, ok := newObj.(*olddbapi.Milvus)
	if !ok {
		return nil, fmt.Errorf("expected a Milvus object, got a %T", newObj)
	}

	milvuslog.Info("validate update", "name", db.Name)

	warnings, allErr := m.ValidateCreateOrUpdate(db)
	if oldDB, ok := old.(*olddbapi.Milvus); ok {
		allErr = append(allErr, milvusValidateArchiverImmutability(oldDB, db)...)
		allErr = append(allErr, milvusValidateDCDRImmutability(oldDB, db)...)
	}
	if len(allErr) == 0 {
		return warnings, nil
	}

	return warnings, apierrors.NewInvalid(schema.GroupKind{Group: kubedb.GroupName, Kind: olddbapi.ResourceKindMilvus}, db.Name, allErr)
}

// ValidateDelete implements webhook.Validator so a webhook will be registered for the type
func (m *MilvusCustomWebhook) ValidateDelete(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	db, ok := obj.(*olddbapi.Milvus)
	if !ok {
		return nil, fmt.Errorf("expected a Milvus object, got a %T", obj)
	}

	milvuslog.Info("validate delete", "name", db.Name)

	var allErr field.ErrorList
	if db.Spec.DeletionPolicy == olddbapi.DeletionPolicyDoNotTerminate {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("terminationPolicy"),
			db.Name,
			"Can not delete as terminationPolicy is set to \"DoNotTerminate\""))
		return nil, apierrors.NewInvalid(schema.GroupKind{Group: kubedb.GroupName, Kind: olddbapi.ResourceKindMilvus}, db.Name, allErr)
	}
	return nil, nil
}

func (m *MilvusCustomWebhook) ValidateCreateOrUpdate(db *olddbapi.Milvus) (admission.Warnings, field.ErrorList) {
	var allErr field.ErrorList

	milvusVersion, err := m.milvusValidateVersion(db)
	allErr = append(allErr, milvusValidateDCDR(db, milvusVersion)...)
	if err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("version"),
			db.Name,
			err.Error()))
	} else if err := milvusValidateGPU(db, milvusVersion); err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("gpu"),
			db.Name,
			err.Error()))
	}

	warnings := milvusWarnSRIOVTopology(db)

	if err := milvusValidateNodeGroups(db); err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("topology").Child("distributed"),
			db.Name,
			err.Error()))
	}

	if db.Spec.PodTemplate != nil {
		if err = ValidateMilvusEnvVar(getMilvusContainerEnvs(db), forbiddenMilvusEnvVars, db.ResourceKind()); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate"),
				db.Name,
				err.Error()))
		}
	}

	err = milvusValidateVolumes(db.Spec.PodTemplate)
	if err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate").Child("spec").Child("volumes"),
			db.Name,
			err.Error()))
	}

	err = milvusValidateVolumesMountPaths(db.Spec.PodTemplate)
	if err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate").Child("spec").Child("containers"),
			db.Name,
			err.Error()))
	}

	if db.Spec.StorageType == "" {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("storageType"),
			db.Name,
			"StorageType can not be empty"))
	} else {
		if db.Spec.StorageType != olddbapi.StorageTypeDurable && db.Spec.StorageType != olddbapi.StorageTypeEphemeral {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("storageType"),
				db.Name,
				"StorageType should be either durable or ephemeral"))
		}
	}

	if monitorSpec := db.Spec.Monitor; monitorSpec != nil {
		if err := amv.ValidateMonitorSpec(monitorSpec); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("monitor"), db.Name, err.Error()))
		}
	}

	if db.Spec.TLS != nil {
		needsIssuer := db.CertificateIssued(olddbapi.MilvusCertificateTypeServer) || db.CertificateIssued(olddbapi.MilvusCertificateTypeClient)
		if db.Spec.TLS.IssuerRef == nil && needsIssuer {
			allErr = append(allErr, field.Invalid(
				field.NewPath("spec").Child("tls").Child("issuerRef"),
				db.Name,
				"spec.tls.issuerRef is required for any certificate not listed in spec.tls.existingSecrets",
			))
		}
		if existing := db.Spec.TLS.ExistingSecrets; existing != nil {
			path := field.NewPath("spec").Child("tls").Child("existingSecrets")
			if existing.Server != nil && existing.Server.Name == "" {
				allErr = append(allErr, field.Required(path.Child("server", "name"), "server must name a Secret"))
			}
			if existing.Client != nil && existing.Client.Name == "" {
				allErr = append(allErr, field.Required(path.Child("client", "name"), "client must name a Secret"))
			}
		}

		if db.Spec.TLS.Internal != nil && db.Spec.TLS.Internal.Mode == olddbapi.TLSModeMTLS {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("tls").Child("internal").Child("mode"),
				db.Name, "spec.tls.internal.mTLS is not allowed"))
		}
	}

	if meta := db.Spec.MetaStorage; meta != nil {
		metaPath := field.NewPath("spec").Child("metaStorage")
		if meta.ExternallyManaged {
			if meta.TLS != nil {
				allErr = append(allErr, field.Invalid(metaPath.Child("tls"),
					db.Name, "spec.metaStorage.tls is only used when metaStorage is not externally managed; use clientTLSSecret for an external etcd"))
			}
			if meta.AuthSecret != nil {
				if meta.AuthSecret.Name == "" {
					allErr = append(allErr, field.Required(metaPath.Child("authSecret", "name"),
						"an external etcd's authSecret must name an existing basic-auth Secret"))
				}
				if olddbapi.IsVirtualAuthSecretReferred(meta.AuthSecret) {
					allErr = append(allErr, field.Invalid(metaPath.Child("authSecret"),
						db.Name, "virtual secrets are not supported for an external meta etcd"))
				}
			}
			if meta.ClientTLSSecret != nil && meta.ClientTLSSecret.Name == "" {
				allErr = append(allErr, field.Required(metaPath.Child("clientTLSSecret", "name"),
					"clientTLSSecret must name a Secret"))
			}
		} else {
			if meta.ClientTLSSecret != nil {
				allErr = append(allErr, field.Invalid(metaPath.Child("clientTLSSecret"),
					db.Name, "spec.metaStorage.clientTLSSecret is only used when metaStorage is externally managed"))
			}
			if meta.TLS != nil && meta.TLS.IssuerRef == nil {
				allErr = append(allErr, field.Invalid(
					metaPath.Child("tls", "issuerRef"),
					db.Name,
					"spec.metaStorage.tls.issuerRef is required when metaStorage.tls is configured",
				))
			}
		}
		if strings.TrimSpace(meta.RootPath) != meta.RootPath || strings.Contains(meta.RootPath, "/") {
			allErr = append(allErr, field.Invalid(metaPath.Child("rootPath"), meta.RootPath,
				"spec.metaStorage.rootPath must not contain '/' or surrounding whitespace"))
		}
	}

	if objStore := db.Spec.ObjectStorage; objStore != nil && objStore.TLS != nil {
		allErr = append(allErr, milvusValidateObjectStorageTLS(objStore.TLS, field.NewPath("spec").Child("objectStorage").Child("tls"))...)
	}

	allErr = append(allErr, milvusValidateArchiver(db)...)
	allErr = append(allErr, milvusValidateInitContainerImages(db)...)

	if len(allErr) == 0 {
		return warnings, nil
	}

	return warnings, allErr
}

func milvusValidateArchiver(db *olddbapi.Milvus) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")
	walAnnotation := field.NewPath("metadata", "annotations").Key(kubedb.MilvusWALAnnotation)

	if v, ok := db.GetAnnotations()[kubedb.MilvusWALAnnotation]; ok {
		switch {
		case v != kubedb.MilvusWALWoodpecker && v != kubedb.MilvusWALRocksMQ:
			errs = append(errs, field.NotSupported(walAnnotation, v, []string{kubedb.MilvusWALWoodpecker, kubedb.MilvusWALRocksMQ}))
		case v == kubedb.MilvusWALRocksMQ && db.IsDistributed():
			errs = append(errs, field.Invalid(walAnnotation, v, "a Distributed Milvus always uses the Woodpecker WAL"))
		}
	}

	usesArchiver := db.Spec.Archiver != nil || (db.Spec.Init != nil && db.Spec.Init.Archiver != nil)
	if !usesArchiver {
		return errs
	}
	// the physical backup does not capture the RocksMQ WAL on the data PVC
	if db.IsLegacyRocksMQ() {
		errs = append(errs, field.Forbidden(spec.Child("archiver"),
			"this Standalone Milvus keeps its write-ahead log in RocksMQ (created by an older operator); "+
				"the archiver needs the Woodpecker WAL. Migrate with a logical backup restored into a new Milvus"))
	}
	// Woodpecker keeps its WAL metadata at the etcd root, the backup dumps the whole keyspace and a restore needs
	// an empty etcd: an externally managed etcd is accepted, but it must be dedicated to this Milvus (documented,
	// the webhook cannot tell whether an etcd is shared)
	if ini := db.Spec.Init; ini != nil && ini.Archiver != nil {
		a := ini.Archiver
		if a.RecoveryTimestamp.IsZero() {
			errs = append(errs, field.Required(spec.Child("init", "archiver", "recoveryTimestamp"), "recoveryTimestamp is required"))
		}
		if a.FullDBRepository == nil || a.FullDBRepository.Name == "" {
			errs = append(errs, field.Required(spec.Child("init", "archiver", "fullDBRepository"), "fullDBRepository is required to restore a Milvus"))
		}
		if a.EncryptionSecret == nil || a.EncryptionSecret.Name == "" {
			errs = append(errs, field.Required(spec.Child("init", "archiver", "encryptionSecret"), "encryptionSecret is required to read the encrypted backup"))
		}
	}
	return errs
}

func milvusValidateWALOnCreate(db *olddbapi.Milvus) field.ErrorList {
	if db.GetAnnotations()[kubedb.MilvusWALAnnotation] == kubedb.MilvusWALRocksMQ {
		return field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(kubedb.MilvusWALAnnotation),
			"a new Milvus always uses the Woodpecker write-ahead log; remove this annotation")}
	}
	return nil
}

func (m *MilvusCustomWebhook) milvusValidateInternalMetaStorage(db *olddbapi.Milvus) *field.Error {
	if ms := db.Spec.MetaStorage; ms != nil && ms.ExternallyManaged {
		return nil
	}
	path := field.NewPath("spec").Child("metaStorage")
	_, err := m.DefaultClient.RESTMapper().RESTMapping(schema.GroupKind{Group: kubedb.GroupName, Kind: olddbapi.ResourceKindEtcd})
	switch {
	case err == nil:
		return nil
	case meta.IsNoMatchError(err):
		return field.Forbidden(path, "internal meta storage requires the Etcd feature gate (etcds.kubedb.com CRD); enable global.featureGates.Etcd or use externally managed meta storage")
	default:
		return field.InternalError(path, fmt.Errorf("failed to check whether etcds.kubedb.com is served: %w", err))
	}
}

func milvusValidateInitContainerImages(db *olddbapi.Milvus) field.ErrorList {
	var errs field.ErrorList
	check := func(podTemplate *ofstv2.PodTemplateSpec, path *field.Path, operatorFilled ...string) {
		if podTemplate == nil {
			return
		}
		for i, c := range podTemplate.Spec.InitContainers {
			if c.Image != "" || slices.Contains(operatorFilled, c.Name) {
				continue
			}
			errs = append(errs, field.Required(path.Child("spec", "initContainers").Index(i).Child("image"),
				fmt.Sprintf("init container %q has no image; set an image or remove the init container", c.Name)))
		}
	}

	check(db.Spec.PodTemplate, field.NewPath("spec", "podTemplate"))
	if !db.IsDistributed() || db.Spec.Topology.Distributed == nil {
		return errs
	}
	for _, nodeType := range []olddbapi.MilvusNodeRoleType{
		olddbapi.MilvusNodeRoleMixCoord, olddbapi.MilvusNodeRoleDataNode, olddbapi.MilvusNodeRoleProxy,
		olddbapi.MilvusNodeRoleQueryNode, olddbapi.MilvusNodeRoleStreamingNode,
	} {
		node, dataNode := db.GetNodeSpec(nodeType)
		if dataNode != nil {
			node = &dataNode.MilvusNode
		}
		if node == nil {
			continue
		}
		nodePath := field.NewPath("spec", "topology", "distributed", string(nodeType))
		// The operator replaces this SR-IOV init container wholesale on distributed roles.
		check(node.PodTemplate, nodePath.Child("podTemplate"), milvusSRIOVUserConfigInitContainer)
		for gi, group := range node.Groups {
			check(group.PodTemplate, nodePath.Child("groups").Index(gi).Child("podTemplate"), milvusSRIOVUserConfigInitContainer)
		}
	}
	return errs
}

func milvusValidateArchiverImmutability(oldDB, db *olddbapi.Milvus) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")

	if oldWAL, ok := oldDB.GetAnnotations()[kubedb.MilvusWALAnnotation]; ok {
		if newWAL := db.GetAnnotations()[kubedb.MilvusWALAnnotation]; newWAL != oldWAL {
			errs = append(errs, field.Forbidden(field.NewPath("metadata", "annotations").Key(kubedb.MilvusWALAnnotation),
				fmt.Sprintf("the write-ahead log cannot be changed after it was recorded (was %q)", oldWAL)))
		}
	}
	if oldDB.Spec.Init != nil && oldDB.Spec.Init.Initialized {
		if !reflect.DeepEqual(oldDB.Spec.Init.Archiver, safeInitArchiver(db)) {
			errs = append(errs, field.Forbidden(spec.Child("init", "archiver"),
				"init.archiver cannot be changed after the database was initialized"))
		}
	}
	return errs
}

func safeInitArchiver(db *olddbapi.Milvus) *olddbapi.ArchiverRecovery {
	if db.Spec.Init == nil {
		return nil
	}
	return db.Spec.Init.Archiver
}

// reserved volume and volumes mounts for milvus
const milvusSRIOVUserConfigInitContainer = "milvus-sriov-user-config-init"

var milvusReservedVolumes = []string{
	kubedb.MilvusVolumeNameData,
	kubedb.MilvusConfigVolName,
	kubedb.MilvusConfigFileName,
}

var milvusReservedVolumesMountPaths = []string{
	kubedb.MilvusDataDir,
	kubedb.MilvusConfigVolDir,
}

func (m *MilvusCustomWebhook) milvusValidateVersion(db *olddbapi.Milvus) (*catalog.MilvusVersion, error) {
	var milvusVersion catalog.MilvusVersion

	err := m.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: db.Spec.Version,
	}, &milvusVersion)
	if err != nil {
		return nil, err
	}
	return &milvusVersion, nil
}

// milvusValidateGPU rejects a Milvus CR that requests a GPU (via the typed
// spec.gpu/spec.topology.distributed.<role>.gpu field, or a hand-written
// nvidia.com/gpu resource request/limit on any podTemplate container)
// against a MilvusVersion that isn't declared GPU-capable. Runs on both
// CREATE and UPDATE, so downgrading spec.version out from under a live GPU
// request is caught too.
func milvusValidateGPU(db *olddbapi.Milvus, milvusVersion *catalog.MilvusVersion) error {
	if !db.RequestsGPU() {
		return nil
	}
	if milvusVersion.Spec.DB.GPU != nil && milvusVersion.Spec.DB.GPU.Supported {
		return nil
	}
	return fmt.Errorf(
		"a GPU resource is requested (spec.gpu, a distributed role's .gpu, or a hand-written "+
			"nvidia.com/gpu podTemplate resource) but MilvusVersion %q does not declare "+
			"spec.db.gpu.supported: true; use a GPU-capable MilvusVersion instead",
		db.Spec.Version,
	)
}

// milvusWarnSRIOVTopology warns, rather than rejects, if spec.network.sriov
// is set on some but not all five Distributed roles. Every Distributed role
// dials, or is dialed by, at least one other role directly by its
// etcd-advertised address (never through a Service), so a role left off
// network.sriov may become unreachable from, or unable to reach, whichever
// roles do have it once their advertise-IP patch applies. This can't be a
// hard rejection: the webhook has no way to confirm the customer's actual
// NAD/subnet is (or isn't) routable from a role without network.sriov.
func milvusWarnSRIOVTopology(db *olddbapi.Milvus) admission.Warnings {
	if !db.IsDistributed() {
		return nil
	}
	withSRIOV := db.DistributedNodeRolesWithSRIOV()
	if len(withSRIOV) == 0 || len(withSRIOV) == 5 {
		return nil
	}

	allRoles := []olddbapi.MilvusNodeRoleType{
		olddbapi.MilvusNodeRoleMixCoord, olddbapi.MilvusNodeRoleDataNode, olddbapi.MilvusNodeRoleProxy,
		olddbapi.MilvusNodeRoleQueryNode, olddbapi.MilvusNodeRoleStreamingNode,
	}
	withSet := make(map[olddbapi.MilvusNodeRoleType]bool, len(withSRIOV))
	for _, r := range withSRIOV {
		withSet[r] = true
	}
	var missing []string
	for _, r := range allRoles {
		if !withSet[r] {
			missing = append(missing, string(r))
		}
	}

	return admission.Warnings{fmt.Sprintf(
		"spec.network.sriov is set on some Distributed roles but not %v; every role dials, or is "+
			"dialed by, at least one other role directly by its advertised address, so these roles may "+
			"be unable to reach, or be reached by, the roles that do have it once the advertise-IP patch "+
			"applies. Set spec.network.sriov on all five Distributed roles (mixcoord, datanode, proxy, "+
			"querynode, streamingnode), or none.", missing,
	)}
}

// milvusValidateNodeGroups rejects duplicate group names within a single
// Distributed role's spec.topology.distributed.<role>.groups -- the PetSet
// name and label selector are both derived from (role, group name)
// (design doc § 13.5), so a collision would mean two groups fighting over
// the same PetSet/pods.
func milvusValidateNodeGroups(db *olddbapi.Milvus) error {
	if !db.IsDistributed() {
		return nil
	}
	for _, nodeType := range []olddbapi.MilvusNodeRoleType{
		olddbapi.MilvusNodeRoleMixCoord, olddbapi.MilvusNodeRoleDataNode, olddbapi.MilvusNodeRoleProxy,
		olddbapi.MilvusNodeRoleQueryNode, olddbapi.MilvusNodeRoleStreamingNode,
	} {
		seen := map[string]bool{}
		for _, group := range db.GetNodeGroups(nodeType) {
			if group.Name == "" {
				return fmt.Errorf("topology.distributed.%s.groups[]: group name must not be empty", nodeType)
			}
			// PetSetNameForGroup feeds group.Name straight into
			// meta_util.NameWithSuffix to build the child PetSet's name --
			// unlike a Kubernetes object name, that helper does not itself
			// reject characters (e.g. "_") that are invalid in a PetSet/pod
			// name, so an otherwise-valid string here can still produce a
			// name Kubernetes rejects at PetSet-creation time instead of at
			// admission.
			if errs := validation.IsDNS1123Label(group.Name); len(errs) > 0 {
				return fmt.Errorf("topology.distributed.%s.groups[]: invalid group name %q: %s", nodeType, group.Name, strings.Join(errs, "; "))
			}
			if seen[group.Name] {
				return fmt.Errorf("topology.distributed.%s.groups[]: duplicate group name %q", nodeType, group.Name)
			}
			seen[group.Name] = true
		}
	}
	return nil
}

func milvusValidateVolumes(podTemplate *ofstv2.PodTemplateSpec) error {
	if podTemplate == nil {
		return nil
	}
	if podTemplate.Spec.Volumes == nil {
		return nil
	}

	for _, rv := range milvusReservedVolumes {
		for _, ugv := range podTemplate.Spec.Volumes {
			if ugv.Name == rv {
				return errors.New("Can't use a reserved volume name: " + rv)
			}
		}
	}

	return nil
}

func milvusValidateVolumesMountPaths(podTemplate *ofstv2.PodTemplateSpec) error {
	if podTemplate == nil {
		return nil
	}

	if podTemplate.Spec.Containers != nil {
		// Check container volume mounts
		for _, rvmp := range milvusReservedVolumesMountPaths {
			containerList := podTemplate.Spec.Containers
			for i := range containerList {
				mountPathList := containerList[i].VolumeMounts
				for j := range mountPathList {
					if mountPathList[j].MountPath == rvmp {
						return errors.New("Can't use a reserve volume mount path name: " + rvmp)
					}
				}
			}
		}
	}

	return nil
}

var forbiddenMilvusEnvVars = []string{
	kubedb.MinioAddressName,
	kubedb.MinioAddressKey,
	kubedb.MinioAccessKeyName,
	kubedb.MinioAccessKey,
	kubedb.MinioSecretKeyName,
	kubedb.MinioSecretKey,
	kubedb.MinioBucketName,
	kubedb.MinioBucketKey,
	kubedb.MinioPortKey,
	kubedb.MinioPortName,
	kubedb.EtcdEndpointsName,
}

func getMilvusContainerEnvs(db *olddbapi.Milvus) []core.EnvVar {
	for _, container := range db.Spec.PodTemplate.Spec.Containers {
		if container.Name == kubedb.MilvusContainerName {
			return container.Env
		}
	}
	return []core.EnvVar{}
}

func ValidateMilvusEnvVar(envs []core.EnvVar, forbiddenEnvs []string, resourceType string) error {
	for _, env := range envs {
		present, _ := arrays.Contains(forbiddenEnvs, env.Name)
		if present {
			return fmt.Errorf("environment variable %s is forbidden to use in %s spec", env.Name, resourceType)
		}
	}
	return nil
}

func milvusValidateObjectStorageTLS(tls *olddbapi.ObjectStorageTLS, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	switch {
	case tls.CASecret == nil && tls.CAConfigMap == nil:
		errs = append(errs, field.Required(path, "set one of caSecret or caConfigMap"))
	case tls.CASecret != nil && tls.CAConfigMap != nil:
		errs = append(errs, field.Invalid(path, "caSecret and caConfigMap", "set only one of caSecret or caConfigMap"))
	}
	if s := tls.CASecret; s != nil && (s.Name == "" || s.Key == "") {
		errs = append(errs, field.Required(path.Child("caSecret"), "name and key are required"))
	}
	if c := tls.CAConfigMap; c != nil && (c.Name == "" || c.Key == "") {
		errs = append(errs, field.Required(path.Child("caConfigMap"), "name and key are required"))
	}
	return errs
}
