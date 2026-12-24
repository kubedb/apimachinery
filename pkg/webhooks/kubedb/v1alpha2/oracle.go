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
	"bufio"
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unsafe"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	"kubedb.dev/apimachinery/apis/kubedb"
	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"
	opsapi "kubedb.dev/apimachinery/apis/ops/v1alpha1"
	amv "kubedb.dev/apimachinery/pkg/validator"

	"github.com/pkg/errors"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	ofst "kmodules.xyz/offshoot-api/api/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// SetupOracleWebhookWithManager registers the webhook for Oracle in the manager.
func SetupOracleWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).For(&olddbapi.Oracle{}).
		WithValidator(amv.WithServiceTemplateAliasWarnings(&OracleCustomWebhook{mgr.GetClient()}, dbapi.PrimaryServiceAlias, dbapi.StandbyServiceAlias, dbapi.StatsServiceAlias)).
		WithDefaulter(&OracleCustomWebhook{mgr.GetClient()}).
		Complete()
}

//+kubebuilder:webhook:path=/mutate-kubedb-com-v1alpha2-oracle,mutating=true,failurePolicy=fail,sideEffects=None,groups=kubedb.com,resources=oracles,verbs=create;update,versions=v1alpha2,name=moracle.kb.io,admissionReviewVersions=v1

// +kubebuilder:object:generate=false
type OracleCustomWebhook struct {
	DefaultClient client.Client
}

var _ webhook.CustomDefaulter = &OracleCustomWebhook{}

// log is for logging in this package.
var oraLog = logf.Log.WithName("oracle-resource")

// Default implements webhook.Defaulter so a webhook will be registered for the type
func (w *OracleCustomWebhook) Default(ctx context.Context, obj runtime.Object) error {
	if isDeletionInProgress(obj) {
		return nil
	}
	db, ok := obj.(*olddbapi.Oracle)
	if !ok {
		return fmt.Errorf("expected a Oracle object, got a %T", obj)
	}

	oraLog.Info("default", "name", db.Name)

	if err := dbapi.SetDefaultsInNamespace(ctx, w.DefaultClient, db.Namespace, &db.Spec, func() error { db.SetDefaults(w.DefaultClient); return nil }); err != nil {
		return err
	}
	return nil
}

var _ webhook.CustomValidator = &OracleCustomWebhook{}

// ValidateCreate implements webhook.Validator so a webhook will be registered for the type
func (w *OracleCustomWebhook) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(obj) {
		return nil, nil
	}
	if err := amv.ValidateNameUniqueness(ctx, w.DefaultClient, obj); err != nil {
		return nil, err
	}
	db, ok := obj.(*olddbapi.Oracle)
	if !ok {
		return nil, fmt.Errorf("expected a Oracle object, got a %T", obj)
	}

	oraLog.Info("validate create", "name", db.Name)

	allErr := w.ValidateCreateOrUpdate(db)
	if len(allErr) == 0 {
		return nil, nil
	}
	return nil, apierrors.NewInvalid(schema.GroupKind{Group: kubedb.GroupName, Kind: olddbapi.ResourceKindOracle}, db.Name, allErr)
}

// ValidateUpdate implements webhook.Validator so a webhook will be registered for the type
func (w *OracleCustomWebhook) ValidateUpdate(ctx context.Context, old, newObj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(newObj) {
		return nil, nil
	}
	db, ok := newObj.(*olddbapi.Oracle)
	if !ok {
		return nil, fmt.Errorf("expected a Oracle object, got a %T", newObj)
	}
	olddb, ok := old.(*olddbapi.Oracle)
	if !ok {
		return nil, fmt.Errorf("expected a Oracle object, got a %T", old)
	}
	if ptr.Deref(olddb.Spec.Replicas, 0) > 1 && ptr.Deref(db.Spec.Replicas, 0) == 1 {
		return nil, fmt.Errorf("can't scale down to 1 replica")
	}
	if err := w.oracleValidateReplicasChange(ctx, olddb, db); err != nil {
		return nil, err
	}
	oraLog.Info("validate update", "name", db.Name)

	allErr := w.ValidateCreateOrUpdate(db)
	allErr = append(allErr, oracleValidateArchiverImmutability(olddb, db)...)
	if len(allErr) == 0 {
		return nil, nil
	}

	return nil, apierrors.NewInvalid(schema.GroupKind{Group: kubedb.GroupName, Kind: olddbapi.ResourceKindOracle}, db.Name, allErr)
}

// oracleValidateReplicasChange refuses a direct spec.replicas change of a DataGuard Oracle. Its broker
// configuration is built when the cluster bootstraps, so a pod added by a plain replicas change comes up as a
// standby outside the broker, and a removed one stays in it. A HorizontalScaling OracleOpsRequest adds or
// removes the standbys in the broker and sets spec.replicas when it is done; only that change is allowed.
func (w *OracleCustomWebhook) oracleValidateReplicasChange(ctx context.Context, olddb, db *olddbapi.Oracle) error {
	if olddb.Spec.Mode != olddbapi.OracleModeDataGuard || olddb.Spec.Replicas == nil ||
		ptr.Deref(olddb.Spec.Replicas, 0) == ptr.Deref(db.Spec.Replicas, 0) {
		return nil
	}
	var reqs opsapi.OracleOpsRequestList
	if err := w.DefaultClient.List(ctx, &reqs, client.InNamespace(db.Namespace)); err != nil {
		return fmt.Errorf("failed to list the OracleOpsRequests of %s/%s: %w", db.Namespace, db.Name, err)
	}
	for _, r := range reqs.Items {
		if r.Spec.DatabaseRef.Name == db.Name &&
			r.Spec.Type == opsapi.OracleOpsRequestTypeHorizontalScaling &&
			r.Status.Phase == opsapi.OpsRequestPhaseProgressing &&
			r.Spec.HorizontalScaling != nil && r.Spec.HorizontalScaling.Replicas != nil &&
			*r.Spec.HorizontalScaling.Replicas == ptr.Deref(db.Spec.Replicas, 0) {
			return nil
		}
	}
	return field.Forbidden(field.NewPath("spec").Child("replicas"),
		fmt.Sprintf("the replicas of the DataGuard Oracle %s/%s can't be changed directly (%d -> %d); create an %s of type %s instead",
			db.Namespace, db.Name, ptr.Deref(olddb.Spec.Replicas, 0), ptr.Deref(db.Spec.Replicas, 0),
			opsapi.ResourceKindOracleOpsRequest, opsapi.OracleOpsRequestTypeHorizontalScaling))
}

// ValidateDelete implements webhook.Validator so a webhook will be registered for the type
func (w *OracleCustomWebhook) ValidateDelete(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	db, ok := obj.(*olddbapi.Oracle)
	if !ok {
		return nil, fmt.Errorf("expected a Oracle object, got a %T", obj)
	}

	oraLog.Info("validate delete", "name", db.Name)

	var allErr field.ErrorList
	if db.Spec.DeletionPolicy == olddbapi.DeletionPolicyDoNotTerminate {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("terminationPolicy"),
			db.Name,
			"Can not delete as terminationPolicy is set to \"DoNotTerminate\""))
		return nil, apierrors.NewInvalid(schema.GroupKind{Group: kubedb.GroupName, Kind: olddbapi.ResourceKindOracle}, db.Name, allErr)
	}
	return nil, nil
}

func (w *OracleCustomWebhook) ValidateCreateOrUpdate(db *olddbapi.Oracle) field.ErrorList {
	var allErr field.ErrorList

	err := w.oracleValidateVersion(db)
	if err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("version"),
			db.Name,
			err.Error()))
	}
	if db.Spec.Edition != kubedb.OracleEditionEnterprise {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("edition"), db.Name, "only enterprise edition is supported for now"))
	}
	if db.Spec.Listener != nil && db.Spec.Listener.Service != nil && len(*db.Spec.Listener.Service) > 12 {
		// TODO: research if we can have more than 12 characters following some other way
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("listener").Child("service"), db.Name, "maximum 12 characters supported for now"))
	}

	if db.Spec.Mode == "" {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("mode"), db.Name, "db.spec.mode has to be defined"))
	}
	if db.Spec.Replicas == nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("replicas"), db.Name, "db.spec.replicas has to be defined"))
	}

	if db.IsStandalone() {
		if replicas := ptr.Deref(db.Spec.Replicas, 0); replicas != 1 {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("replicas"),
				replicas,
				"a Standalone Oracle must have exactly 1 replica"))
		}
	} else if db.IsDataGuardEnabled() {
		if replicas := ptr.Deref(db.Spec.Replicas, 0); replicas < 2 {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("replicas"),
				replicas,
				"a DataGuard Oracle needs at least 2 replicas: one primary and at least one standby"))
		}
	}

	if db.Spec.Configuration != nil && db.Spec.Configuration.Inline != nil {
		if len(db.Spec.Configuration.Inline) != 1 {
			allErr = append(
				allErr,
				field.Invalid(
					field.NewPath("spec").Child("configuration").Child("inline"),
					db.Spec.Configuration.Inline,
					fmt.Sprintf("must contain exactly one inline entry, but found %d", len(db.Spec.Configuration.Inline)),
				),
			)
		}
		_, exist := db.Spec.Configuration.Inline[kubedb.OracleCustomConfigFileName]
		if !exist {
			allErr = append(
				allErr,
				field.Invalid(
					field.NewPath("spec").Child("configuration").Child("inline"),
					db.Spec.Configuration.Inline,
					fmt.Sprintf("inline config file should be named %q", kubedb.OracleCustomConfigFileName),
				),
			)
		}
		value := db.Spec.Configuration.Inline[kubedb.OracleCustomConfigFileName]
		if err := ValidateConfigContent([]byte(value), fmt.Sprintf("inline config %q", kubedb.OracleCustomConfigFileName)); err != nil {
			allErr = append(
				allErr,
				field.Invalid(
					field.NewPath("spec").Child("configuration").Child("inline").Key(kubedb.OracleCustomConfigFileName),
					value,
					err.Error(),
				),
			)
		}

	}

	if db.Spec.TCPSConfig != nil && db.Spec.TCPSConfig.TLS == nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("tcpsConfig").Child("tls"),
			db.Name,
			"spec.tcpsConfig.tls is missing"))
	}

	if db.Spec.PodTemplate != nil {
		if err = w.validateEnvsForAllContainers(db); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate"),
				db.Name,
				err.Error()))
		}
	}

	err = oracleValidateVolumes(db.Spec.PodTemplate)
	if err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("podTemplate").Child("spec").Child("volumes"),
			db.Name,
			err.Error()))
	}

	err = oracleValidateVolumesMountPaths(db.Spec.PodTemplate)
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

	if err := amv.ValidateStorage(w.DefaultClient, db.Spec.StorageType, db.Spec.Storage); err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("storage"), db.Name, err.Error()))
	}

	// Validate that the git-sync clone root path does not collide with any reserved mount path.
	if err := amv.ValidateGitInitRootPath((*dbapi.InitSpec)(unsafe.Pointer(db.Spec.Init)), oracleReservedVolumesMountPaths); err != nil {
		allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("init"), db.Name, err.Error()))
	}
	allErr = append(allErr, oracleValidateArchiver(db)...)
	if len(allErr) == 0 {
		return nil
	}
	return allErr
}

func ValidateConfigContent(content []byte, source string) error {
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.Split(line, "=")
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return fmt.Errorf("invalid config in %s at line %d: expected key=value", source, lineNo)
		}
		parts[0] = strings.TrimSpace(parts[0])
		parts[1] = strings.TrimSpace(parts[1])
		if strings.Contains(parts[0], " ") || strings.Contains(parts[1], " ") {
			return fmt.Errorf("invalid config in %s at line %d: spaces are not allowed", source, lineNo)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("failed to parse config in %s: %w", source, err)
	}
	return nil
}

// reserved volume and volumes mounts for oracle
var oracleReservedVolumes = []string{
	kubedb.OracleDataVolume,
	kubedb.OracleVolumeScripts,
	kubedb.GitSecretVolume,
}

var oracleReservedVolumesMountPaths = []string{
	kubedb.OracleDataDir,
	kubedb.OracleVolumeMountScripts,
	kubedb.GitSecretMountPath,
}

func (w *OracleCustomWebhook) oracleValidateVersion(db *olddbapi.Oracle) error {
	var oracleVersion catalog.OracleVersion

	if err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: db.Spec.Version,
	}, &oracleVersion); err != nil {
		return err
	}
	if err := oracleVersion.ValidateSpecs(); err != nil {
		return err
	}
	if db.Spec.Mode == olddbapi.OracleModeDataGuard {
		if err := oracleVersion.ValidateDataGuardSpecs(); err != nil {
			return err
		}
	}
	return nil
}

func oracleValidateVolumes(podTemplate *ofst.PodTemplateSpec) error {
	if podTemplate == nil {
		return nil
	}
	if podTemplate.Spec.Volumes == nil {
		return nil
	}

	for _, rv := range oracleReservedVolumes {
		for _, ugv := range podTemplate.Spec.Volumes {
			if ugv.Name == rv {
				return errors.New("Can't use a reserved volume name: " + rv)
			}
		}
	}

	return nil
}

func oracleValidateVolumesMountPaths(podTemplate *ofst.PodTemplateSpec) error {
	if podTemplate == nil {
		return nil
	}

	if podTemplate.Spec.Containers != nil {
		// Check container volume mounts
		for _, rvmp := range oracleReservedVolumesMountPaths {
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
		for _, rvmp := range oracleReservedVolumesMountPaths {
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

var forbiddenOracleEnvVars = []string{
	kubedb.OracleEnvUserName,
	kubedb.OracleEnvPassword,
	kubedb.OracleEnvOracleSID,
	kubedb.OracleEnvDataDir,
}

func (w *OracleCustomWebhook) validateEnvsForAllContainers(oracle *olddbapi.Oracle) error {
	var err error
	for _, container := range oracle.Spec.PodTemplate.Spec.Containers {
		if errC := amv.ValidateEnvVar(container.Env, forbiddenOracleEnvVars, olddbapi.ResourceKindOracle); errC != nil {
			if err == nil {
				err = errC
			} else {
				err = errors.Wrap(err, errC.Error())
			}
		}
	}
	return err
}

// oracleValidateArchiver checks what a restore from an OracleArchiver needs
// before the database is created, so it fails at admission and not in the
// restore job.
func oracleValidateArchiver(db *olddbapi.Oracle) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")

	ini := db.Spec.Init
	if ini == nil || ini.Archiver == nil {
		return errs
	}
	a := ini.Archiver
	if a.RecoveryTimestamp.IsZero() {
		errs = append(errs, field.Required(spec.Child("init", "archiver", "recoveryTimestamp"), "recoveryTimestamp is required"))
	} else if a.RecoveryTimestamp.After(time.Now()) {
		errs = append(errs, field.Invalid(spec.Child("init", "archiver", "recoveryTimestamp"), a.RecoveryTimestamp.UTC().Format(time.RFC3339),
			"recoveryTimestamp is in the future; no backup can cover it yet"))
	}
	if a.FullDBRepository == nil || a.FullDBRepository.Name == "" {
		errs = append(errs, field.Required(spec.Child("init", "archiver", "fullDBRepository"), "fullDBRepository is required to restore an Oracle"))
	}
	if a.EncryptionSecret == nil || a.EncryptionSecret.Name == "" {
		errs = append(errs, field.Required(spec.Child("init", "archiver", "encryptionSecret"), "encryptionSecret is required to read the encrypted backup"))
	}
	// A DataGuard Oracle is restored into its primary and its standbys are
	// rebuilt from it, so there is nothing for replicationStrategy to choose;
	// reject it instead of silently ignoring it.
	if a.ReplicationStrategy != nil {
		errs = append(errs, field.Forbidden(spec.Child("init", "archiver", "replicationStrategy"), "replicationStrategy is not supported for Oracle"))
	}
	return errs
}

func oracleValidateArchiverImmutability(oldDB, db *olddbapi.Oracle) field.ErrorList {
	if oldDB.Spec.Init == nil || !oldDB.Spec.Init.Initialized {
		return nil
	}
	var newArchiver *olddbapi.ArchiverRecovery
	if db.Spec.Init != nil {
		newArchiver = db.Spec.Init.Archiver
	}
	if !reflect.DeepEqual(oldDB.Spec.Init.Archiver, newArchiver) {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "init", "archiver"),
			"init.archiver cannot be changed after the database was initialized")}
	}
	return nil
}
