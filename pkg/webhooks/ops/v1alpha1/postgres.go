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
	"context"
	"fmt"
	"regexp"
	"strings"

	catalog "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	"kubedb.dev/apimachinery/apis/kubedb"
	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	opsapi "kubedb.dev/apimachinery/apis/ops/v1alpha1"
	opsutil "kubedb.dev/apimachinery/pkg/webhooks/ops"

	"github.com/pkg/errors"
	"gomodules.xyz/x/arrays"
	core "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/mergepatch"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	meta_util "kmodules.xyz/client-go/meta"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// SetupPostgresOpsRequestWebhookWithManager registers the webhook for PostgresOpsRequest in the manager.
func SetupPostgresOpsRequestWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).For(&opsapi.PostgresOpsRequest{}).
		WithValidator(&PostgresOpsRequestCustomWebhook{mgr.GetClient()}).
		Complete()
}

type PostgresOpsRequestCustomWebhook struct {
	DefaultClient client.Client
}

// log is for logging in this package.
var postgresLog = logf.Log.WithName("postgres-opsrequest")

var _ webhook.CustomValidator = &PostgresOpsRequestCustomWebhook{}

// ValidateCreate implements webhook.Validator so a webhook will be registered for the type
func (w *PostgresOpsRequestCustomWebhook) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	ops, ok := obj.(*opsapi.PostgresOpsRequest)
	if !ok {
		return nil, fmt.Errorf("expected an PostgresOpsRequest object but got %T", obj)
	}
	postgresLog.Info("validate create", "name", ops.Name)
	return nil, w.validateCreateOrUpdate(ops)
}

// ValidateUpdate implements webhook.Validator so a webhook will be registered for the type
func (w *PostgresOpsRequestCustomWebhook) ValidateUpdate(ctx context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	ops, ok := newObj.(*opsapi.PostgresOpsRequest)
	if !ok {
		return nil, fmt.Errorf("expected an PostgresOpsRequest object but got %T", newObj)
	}
	postgresLog.Info("validate update", "name", ops.Name)

	oldOps, ok := oldObj.(*opsapi.PostgresOpsRequest)
	if !ok {
		return nil, fmt.Errorf("expected an PostgresOpsRequest object but got %T", oldObj)
	}

	if err := validatePostgresOpsRequest(ops, oldOps); err != nil {
		return nil, err
	}
	if err := w.validateCreateOrUpdate(ops); err != nil {
		return nil, err
	}

	if isOpsReqCompleted(ops.Status.Phase) && !isOpsReqCompleted(oldOps.Status.Phase) { // just completed
		var db dbapi.Postgres
		err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{Name: ops.Spec.DatabaseRef.Name, Namespace: ops.Namespace}, &db)
		if err != nil {
			return nil, err
		}
		return nil, resumeDatabase(w.DefaultClient, &db)
	}
	return nil, nil
}

func (w *PostgresOpsRequestCustomWebhook) ValidateDelete(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	ops, ok := obj.(*opsapi.PostgresOpsRequest)
	if !ok {
		return nil, fmt.Errorf("expected an PostgresOpsRequest object but got %T", obj)
	}
	postgresLog.Info("validate delete", "name", ops.Name)

	// If an in-flight (not yet completed) ops is deleted, the database is still
	// Paused and nothing else resumes it, so it stays Paused forever. Resume it
	// here. Guard on !completed: ops are serialized per database, so an in-flight
	// ops is the one holding the pause; a completed ops has already resumed via
	// ValidateUpdate, and un-pausing then could clobber a different in-flight ops.
	if !isOpsReqCompleted(ops.Status.Phase) {
		var db dbapi.Postgres
		err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{Name: ops.Spec.DatabaseRef.Name, Namespace: ops.Namespace}, &db)
		if err != nil {
			if apierrors.IsNotFound(err) {
				// The database is gone (for example a concurrent WipeOut); nothing to resume.
				return nil, nil
			}
			return nil, err
		}
		return nil, resumeDatabase(w.DefaultClient, &db)
	}
	return nil, nil
}

func (w *PostgresOpsRequestCustomWebhook) validateCreateOrUpdate(req *opsapi.PostgresOpsRequest) error {
	if validType, _ := arrays.Contains(opsapi.PostgresOpsRequestTypeNames(), string(req.Spec.Type)); !validType {
		return field.Invalid(field.NewPath("spec").Child("type"), req.Name,
			fmt.Sprintf("defined OpsRequestType %s is not supported, supported types for Postgres are %s", req.Spec.Type, strings.Join(opsapi.PostgresOpsRequestTypeNames(), ", ")))
	}

	db, err := w.hasDatabaseRef(req)
	if err != nil {
		return field.Invalid(field.NewPath("spec").Child("databaseRef"), req.Name, err.Error())
	}

	var allErr field.ErrorList

	switch opsapi.PostgresOpsRequestType(req.GetRequestType()) {
	case opsapi.PostgresOpsRequestTypeRestart:

	case opsapi.PostgresOpsRequestTypeVerticalScaling:
		if err := w.validatePostgresVerticalScalingOpsRequest(db, req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("verticalScaling"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeHorizontalScaling:
		if err := w.validatePostgresHorizontalScalingOpsRequest(db, req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("horizontalScaling"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeReconfigure:
		if err := w.validatePostgresReconfigureOpsRequest(req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("configuration"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeUpdateVersion:
		if err := w.validatePostgresUpdateVersionOpsRequest(db, req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("updateVersion"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeReconfigureTLS:
		if err := w.validatePostgresReconfigureTLSOpsRequest(req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("tls"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeRotateAuth:
		if err := w.validatePostgresRotateAuthenticationOpsRequest(req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("authentication"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeStorageMigration:
		if err := w.validatePostgresStorageMigrationOpsRequest(req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("migration"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeVolumeExpansion:
		if err := w.validatePostgresVolumeExpansionOpsRequest(db, req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("volumeExpansion"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeReconnectStandby:
	case opsapi.PostgresOpsRequestTypeForceFailOver:
	case opsapi.PostgresOpsRequestTypeSetRaftKeyPair:
	case opsapi.PostgresOpsRequestTypeRotatePrincipalKey:
		if err := w.validatePostgresRotatePrincipalKeyOpsRequest(db, req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("rotatePrincipalKey"),
				req.Name,
				err.Error()))
		}
	case opsapi.PostgresOpsRequestTypeEnableWALEncryption:
		if err := w.validatePostgresEnableWALEncryptionOpsRequest(db, req); err != nil {
			allErr = append(allErr, field.Invalid(field.NewPath("spec").Child("enableWALEncryption"),
				req.Name,
				err.Error()))
		}
	}

	if len(allErr) == 0 {
		return nil
	}
	return apierrors.NewInvalid(schema.GroupKind{Group: "Postgresopsrequests.kubedb.com", Kind: "PostgresOpsRequest"}, req.Name, allErr)
}

// tdeKeyNameRegex mirrors the +kubebuilder:validation:Pattern on the ops
// KeyName fields. The key name is interpolated into pg_tde SQL executed as the
// Postgres superuser, so it must stay within a safe identifier charset; this is
// the admission-time backstop for that CRD pattern (and for older CRDs that
// predate the marker).
var tdeKeyNameRegex = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// validatePostgresRotatePrincipalKeyOpsRequest checks that the referenced
// database actually has TDE configured and that any supplied key name is safe.
func (w *PostgresOpsRequestCustomWebhook) validatePostgresRotatePrincipalKeyOpsRequest(db *dbapi.Postgres, req *opsapi.PostgresOpsRequest) error {
	if db.Spec.TDE == nil {
		return fmt.Errorf("RotatePrincipalKey requires spec.tde to be configured on the referenced Postgres %s/%s", db.Namespace, db.Name)
	}
	if s := req.Spec.RotatePrincipalKey; s != nil && s.KeyName != "" && !tdeKeyNameRegex.MatchString(s.KeyName) {
		return fmt.Errorf("spec.rotatePrincipalKey.keyName %q is invalid, it must match %s", s.KeyName, tdeKeyNameRegex.String())
	}
	return nil
}

// validatePostgresEnableWALEncryptionOpsRequest checks that the referenced
// database has TDE with a global (vault or kmip) provider, which WAL encryption
// requires, and that any supplied key name is safe.
func (w *PostgresOpsRequestCustomWebhook) validatePostgresEnableWALEncryptionOpsRequest(db *dbapi.Postgres, req *opsapi.PostgresOpsRequest) error {
	if db.Spec.TDE == nil {
		return fmt.Errorf("EnableWALEncryption requires spec.tde to be configured on the referenced Postgres %s/%s", db.Namespace, db.Name)
	}
	if db.Spec.TDE.KeyProvider.Vault == nil && db.Spec.TDE.KeyProvider.KMIP == nil {
		return fmt.Errorf("EnableWALEncryption requires a global (vault or kmip) key provider on the referenced Postgres %s/%s; the file keyring cannot back WAL encryption", db.Namespace, db.Name)
	}
	if s := req.Spec.EnableWALEncryption; s != nil && s.KeyName != "" && !tdeKeyNameRegex.MatchString(s.KeyName) {
		return fmt.Errorf("spec.enableWALEncryption.keyName %q is invalid, it must match %s", s.KeyName, tdeKeyNameRegex.String())
	}
	return nil
}

func (w *PostgresOpsRequestCustomWebhook) hasDatabaseRef(req *opsapi.PostgresOpsRequest) (*dbapi.Postgres, error) {
	postgres := &dbapi.Postgres{}
	if err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name:      req.GetDBRefName(),
		Namespace: req.GetNamespace(),
	}, postgres); err != nil {
		return nil, fmt.Errorf("spec.databaseRef %s/%s, is invalid or not found", req.GetNamespace(), req.GetDBRefName())
	}
	return postgres, nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresVerticalScalingOpsRequest(db *dbapi.Postgres, req *opsapi.PostgresOpsRequest) error {
	verticalScalingSpec := req.Spec.VerticalScaling
	if verticalScalingSpec == nil {
		return errors.New("`spec.verticalScaling` nil not supported in VerticalScaling type")
	}

	if verticalScalingSpec.Postgres == nil && verticalScalingSpec.Coordinator == nil && verticalScalingSpec.Arbiter == nil && verticalScalingSpec.ReadReplicas == nil {
		return errors.New("`spec.verticalScaling.Postgres`, `spec.verticalScaling.Coordinator`, `spec.verticalScaling.Arbiter`, `spec.verticalScaling.ReadReplica` at least any of them should be present in vertical scaling ops request")
	}
	if verticalScalingSpec.ReadReplicas != nil {
		for _, rrSpec := range verticalScalingSpec.ReadReplicas {
			if !hasReadReplica(db, rrSpec.Name) {
				return errors.New("referenced read replica " + rrSpec.Name + " is not found in database spec")
			}
		}
	}
	return nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresHorizontalScalingOpsRequest(db *dbapi.Postgres, req *opsapi.PostgresOpsRequest) error {
	horizontalScalingSpec := req.Spec.HorizontalScaling
	if horizontalScalingSpec == nil {
		return errors.New("`spec.horizontalScaling` nil not supported in HorizontalScaling type")
	}
	if horizontalScalingSpec.Replicas == nil && horizontalScalingSpec.ReadReplicas == nil && len(horizontalScalingSpec.DataCenters) == 0 {
		return errors.New("one of `spec.horizontalScaling.replicas`, `spec.horizontalScaling.readReplicas`, or `spec.horizontalScaling.dataCenters` has to be mentioned")
	}
	if horizontalScalingSpec.Replicas != nil && len(horizontalScalingSpec.ReadReplicas) > 0 {
		return errors.New("either `spec.horizontalScaling.Replicas` or `spec.horizontalScaling.readReplicas` can be provided at a time")
	}
	if len(horizontalScalingSpec.DataCenters) > 0 {
		// A distributed DC-DR Postgres is scaled per data center; a single global
		// replica count is meaningless across independent per-DC rafts.
		if horizontalScalingSpec.Replicas != nil || len(horizontalScalingSpec.ReadReplicas) > 0 {
			return errors.New("`spec.horizontalScaling.dataCenters` cannot be combined with `replicas` or `readReplicas`")
		}
		seen := map[string]bool{}
		for _, dc := range horizontalScalingSpec.DataCenters {
			if dc.ClusterName == "" {
				return errors.New("`spec.horizontalScaling.dataCenters[].clusterName` is required")
			}
			if seen[dc.ClusterName] {
				return fmt.Errorf("`spec.horizontalScaling.dataCenters` lists data center %q more than once", dc.ClusterName)
			}
			seen[dc.ClusterName] = true
			if dc.Replicas < 1 {
				return fmt.Errorf("`spec.horizontalScaling.dataCenters[%s].replicas` must be >= 1 (removing a data center is a topology change, not horizontal scaling)", dc.ClusterName)
			}
		}
	}
	if horizontalScalingSpec.Replicas != nil && *horizontalScalingSpec.Replicas <= 0 {
		return errors.New("`spec.horizontalScaling.Replicas` can't be less than or equal 0")
	}
	// A file keyring is local to one pod, so more than one replica cannot read the same
	// principal key. The Postgres webhook rejects such a database; reject the scale up
	// here as well, otherwise it is admitted and then halts the database.
	if db != nil && db.Spec.TDE != nil && db.Spec.TDE.KeyProvider.File != nil &&
		horizontalScalingSpec.Replicas != nil && *horizontalScalingSpec.Replicas > 1 {
		return errors.New("`spec.horizontalScaling.replicas` cannot exceed 1: the database uses a file TDE key provider, which is only valid for a single replica; use a vault or kmip key provider")
	}
	if horizontalScalingSpec.ReadReplicas != nil {
		for _, rrSpec := range horizontalScalingSpec.ReadReplicas {
			if rrSpec.Replicas != nil && *rrSpec.Replicas <= 0 {
				return errors.New("`spec.horizontalScaling.readReplica.replicas` can't be less than or equal 0")
			}
		}
	}

	return nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresReconfigureOpsRequest(req *opsapi.PostgresOpsRequest) error {
	reconfigureSpec := req.Spec.Configuration
	if reconfigureSpec == nil {
		return errors.New("`spec.configuration` nil not supported in Reconfigure type")
	}

	// Validate the applyConfig keys before the "at least one of ..." precondition below. An
	// unknown key makes applyConfigExistsForPostgres false, so checking the precondition first
	// would tell the user nothing was specified when they clearly specified applyConfig.
	for key, val := range req.Spec.Configuration.ApplyConfig {
		switch key {
		case kubedb.PostgresCustomConfigFile:
			// postgresql.conf settings; PostgreSQL reports bad entries itself on reload.
		case kubedb.PostgresCustomHBAFile:
			if err := dbapi.ValidateHBAConfig(val); err != nil {
				return fmt.Errorf("invalid %q in `spec.configuration.applyConfig`: %w", kubedb.PostgresCustomHBAFile, err)
			}
		default:
			return fmt.Errorf("invalid configuration source %q in `spec.configuration.applyConfig`; only %q and %q are allowed",
				key, kubedb.PostgresCustomConfigFile, kubedb.PostgresCustomHBAFile)
		}
	}

	if !req.Spec.Configuration.RemoveCustomConfig && req.Spec.Configuration.ConfigSecret == nil && !applyConfigExistsForPostgres(req.Spec.Configuration.ApplyConfig) && req.Spec.Configuration.Tuning == nil {
		return errors.New("at least one of `RemoveCustomConfig`, `ConfigSecret`, `Tuning` or `ApplyConfig` must be specified")
	}

	if req.Spec.Configuration.Restart == opsapi.ReconfigureRestartFalse && req.Spec.Configuration.RemoveCustomConfig {
		return errors.New("`spec.configuration.restart: false` is not allowed when `spec.configuration.removeCustomConfig: true` for postgres")
	}

	return nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresUpdateVersionOpsRequest(db *dbapi.Postgres, req *opsapi.PostgresOpsRequest) error {
	updateVersionSpec := req.Spec.UpdateVersion
	if updateVersionSpec == nil {
		return errors.New("`spec.updateVersion` nil not supported in UpdateVersion type")
	}
	if req.Status.Phase == opsapi.OpsRequestPhasePending || req.Status.Phase == "" {
		yes, err := IsUpgradable(w.DefaultClient, catalog.ResourceKindPostgresVersion, db.Spec.Version, updateVersionSpec.TargetVersion)
		if err != nil {
			return err
		}
		if !yes {
			return fmt.Errorf("upgrade from version %v to %v is not supported", db.Spec.Version, req.Spec.UpdateVersion.TargetVersion)
		}
	}

	postgresTargetVersion := &catalog.PostgresVersion{}
	err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: updateVersionSpec.TargetVersion,
	}, postgresTargetVersion)
	if err != nil {
		return err
	}

	sourceVersion := &catalog.PostgresVersion{}
	if err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: db.Spec.Version,
	}, sourceVersion); err != nil {
		return err
	}

	if sourceVersion.Spec.DB.BaseOS != "" && postgresTargetVersion.Spec.DB.BaseOS != "" &&
		sourceVersion.Spec.DB.BaseOS != postgresTargetVersion.Spec.DB.BaseOS {
		return fmt.Errorf(
			"upgrading between different base OS variants is not allowed: "+
				"current version %q uses baseOS %q but target version %q uses baseOS %q",
			db.Spec.Version, sourceVersion.Spec.DB.BaseOS,
			updateVersionSpec.TargetVersion, postgresTargetVersion.Spec.DB.BaseOS,
		)
	}
	if sourceVersion.Spec.Distribution != "" && postgresTargetVersion.Spec.Distribution != "" &&
		sourceVersion.Spec.Distribution != postgresTargetVersion.Spec.Distribution {
		return fmt.Errorf(
			"upgrading between different distributions is not allowed: "+
				"current version %q uses distribution %q but target version %q uses distribution %q",
			db.Spec.Version, sourceVersion.Spec.Distribution,
			updateVersionSpec.TargetVersion, postgresTargetVersion.Spec.Distribution,
		)
	}
	return validatePostgresVersionCapabilitiesPreserved(sourceVersion, postgresTargetVersion)
}

// postgresVersionHasExtensionTag is the fallback signal for catalog entries that do not
// declare spec.db.extensions yet: extension-bundled images carry an "-ext" tag suffix
// (e.g. appscode-images/postgres-enterprise:16.10-alpine-ext) and the plain image of the
// same version does not bundle those extensions.
func postgresVersionHasExtensionTag(pv *catalog.PostgresVersion) bool {
	image := strings.SplitN(pv.Spec.DB.Image, "@", 2)[0]
	return strings.HasSuffix(image, "-ext")
}

// validatePostgresVersionCapabilitiesPreserved rejects upgrades that would drop a
// capability the current image provides. The version-level checks (distribution,
// baseOS, updateConstraints) do not see bundled extensions, so a database could be
// moved onto an image that no longer ships an extension it depends on.
//
// When the source PostgresVersion declares spec.db.extensions, every one of them must be
// declared by the target. Entries that declare nothing fall back to the "-ext" image tag.
func validatePostgresVersionCapabilitiesPreserved(source, target *catalog.PostgresVersion) error {
	if len(source.Spec.DB.Extensions) > 0 {
		missing := sets.New[string](source.Spec.DB.Extensions...).Difference(sets.New[string](target.Spec.DB.Extensions...))
		if missing.Len() > 0 {
			return fmt.Errorf("upgrading from %q to %q is not allowed: %q bundles extensions [%s] that %q does not list in spec.db.extensions",
				source.Name, target.Name, source.Name, strings.Join(sets.List(missing), ", "), target.Name)
		}
	} else if postgresVersionHasExtensionTag(source) && !postgresVersionHasExtensionTag(target) && len(target.Spec.DB.Extensions) == 0 {
		return fmt.Errorf("upgrading from %q to %q is not allowed: %q bundles PostgreSQL extensions but %q does not",
			source.Name, target.Name, source.Name, target.Name)
	}
	if source.Spec.TDE != nil && target.Spec.TDE == nil {
		return fmt.Errorf("upgrading from %q to %q is not allowed: %q supports pg_tde but %q does not",
			source.Name, target.Name, source.Name, target.Name)
	}
	return nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresReconfigureTLSOpsRequest(req *opsapi.PostgresOpsRequest) error {
	tls := req.Spec.TLS
	if tls == nil {
		return errors.New("`spec.tls` nil not supported in ReconfigureTLS type")
	}

	return nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresRotateAuthenticationOpsRequest(req *opsapi.PostgresOpsRequest) error {
	db := &dbapi.Postgres{}
	err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{Name: req.GetDBRefName(), Namespace: req.GetNamespace()}, db)
	if err != nil {
		return errors.Wrap(err, fmt.Sprintf("failed to get postgres: %s/%s", req.Namespace, req.Spec.DatabaseRef.Name))
	}

	authSpec := req.Spec.Authentication
	if authSpec != nil && authSpec.SecretRef != nil {
		if err := validateRotateAuthSecretRef(context.TODO(), w.DefaultClient, req.Namespace, authSpec.SecretRef, db.GetAuthSecretName(), dbapi.IsVirtualAuthSecretReferred(db.Spec.AuthSecret)); err != nil {
			return err
		}
	}

	return nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresStorageMigrationOpsRequest(req *opsapi.PostgresOpsRequest) error {
	db := &dbapi.Postgres{}
	err := w.DefaultClient.Get(context.TODO(), types.NamespacedName{Name: req.GetDBRefName(), Namespace: req.GetNamespace()}, db)
	if err != nil {
		return errors.Wrap(err, fmt.Sprintf("failed to get postgres: %s/%s", req.Namespace, req.Spec.DatabaseRef.Name))
	}

	if req.Spec.Migration == nil {
		return errors.New("spec.migration is required for StorageMigration type")
	}
	if req.Spec.Migration.StorageClassName == nil {
		return errors.New("spec.migration.storageClassName is required")
	}
	if req.Spec.Timeout == nil {
		// timeout is required for Storage Migration ops request because it's a long-running operation
		// default timeout is len(pods) * 5 minute
		return errors.New("spec.timeout is required for Storage Migration ops request,adjust timeout according to the size of your database")
	}
	if db.Spec.Storage == nil || db.Spec.Storage.StorageClassName == nil {
		return fmt.Errorf("db.Spec.Storage.StorageClassName can't be nil in the database yaml")
	}
	// check new storageClass
	var newstorage, oldstorage storagev1.StorageClass
	err = w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: *req.Spec.Migration.StorageClassName,
	}, &newstorage)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return errors.Wrap(err, fmt.Sprintf("storage class %s not found", *req.Spec.Migration.StorageClassName))
		}
		return err
	}

	err = w.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: db.GetStorageClassName(),
	}, &oldstorage)
	if err != nil {
		return err
	}

	if *oldstorage.VolumeBindingMode == storagev1.VolumeBindingWaitForFirstConsumer {
		if *newstorage.VolumeBindingMode != storagev1.VolumeBindingWaitForFirstConsumer {
			return errors.New(fmt.Sprintf("volume binding mode should be WaitForFirstConsumer for %s storageClass", newstorage.Name))
		}
	}

	return nil
}

func (w *PostgresOpsRequestCustomWebhook) validatePostgresVolumeExpansionOpsRequest(db *dbapi.Postgres, req *opsapi.PostgresOpsRequest) error {
	if req.Spec.VolumeExpansion == nil {
		return errors.New("`spec.volumeExpansion` field is required, can not be nil.")
	}

	if req.Spec.VolumeExpansion.Postgres == nil && req.Spec.VolumeExpansion.Arbiter == nil {
		return errors.New("at least one of `spec.volumeExpansion.postgres` or `spec.volumeExpansion.arbiter` must be specified in volume expansion ops request")
	}

	if req.Spec.VolumeExpansion.Postgres != nil {
		if err := opsutil.ValidateStorageExpansion(db.Spec.Storage, req.Spec.VolumeExpansion.Postgres, req.Status.Phase, "Postgres"); err != nil {
			return err
		}
	}
	if req.Spec.VolumeExpansion.Arbiter != nil {
		if db.Spec.Arbiter == nil || db.Spec.Arbiter.Resources.Requests.Storage() == nil {
			return errors.New("arbiter storage is not configured for this Postgres")
		}
		curArbiter, ok := db.Spec.Arbiter.Resources.Requests[core.ResourceStorage]
		if !ok {
			return errors.New("failed to parse current arbiter storage size")
		}
		if (req.Status.Phase == opsapi.OpsRequestPhasePending || req.Status.Phase == "") && curArbiter.Cmp(*req.Spec.VolumeExpansion.Arbiter) >= 0 {
			return fmt.Errorf("desired arbiter storage size must be greater than current arbiter storage. Current arbiter storage: %v", curArbiter.String())
		}
	}

	return nil
}

// applyConfigExistsForPostgres reports whether the request carries any recognised config key.
// Either key counts on its own: a Reconfigure may touch only postgresql.conf settings, only
// pg_hba.conf rules, or both. Checking user.conf alone made an hba-only request look empty and
// fail the "at least one of ..." precondition.
func applyConfigExistsForPostgres(applyConfig map[string]string) bool {
	if applyConfig == nil {
		return false
	}
	if _, exists := applyConfig[kubedb.PostgresCustomConfigFile]; exists {
		return true
	}
	_, exists := applyConfig[kubedb.PostgresCustomHBAFile]
	return exists
}

func validatePostgresOpsRequest(req *opsapi.PostgresOpsRequest, oldReq *opsapi.PostgresOpsRequest) error {
	preconditions := meta_util.PreConditionSet{Set: sets.New[string]("spec")}
	_, err := meta_util.CreateStrategicPatch(oldReq, req, preconditions.PreconditionFunc()...)
	if err != nil {
		if mergepatch.IsPreconditionFailed(err) {
			return fmt.Errorf("%v.%v", err, preconditions.Error())
		}
		return err
	}
	return nil
}

func hasReadReplica(db *dbapi.Postgres, replica string) bool {
	for _, r := range db.Spec.ReadReplicas {
		if r.Name == replica {
			return true
		}
	}
	return false
}
