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
	"regexp"
	"unsafe"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	"kubedb.dev/apimachinery/apis/kubedb"
	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"
	amv "kubedb.dev/apimachinery/pkg/validator"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ofst "kmodules.xyz/offshoot-api/api/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// SetupDb2WebhookWithManager registers the webhook for Db2 in the manager.
func SetupDb2WebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).For(&olddbapi.DB2{}).
		WithValidator(amv.WithServiceTemplateAliasWarnings(&DB2CustomWebhook{mgr.GetClient()}, dbapi.PrimaryServiceAlias)).
		WithDefaulter(&DB2CustomWebhook{mgr.GetClient()}).
		Complete()
}

type DB2CustomWebhook struct {
	DefaultClient client.Client
}

var _ webhook.CustomDefaulter = &DB2CustomWebhook{}

// log is for logging in this package.
var db2log = logf.Log.WithName("DB2-resource")

// Default implements webhook.Defaulter so a webhook will be registered for the type
func (w *DB2CustomWebhook) Default(ctx context.Context, obj runtime.Object) error {
	if isDeletionInProgress(obj) {
		return nil
	}
	db, ok := obj.(*olddbapi.DB2)
	if !ok {
		return fmt.Errorf("expected an DB2 object but got %T", obj)
	}

	db2log.Info("default", "name", db.Name)

	if err := dbapi.SetDefaultsInNamespace(ctx, w.DefaultClient, db.Namespace, &db.Spec, func() error { db.SetDefaults(w.DefaultClient); return nil }); err != nil {
		return err
	}
	return nil
}

var _ webhook.CustomValidator = &DB2CustomWebhook{}

// ValidateCreate implements webhook.Validator so a webhook will be registered for the type
func (w *DB2CustomWebhook) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(obj) {
		return nil, nil
	}
	if err := amv.ValidateNameUniqueness(ctx, w.DefaultClient, obj); err != nil {
		return nil, err
	}
	db, ok := obj.(*olddbapi.DB2)
	if !ok {
		return nil, fmt.Errorf("expected an DB2 object but got %T", obj)
	}

	allErr := w.validateCreateOrUpdate(db)
	if len(allErr) == 0 {
		return nil, nil
	}
	return nil, apierrors.NewInvalid(schema.GroupKind{Group: "kubedb.com", Kind: "DB2"}, db.Name, allErr)
}

// ValidateUpdate implements webhook.Validator so a webhook will be registered for the type
func (w *DB2CustomWebhook) ValidateUpdate(ctx context.Context, old, newObj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(newObj) {
		return nil, nil
	}
	db, ok := newObj.(*olddbapi.DB2)
	if !ok {
		return nil, fmt.Errorf("expected an DB2 object but got %T", newObj)
	}

	db2log.Info("validate update", "name", db.Name)
	oldDB, ok := old.(*olddbapi.DB2)
	if !ok {
		return nil, fmt.Errorf("expected an DB2 object but got %T", old)
	}
	allErr := w.validateCreateOrUpdate(db)
	allErr = append(allErr, validateDB2HADRPortsImmutable(oldDB, db)...)
	if len(allErr) == 0 {
		return nil, nil
	}
	return nil, apierrors.NewInvalid(schema.GroupKind{Group: "kubedb.com", Kind: "DB2"}, db.Name, allErr)
}

// ValidateDelete implements webhook.Validator so a webhook will be registered for the type
func (w *DB2CustomWebhook) ValidateDelete(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	db, ok := obj.(*olddbapi.DB2)
	if !ok {
		return nil, fmt.Errorf("expected an DB2 object but got %T", obj)
	}

	db2log.Info("validate delete", "name", db.Name)

	if db.Spec.DeletionPolicy == olddbapi.DeletionPolicyDoNotTerminate {
		return nil, apierrors.NewInvalid(schema.GroupKind{Group: "kubedb.com", Kind: "DB2"}, db.Name, field.ErrorList{
			field.Invalid(field.NewPath("spec").Child("deletionPolicy"),
				db.Name,
				"Can not delete as deletionPolicy is set to \"DoNotTerminate\""),
		})
	}
	return nil, nil
}

func (w *DB2CustomWebhook) validateCreateOrUpdate(db *olddbapi.DB2) field.ErrorList {
	var allErr field.ErrorList
	// Check Version
	if db.Spec.Version == "" {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("version"),
			db.Name,
			"spec.version is required and cannot be empty"))
	} else {
		// Optional: version validation function (e.g., check if supported version)
		if err := w.DB2ValidateVersion(db); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("version"),
				db.Spec.Version,
				err.Error()))
		}
	}

	if db.Spec.StorageType == olddbapi.StorageTypeDurable {
		if db.Spec.Storage == nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("storage"),
				db.Name,
				"spec.storage is required when storageType is durable"))
		}
	}

	// Check AuthSecret (optional, but validate structure if provided)
	if db.Spec.AuthSecret != nil {
		if db.Spec.AuthSecret.Name == "" {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("authSecret").Child("name"),
				db.Name,
				"spec.authSecret.name cannot be empty"))
		}
	}

	// Validate HealthChecker (optional sanity check)
	if db.Spec.HealthChecker.PeriodSeconds == nil || *db.Spec.HealthChecker.PeriodSeconds <= 0 {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("healthChecker").Child("periodSeconds"),
			db.Spec.HealthChecker.PeriodSeconds,
			"periodSeconds must be greater than 0"))
	}

	if db.Spec.HealthChecker.TimeoutSeconds == nil || *db.Spec.HealthChecker.TimeoutSeconds <= 0 {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("healthChecker").Child("timeoutSeconds"),
			db.Spec.HealthChecker.TimeoutSeconds,
			"timeoutSeconds must be greater than 0"))
	}

	// Optional: Validate PodTemplate
	if db.Spec.PodTemplate != nil && db.Spec.PodTemplate.Spec.Containers == nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate"),
			db.Name,
			"spec.podTemplate.spec.containers cannot be empty"))
	}
	err := DB2ValidateVolumes(db.Spec.PodTemplate)
	if err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate").Child("spec").Child("volumes"),
			db.Name,
			err.Error()))
	}

	err = DB2ValidateVolumesMountPaths(db.Spec.PodTemplate)
	if err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate").Child("spec").Child("containers"),
			db.Name,
			err.Error()))
	}

	// Optional: Validate ServiceTemplates
	for i, svc := range db.Spec.ServiceTemplates {
		if svc.Alias == "" {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("serviceTemplates").Index(i).Child("alias"),
				db.Name,
				"serviceTemplate.alias cannot be empty"))
		}
		if svc.Spec.Ports == nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("serviceTemplates").Index(i).Child("spec").Child("ports"),
				db.Name,
				"serviceTemplate.spec.ports cannot be empty"))
		}
	}

	allErr = append(allErr, validateDB2HADR(db)...)

	// Validate that the git-sync clone root path does not collide with any reserved mount path.
	if err := amv.ValidateGitInitRootPath((*dbapi.InitSpec)(unsafe.Pointer(db.Spec.Init)), DB2ReservedVolumesMountPaths); err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("init"), db.Name, err.Error()))
	}
	if len(allErr) == 0 {
		return nil
	}
	return allErr
}

// validateDB2HADR enforces the replica-count contract. spec.replicas alone
// decides standalone versus clustered; there is no mode field, so the
// combinations that cannot work have to be rejected here rather than half-built
// by the operator.
func validateDB2HADR(db *olddbapi.DB2) field.ErrorList {
	var allErr field.ErrorList
	replicas := int32(1)
	if db.Spec.Replicas != nil {
		replicas = *db.Spec.Replicas
	}

	if replicas < 1 {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("replicas"),
			replicas, "spec.replicas must be at least 1"))
	}
	// Db2 HADR supports at most three standbys: one principal and two
	// auxiliaries.
	if replicas > 4 {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("replicas"),
			replicas, "DB2 HADR supports at most 3 standbys, so spec.replicas cannot exceed 4"))
	}

	if db.Spec.HADR == nil {
		return allErr
	}
	hadrPath := field.NewPath("spec").Child("hadr")

	// A single replica has nothing to replicate to. Silently ignoring spec.hadr
	// here would leave the user believing they had HADR when nothing was
	// configured, so it is an error rather than a no-op.
	if replicas == 1 {
		allErr = append(allErr, field.Invalid(hadrPath, db.Spec.HADR,
			"spec.hadr cannot be set when spec.replicas is 1; a standalone DB2 has no standby to replicate to"))
	}

	switch db.Spec.HADR.SyncMode {
	case "", olddbapi.DB2HADRSyncModeSync, olddbapi.DB2HADRSyncModeNearSync:
		// Peer window is what makes a lossless failover possible: at 0 the
		// standby drops straight to REMOTE_CATCHUP_PENDING when the primary dies
		// and TAKEOVER ... BY FORCE PEER WINDOW ONLY can no longer succeed.
		//
		// It also has to outlast the primary lease. A standby is promoted only
		// once the old primary's lease has run out, and the takeover must still
		// land inside the peer window after that, with time left to detect the
		// loss and run the takeover itself.
		//
		// And it has to outlast HADR_TIMEOUT. Db2 counts the peer window from the
		// last heartbeat, but a member that dies silently - a lost node, a
		// partition - is noticed only HADR_TIMEOUT later. With a window no longer
		// than the timeout, the standby goes straight to REMOTE_CATCHUP_PENDING
		// and a lossless takeover is impossible. Observed with 120/120.
		timeout := db.Spec.HADR.TimeoutSeconds
		if timeout == 0 {
			timeout = kubedb.DB2HADRDefaultTimeoutSeconds
		}
		minWindow := max(int32(kubedb.DB2HADRMinPeerWindowSeconds), timeout+kubedb.DB2HADRPeerWindowMarginSeconds)
		if db.Spec.HADR.PeerWindowSeconds < minWindow {
			allErr = append(allErr, field.Invalid(hadrPath.Child("peerWindowSeconds"),
				db.Spec.HADR.PeerWindowSeconds,
				fmt.Sprintf("peerWindowSeconds must be at least %d for SYNC and NEARSYNC (timeoutSeconds %d + %d): a silent failure is only noticed timeoutSeconds after the last heartbeat, and the old primary's %ds lease must expire and the standby be promoted before the peer window closes",
					minWindow, timeout, kubedb.DB2HADRPeerWindowMarginSeconds, kubedb.DB2HADRLeaseDurationSeconds)))
		}
	case olddbapi.DB2HADRSyncModeAsync, olddbapi.DB2HADRSyncModeSuperAsync:
		// Db2 ignores the peer window in these modes.
	default:
		allErr = append(allErr, field.Invalid(hadrPath.Child("syncMode"),
			db.Spec.HADR.SyncMode, "syncMode must be one of SYNC, NEARSYNC, ASYNC, SUPERASYNC"))
	}

	if db.Spec.HADR.TimeoutSeconds < 0 {
		allErr = append(allErr, field.Invalid(hadrPath.Child("timeoutSeconds"),
			db.Spec.HADR.TimeoutSeconds, "timeoutSeconds cannot be negative"))
	}

	allErr = append(allErr, validateDB2HADRDatabases(db, hadrPath.Child("databases"))...)
	return allErr
}

// db2DatabaseName is a Db2 database name as the operator accepts it: a letter
// then up to 7 letters or digits. Db2 itself also allows @, # and $, but these
// names are passed through shell commands inside the pod, and $ in particular is
// not worth the quoting risk.
var db2DatabaseName = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,7}$`)

// validateDB2HADRDatabases checks the replicated databases: valid, unique
// names, and unique HADR ports that do not collide with the database or
// coordinator ports.
func validateDB2HADRDatabases(db *olddbapi.DB2, path *field.Path) field.ErrorList {
	var allErr field.ErrorList
	names := map[string]int{}
	ports := map[int32]string{}
	for i, d := range db.HADRDatabases() {
		p := path.Index(i)
		if !db2DatabaseName.MatchString(d.Name) {
			allErr = append(allErr, field.Invalid(p.Child("name"), d.Name,
				"must be a letter followed by up to 7 letters or digits"))
		}
		if j, dup := names[d.Name]; dup {
			allErr = append(allErr, field.Duplicate(p.Child("name"),
				fmt.Sprintf("%s (also at index %d)", d.Name, j)))
		}
		names[d.Name] = i

		switch {
		case d.Port < 1024 || d.Port > 65535:
			allErr = append(allErr, field.Invalid(p.Child("port"), d.Port, "must be between 1024 and 65535"))
		case d.Port == kubedb.DB2DatabasePort || d.Port == kubedb.DB2CoordinatorPort:
			allErr = append(allErr, field.Invalid(p.Child("port"), d.Port,
				"is already used by the database or the coordinator"))
		}
		if other, dup := ports[d.Port]; dup {
			allErr = append(allErr, field.Invalid(p.Child("port"), d.Port,
				fmt.Sprintf("is already the HADR port of %s; every HADR database needs its own port", other)))
		}
		ports[d.Port] = d.Name
	}
	return allErr
}

// validateDB2HADRPortsImmutable rejects moving a database that stays in the
// list to a different HADR port. Changing a running database's port disconnects
// its standbys; it is a migration, not an edit.
func validateDB2HADRPortsImmutable(oldDB, newDB *olddbapi.DB2) field.ErrorList {
	if oldDB.Spec.HADR == nil || newDB.Spec.HADR == nil {
		return nil
	}
	var allErr field.ErrorList
	was := map[string]int32{}
	for _, d := range oldDB.HADRDatabases() {
		was[d.Name] = d.Port
	}
	path := field.NewPath("spec").Child("hadr").Child("databases")
	for i, d := range newDB.HADRDatabases() {
		if port, ok := was[d.Name]; ok && port != d.Port {
			allErr = append(allErr, field.Invalid(path.Index(i).Child("port"), d.Port,
				fmt.Sprintf("cannot change the HADR port of %s from %d; remove the database and add it back to move it", d.Name, port)))
		}
	}
	return allErr
}

func (w *DB2CustomWebhook) DB2ValidateVersion(db *olddbapi.DB2) error {
	var DB2Version catalog.DB2Version
	err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: db.Spec.Version,
	}, &DB2Version)
	if err != nil {
		return errors.New("version not supported")
	}
	return nil
}

// reserved volume and volumes mounts for DB2
var DB2ReservedVolumes = []string{
	kubedb.DB2DataVolume,
	kubedb.DB2VolumeScripts,
	kubedb.DB2ScriptsVolume,
	kubedb.GitSecretVolume,
}

var DB2ReservedVolumesMountPaths = []string{
	kubedb.DB2DataDir,
	kubedb.DB2VolumeMountScripts,
	kubedb.DB2ScriptsDir,
	kubedb.GitSecretMountPath,
}

func DB2ValidateVolumes(podTemplate *ofst.PodTemplateSpec) error {
	if podTemplate == nil {
		return nil
	}
	if podTemplate.Spec.Volumes == nil {
		return nil
	}

	for _, rv := range DB2ReservedVolumes {
		for _, ugv := range podTemplate.Spec.Volumes {
			if ugv.Name == rv {
				return errors.New("Can't use a reserved volume name: " + rv)
			}
		}
	}

	return nil
}

func DB2ValidateVolumesMountPaths(podTemplate *ofst.PodTemplateSpec) error {
	if podTemplate == nil {
		return nil
	}

	if podTemplate.Spec.Containers != nil {
		// Check container volume mounts
		for _, rvmp := range DB2ReservedVolumesMountPaths {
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

	if podTemplate.Spec.InitContainers != nil {
		// Check init container volume mounts
		for _, rvmp := range DB2ReservedVolumesMountPaths {
			containerList := podTemplate.Spec.InitContainers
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
