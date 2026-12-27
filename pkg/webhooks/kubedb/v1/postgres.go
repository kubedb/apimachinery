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
	"fmt"
	"path"
	"slices"
	"strings"

	catalogapi "kubedb.dev/apimachinery/apis/catalog/v1alpha1"
	"kubedb.dev/apimachinery/apis/kubedb"
	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"
	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"
	amv "kubedb.dev/apimachinery/pkg/validator"

	"github.com/Masterminds/semver/v3"
	"github.com/pkg/errors"
	"gomodules.xyz/pointer"
	kerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/mergepatch"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	core_util "kmodules.xyz/client-go/core/v1"
	meta_util "kmodules.xyz/client-go/meta"
	ofst "kmodules.xyz/offshoot-api/api/v1"
	psapi "kubeops.dev/petset/apis/apps/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// SetupPostgresWebhookWithManager registers the webhook for Postgres in the manager.
func SetupPostgresWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).For(&dbapi.Postgres{}).
		WithValidator(amv.WithServiceTemplateAliasWarnings(&PostgresCustomWebhook{DefaultClient: mgr.GetClient()}, dbapi.PrimaryServiceAlias, dbapi.StandbyServiceAlias, dbapi.ReadReplicaServiceAlias, dbapi.StatsServiceAlias)).
		WithDefaulter(&PostgresCustomWebhook{DefaultClient: mgr.GetClient()}).
		Complete()
}

type PostgresCustomWebhook struct {
	DefaultClient    client.Client
	StrictValidation bool
}

var pgLog = logf.Log.WithName("postgres-resource")

var _ webhook.CustomDefaulter = &PostgresCustomWebhook{}

func (wh *PostgresCustomWebhook) Default(ctx context.Context, obj runtime.Object) error {
	if isDeletionInProgress(obj) {
		return nil
	}
	db := obj.(*dbapi.Postgres)

	pgLog.Info("defaulting", "name", db.GetName())
	if db.Spec.Version == "" {
		return errors.New(`'spec.version' is missing`)
	}

	if db.Spec.Halted {
		if db.Spec.DeletionPolicy == dbapi.DeletionPolicyDoNotTerminate {
			return errors.New(`Can't halt, since termination policy is 'DoNotTerminate'`)
		}
		db.Spec.DeletionPolicy = dbapi.DeletionPolicyHalt
	}

	if db.Spec.Replicas == nil {
		db.Spec.Replicas = pointer.Int32P(1)
	}

	// A deletion in progress (the finalizer-removal patch on WipeOut) must never be
	// blocked on the referenced PostgresVersion catalog object still existing: the DB
	// already ran on it, there is nothing left to default, and requiring it here only
	// wedges the delete forever if the catalog entry is removed before the DB (N210).
	// Skipped ONLY for this case, gated strictly on DeletionTimestamp != nil.
	if db.DeletionTimestamp != nil {
		return nil
	}

	var postgresVersion catalogapi.PostgresVersion
	err := wh.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name: db.Spec.Version,
	}, &postgresVersion)
	if err != nil {
		return errors.Wrapf(err, "failed to get PostgresVersion: %s", db.Spec.Version)
	}

	if err := dbapi.SetDefaultsInNamespaceForVersion(ctx, wh.DefaultClient, db.Namespace, postgresVersion.Spec.SecurityContext.RunAsAnyNonRoot, &db.Spec, func() error { db.SetDefaults(&postgresVersion); return nil }); err != nil {
		return err
	}

	if db.Spec.TDE != nil {
		if db.Spec.TDE.Cipher == "" {
			db.Spec.TDE.Cipher = "aes_128"
		}
	}

	if db.Spec.License != nil {
		if db.Spec.License.SecretRef.Key == "" {
			db.Spec.License.SecretRef.Key = "license.pem"
		}
	}

	return nil
}

var _ webhook.CustomValidator = &PostgresCustomWebhook{}

var forbiddenPostgresEnvVars = []string{
	"POSTGRES_PASSWORD",
	"POSTGRES_USER",
}

var postgresReservedMountPaths = []string{
	kubedb.PostgresInitDir,
	kubedb.PostgresSharedMemoryDir,
	kubedb.PostgresDataDir,
	kubedb.PostgresCustomConfigDir,
	kubedb.PostgresRunScriptsDir,
	kubedb.PostgresRoleScriptsDir,
	kubedb.PostgresSharedScriptsDir,
	kubedb.PostgresSharedTlsVolumeMountPath,
}

var postgresReservedVolumes = []string{
	kubedb.PostgresInitVolumeName,
	kubedb.PostgresSharedMemoryVolumeName,
	kubedb.PostgresDataVolumeName,
	kubedb.PostgresCustomConfigVolumeName,
	kubedb.PostgresRunScriptsVolumeName,
	kubedb.PostgresRoleScriptsVolumeName,
	kubedb.PostgresSharedScriptsVolumeName,
	kubedb.PostgresSharedTlsVolumeName,
}

func (wh *PostgresCustomWebhook) validateEnvsForAllContainers(postgres *dbapi.Postgres) error {
	var err error
	for _, container := range postgres.Spec.PodTemplate.Spec.Containers {
		if errC := amv.ValidateEnvVar(container.Env, forbiddenPostgresEnvVars, dbapi.ResourceKindPostgres); errC != nil {
			if err == nil {
				err = errC
			} else {
				err = errors.Wrap(err, errC.Error())
			}
		}
	}
	return err
}

func (wh *PostgresCustomWebhook) validateVolumeMountsForAllContainers(postgres *dbapi.Postgres) error {
	var err error
	for _, container := range postgres.Spec.PodTemplate.Spec.Containers {
		if errC := amv.ValidateMountPaths(container.VolumeMounts, postgresReservedMountPaths); errC != nil {
			if err == nil {
				err = errC
			} else {
				err = errors.Wrap(err, errC.Error())
			}
		}
	}
	return err
}

func (wh *PostgresCustomWebhook) validateUpdate(obj, oldObj *dbapi.Postgres) error {
	preconditions := meta_util.PreConditionSet{
		Set: sets.New[string](
			"spec.storageType",
		),
	}
	// Once the database has been initialized, don't let update the "spec.init" section
	if oldObj.Spec.Init != nil && oldObj.Spec.Init.Initialized {
		preconditions.Insert("spec.init")
	}
	// Enabling or disabling TDE after creation is not supported: the principal-key
	// bootstrap and shared_preload_libraries composition only happen at
	// initialization, and dropping the provider would orphan the existing keys and
	// leave encrypted data unreadable. Reject the nil<->non-nil transition with a
	// clear message (this also avoids a nil-traversal in the strategic-patch
	// precondition when spec.tde becomes JSON null). Modifying the mutable knobs
	// (encryptWAL, enforceEncryption, defaultEncryptedTables) of an existing
	// spec.tde stays allowed and flows through an OpsRequest.
	if (oldObj.Spec.TDE == nil) != (obj.Spec.TDE == nil) {
		return fmt.Errorf("spec.tde cannot be added or removed after creation; it is a create-time setting")
	}
	// The TDE key provider and cipher are immutable once set: changing where the
	// principal key lives, or the algorithm, would orphan the existing keys and
	// leave already encrypted data unreadable. The mutable knobs (encryptWAL,
	// enforceEncryption, defaultEncryptedTables) are reconfigured through an
	// OpsRequest, which also performs the prerequisite key setup and restart.
	if oldObj.Spec.TDE != nil {
		preconditions.Insert("spec.tde.keyProvider")
		preconditions.Insert("spec.tde.cipher")
	}

	_, err := meta_util.CreateStrategicPatch(oldObj, obj, preconditions.PreconditionFunc()...)
	if err != nil {
		if mergepatch.IsPreconditionFailed(err) {
			return fmt.Errorf("%v.%v", err, preconditions.Error())
		}
		return err
	}
	return nil
}

func (wh *PostgresCustomWebhook) validateSpecForDB(postgres *dbapi.Postgres, pgVersion *catalogapi.PostgresVersion) error {
	// need to set the UserID and GroupID
	container := core_util.GetContainerByName(postgres.Spec.PodTemplate.Spec.Containers, kubedb.PostgresContainerName)
	if container == nil {
		return fmt.Errorf("postgres container %s not found", kubedb.PostgresContainerName)
	}
	if pgVersion.Spec.SecurityContext.RunAsUser != nil &&
		container.SecurityContext != nil &&
		pointer.Int64(container.SecurityContext.RunAsUser) != pointer.Int64(pgVersion.Spec.SecurityContext.RunAsUser) &&
		!pgVersion.Spec.SecurityContext.RunAsAnyNonRoot {
		return fmt.Errorf("can't change ContainerSecurityContext's RunAsUser for this Postgres Version. It has to be the defualt UserID. The default UserID for this Postgres Version is %v but Container's security context UserID is %v", pointer.Int64(pgVersion.Spec.SecurityContext.RunAsUser), pointer.Int64(container.SecurityContext.RunAsUser))
	}
	if pgVersion.Spec.SecurityContext.RunAsUser != nil &&
		container.SecurityContext != nil &&
		pointer.Int64(container.SecurityContext.RunAsGroup) != pointer.Int64(pgVersion.Spec.SecurityContext.RunAsUser) &&
		!pgVersion.Spec.SecurityContext.RunAsAnyNonRoot {
		return fmt.Errorf("can't change ContainerSecurityContext's RunAsGroup for this Postgres Version. It has to be the defualt GroupID. The default GroupID for this Postgres Version is %v but Container's security context GroupID is %v", pointer.Int64(pgVersion.Spec.SecurityContext.RunAsUser), pointer.Int64(container.SecurityContext.RunAsGroup))
	}

	if (postgres.Spec.ClientAuthMode == dbapi.ClientAuthModeCert) &&
		(postgres.Spec.SSLMode == dbapi.PostgresSSLModeDisable) {
		return fmt.Errorf("can't have %v set to postgres.spec.sslMode when postgres.spec.ClientAuthMode is set to %v",
			postgres.Spec.SSLMode, postgres.Spec.ClientAuthMode)
	}
	if (postgres.Spec.TLS != nil) &&
		(postgres.Spec.SSLMode == dbapi.PostgresSSLModeDisable) {
		return fmt.Errorf("can't have %v set to postgres.spec.sslMode when postgres.spec.TLS is set ",
			postgres.Spec.SSLMode)
	}
	if (postgres.Spec.SSLMode != "" && postgres.Spec.SSLMode != dbapi.PostgresSSLModeDisable) && postgres.Spec.TLS == nil {
		return fmt.Errorf("can't have %v set to postgres.Spec.SSLMode when postgres.Spec.TLS is null",
			postgres.Spec.SSLMode)
	}
	if postgres.Spec.Replication != nil {
		version, _ := semver.NewVersion(pgVersion.Spec.Version)
		majorVersion := version.Major()
		if postgres.Spec.Replication.WALLimitPolicy != dbapi.WALKeepSegment && postgres.Spec.Replication.WALLimitPolicy != dbapi.WALKeepSize && postgres.Spec.Replication.WALLimitPolicy != dbapi.ReplicationSlot {
			return fmt.Errorf("can't have %v set to postgres.Spec.Replication.WALLimitPolicy, supported values are %s, %s, %s",
				postgres.Spec.Replication.WALLimitPolicy, dbapi.WALKeepSegment, dbapi.WALKeepSize, dbapi.ReplicationSlot)
		}
		if majorVersion <= uint64(12) && postgres.Spec.Replication.WALLimitPolicy != dbapi.WALKeepSegment {
			return fmt.Errorf("can't have %v set to postgres.Spec.Replication.WALLimitPolicy when major postgresversion is less than 13",
				postgres.Spec.Replication.WALLimitPolicy)
		}
		if majorVersion > uint64(12) && postgres.Spec.Replication.WALLimitPolicy == dbapi.WALKeepSegment {
			return fmt.Errorf("can't have %v set to postgres.Spec.Replication.WALLimitPolicy when major postgresversion is more than 12",
				postgres.Spec.Replication.WALLimitPolicy)
		}
		if majorVersion <= uint64(12) && postgres.Spec.Replication.WALLimitPolicy == dbapi.WALKeepSegment && ptr.Deref(postgres.Spec.Replication.WalKeepSegment, 0) < 0 {
			return fmt.Errorf("walKeepSegment can't be less than 0")
		}
		if majorVersion > uint64(12) && postgres.Spec.Replication.WALLimitPolicy == dbapi.WALKeepSize && ptr.Deref(postgres.Spec.Replication.WalKeepSizeInMegaBytes, 0) < 0 {
			return fmt.Errorf("walKeepSize can't be less than 0")
		}
		if majorVersion > uint64(12) && postgres.Spec.Replication.WALLimitPolicy == dbapi.ReplicationSlot && ptr.Deref(postgres.Spec.Replication.MaxSlotWALKeepSizeInMegaBytes, 0) < -1 {
			return fmt.Errorf("maxSlotWALKeepSize can't be less than -1")
		}
	}
	// validate leader election configs
	// ==============> start
	lec := postgres.Spec.LeaderElection
	if lec != nil {
		if lec.ElectionTick <= lec.HeartbeatTick {
			return fmt.Errorf("ElectionTick must be greater than HeartbeatTick")
		}
		if lec.ElectionTick < 1 {
			return fmt.Errorf("ElectionTick must be greater than zero")
		}
		if lec.HeartbeatTick < 1 {
			return fmt.Errorf("HeartbeatTick must be greater than zero")
		}
	}
	// end <==============
	if err := wh.validateTDE(postgres, pgVersion); err != nil {
		return err
	}
	if err := wh.validateLicense(postgres, pgVersion); err != nil {
		return err
	}
	return nil
}

// validateTDE enforces the Transparent Data Encryption (pg_tde) invariants.
func (wh *PostgresCustomWebhook) validateTDE(postgres *dbapi.Postgres, pgVersion *catalogapi.PostgresVersion) error {
	tde := postgres.Spec.TDE
	if tde == nil {
		return nil
	}
	// The referenced version must be a Percona build that bundles pg_tde.
	if pgVersion.Spec.TDE == nil || !pgVersion.Spec.TDE.Supported {
		return fmt.Errorf("spec.tde is set but PostgresVersion %q does not support TDE (requires a Percona distribution with pg_tde)", pgVersion.Name)
	}
	// Exactly one key provider must be configured.
	kp := tde.KeyProvider
	providers := 0
	if kp.Vault != nil {
		providers++
	}
	if kp.KMIP != nil {
		providers++
	}
	if kp.File != nil {
		providers++
	}
	if providers != 1 {
		return fmt.Errorf("spec.tde.keyProvider must set exactly one of vault, kmip or file, got %d", providers)
	}
	// The CRD guarantees the sub-struct is present, not that its required fields
	// are non-empty. Catch empty required fields here so the operator fails fast at
	// admission instead of opaquely at pod bootstrap (a missing vault address or
	// token secret only surfaces as a keyless boot / crash-loop otherwise).
	switch {
	case kp.Vault != nil:
		if kp.Vault.Address == "" || kp.Vault.MountPath == "" || kp.Vault.TokenSecretRef.Name == "" {
			return fmt.Errorf("spec.tde.keyProvider.vault requires address, mountPath and tokenSecretRef.name to be set")
		}
	case kp.KMIP != nil:
		if kp.KMIP.Address == "" || kp.KMIP.Port <= 0 || kp.KMIP.CredentialSecretRef.Name == "" {
			return fmt.Errorf("spec.tde.keyProvider.kmip requires address, a valid port and credentialSecretRef.name to be set")
		}
	case kp.File != nil:
		if kp.File.Path == "" {
			return fmt.Errorf("spec.tde.keyProvider.file requires path to be set")
		}
	}
	// The file (local keyring) provider cannot back replication or WAL encryption.
	if kp.File != nil {
		if ptr.Deref(postgres.Spec.Replicas, 1) > 1 {
			return fmt.Errorf("spec.tde.keyProvider.file is only valid for a single replica (standalone); use vault or kmip for replicated clusters")
		}
		if postgres.Spec.Mode != nil && *postgres.Spec.Mode == dbapi.PostgreSQLModeRemoteReplica {
			return fmt.Errorf("spec.tde.keyProvider.file is not valid for a RemoteReplica; use a global vault or kmip provider")
		}
		if tde.EncryptWAL {
			return fmt.Errorf("spec.tde.encryptWAL requires a global vault or kmip provider, not a file keyring")
		}
		if err := validateTDEKeyringPath(kp.File.Path); err != nil {
			return err
		}
		// A physical backup does not carry the keyring (it lives outside PGDATA), so a
		// restored database would come up unable to read its own data.
		if postgres.Spec.Archiver != nil {
			return fmt.Errorf("spec.archiver is not supported with spec.tde.keyProvider.file: physical backups do not include the keyring file; use a vault or kmip key provider")
		}
	}
	// WAL encryption requires a global provider.
	if tde.EncryptWAL && kp.Vault == nil && kp.KMIP == nil {
		return fmt.Errorf("spec.tde.encryptWAL requires a global vault or kmip key provider")
	}
	// Cipher must be one of the supported algorithms.
	switch tde.Cipher {
	case "", "aes_128", "aes_256":
	default:
		return fmt.Errorf("spec.tde.cipher %q invalid, supported values are aes_128 and aes_256", tde.Cipher)
	}
	// The pg_tde release in the image may honour fewer ciphers than the API names;
	// pg_tde 2.1 creates 128-bit keys whatever is requested, so accepting aes_256
	// would leave the data under a weaker key than the spec claims.
	if ciphers := pgVersion.Spec.TDE.Ciphers; len(ciphers) > 0 {
		cipher := tde.Cipher
		if cipher == "" {
			cipher = "aes_128"
		}
		if !slices.Contains(ciphers, cipher) {
			return fmt.Errorf("spec.tde.cipher %q is not supported by PostgresVersion %q, supported values are %s", cipher, pgVersion.Name, strings.Join(ciphers, ", "))
		}
	}
	return nil
}

// validateLicense enforces the AppsCode Postgres Enterprise license invariants.
// A version that requires a license (spec.license.required = true) must have
// spec.license set, and conversely spec.license may only be set against a
// version that requires one; the field only exists to name where the license
// certificate is, it does not itself decide whether one is needed.
func (wh *PostgresCustomWebhook) validateLicense(postgres *dbapi.Postgres, pgVersion *catalogapi.PostgresVersion) error {
	versionRequiresLicense := pgVersion.Spec.License != nil && pgVersion.Spec.License.Required
	if postgres.Spec.License == nil {
		if versionRequiresLicense {
			return fmt.Errorf("PostgresVersion %q requires spec.license (a licensed AppsCode Postgres Enterprise build); set spec.license.secretRef to a Secret containing the license certificate under key \"license.pem\"", pgVersion.Name)
		}
		return nil
	}
	if !versionRequiresLicense {
		return fmt.Errorf("spec.license is set but PostgresVersion %q is not a licensed distribution (spec.license.required is not set)", pgVersion.Name)
	}
	if postgres.Spec.License.SecretRef.Name == "" {
		return fmt.Errorf("spec.license.secretRef.name must be set")
	}
	return nil
}

func (wh *PostgresCustomWebhook) validateVolumes(db *dbapi.Postgres) error {
	if db.Spec.PodTemplate.Spec.Volumes == nil {
		return nil
	}
	rsv := postgresReservedVolumes
	if db.Spec.TLS != nil && db.Spec.TLS.Certificates != nil {
		for _, c := range db.Spec.TLS.Certificates {
			rsv = append(rsv, db.CertificateName(dbapi.PostgresCertificateAlias(c.Alias)))
		}
	}

	return amv.ValidateVolumes(ofst.ConvertVolumes(db.Spec.PodTemplate.Spec.Volumes), rsv)
}

func (wh *PostgresCustomWebhook) validateReadReplicas(postgres *dbapi.Postgres) error {
	if len(postgres.Spec.ReadReplicas) == 0 {
		return nil
	}
	for i := range postgres.Spec.ReadReplicas {
		rr := &postgres.Spec.ReadReplicas[i]
		if rr.Name == "" {
			return fmt.Errorf("readReplica name is missing for readReplica at index %d", i)
		}
		if rr.Name == kubedb.NodeTypeArbiter {
			return fmt.Errorf("readReplica name %q can't be used for readReplica at index %d, this name is reserved", kubedb.NodeTypeArbiter, i)
		}
		if rr.Replicas == nil || ptr.Deref(rr.Replicas, 0) < 1 {
			return fmt.Errorf(`spec.readReplicas[%d].replicas "%d" invalid. Value must be greater than zero`, i, ptr.Deref(rr.Replicas, 0))
		}
	}
	for i := 0; i < len(postgres.Spec.ReadReplicas); i++ {
		for j := i + 1; j < len(postgres.Spec.ReadReplicas); j++ {
			if postgres.Spec.ReadReplicas[i].Name == postgres.Spec.ReadReplicas[j].Name {
				return fmt.Errorf("`postgres.spec.readreplicas` index %v and %v has same name, name should be different", i, j)
			}
		}
	}
	return nil
}

func (wh *PostgresCustomWebhook) validate(postgres *dbapi.Postgres) (admission.Warnings, error) {
	if postgres.Spec.Version == "" {
		return nil, errors.New(`'spec.version' is missing`)
	}
	var postgresVersion catalogapi.PostgresVersion
	var err error
	// See Default()'s and ValidateUpdate()'s matching guards (N210): skip ONLY the
	// version-existence check for a deletion in progress, so the finalizer-removal
	// patch is never wedged by an already-deleted PostgresVersion catalog entry. Every
	// other validation below still runs unconditionally.
	if postgres.DeletionTimestamp == nil {
		err = wh.DefaultClient.Get(context.TODO(), types.NamespacedName{
			Name: postgres.Spec.Version,
		}, &postgresVersion)
		if err != nil {
			return nil, err
		}
	}

	if postgres.Spec.Replicas == nil || ptr.Deref(postgres.Spec.Replicas, 0) < 1 {
		return nil, fmt.Errorf(`spec.replicas "%d" invalid. Value must be greater than zero`, ptr.Deref(postgres.Spec.Replicas, 0))
	}

	if err := wh.validateReadReplicas(postgres); err != nil {
		return nil, err
	}

	if err := wh.validateEnvsForAllContainers(postgres); err != nil {
		return nil, err
	}

	if postgres.Spec.StorageType == "" {
		return nil, fmt.Errorf(`'spec.storageType' is missing`)
	}
	if postgres.Spec.StorageType != dbapi.StorageTypeDurable && postgres.Spec.StorageType != dbapi.StorageTypeEphemeral {
		return nil, fmt.Errorf(`'spec.storageType' %s is invalid`, postgres.Spec.StorageType)
	}
	if err := amv.ValidateStorage(wh.DefaultClient, olddbapi.StorageType(postgres.Spec.StorageType), postgres.Spec.Storage); err != nil {
		return nil, err
	}

	if postgres.Spec.StandbyMode != nil {
		standByMode := *postgres.Spec.StandbyMode
		if standByMode != dbapi.HotPostgresStandbyMode &&
			standByMode != dbapi.WarmPostgresStandbyMode {
			return nil, fmt.Errorf(`spec.standbyMode "%s" invalid`, standByMode)
		}
	}

	if postgres.Spec.StreamingMode != nil {
		streamingMode := *postgres.Spec.StreamingMode
		if streamingMode != dbapi.AsynchronousPostgresStreamingMode &&
			streamingMode != dbapi.SynchronousPostgresStreamingMode {
			return nil, fmt.Errorf(`spec.streamingMode "%s" invalid`, streamingMode)
		}
	}

	if postgres.Spec.SynchronousReplicationConfig != nil {
		if postgres.Spec.StreamingMode == nil || *postgres.Spec.StreamingMode != dbapi.SynchronousPostgresStreamingMode {
			return nil, fmt.Errorf("spec.synchronousReplicationConfig is only valid when spec.streamingMode is %q", dbapi.SynchronousPostgresStreamingMode)
		}
		cfg := postgres.Spec.SynchronousReplicationConfig

		// UseWildcard and StandbyNames are mutually exclusive
		if cfg.UseWildcard != nil && *cfg.UseWildcard && len(cfg.StandbyNames) > 0 {
			return nil, fmt.Errorf("spec.synchronousReplicationConfig.useWildcard and standbyNames are mutually exclusive")
		}

		// Validate StandbyNames: no empty strings, no duplicates
		if len(cfg.StandbyNames) > 0 {
			seen := make(map[string]bool, len(cfg.StandbyNames))
			for _, name := range cfg.StandbyNames {
				if name == "" {
					return nil, fmt.Errorf("spec.synchronousReplicationConfig.standbyNames must not contain empty strings")
				}
				if seen[name] {
					return nil, fmt.Errorf("spec.synchronousReplicationConfig.standbyNames contains duplicate entry %q", name)
				}
				seen[name] = true
			}
		}

		if cfg.NumSyncReplicas != nil {
			if *cfg.NumSyncReplicas < 1 {
				return nil, fmt.Errorf("spec.synchronousReplicationConfig.numSyncReplicas must be >= 1, got %d", *cfg.NumSyncReplicas)
			}
			if len(cfg.StandbyNames) > 0 {
				// Explicit list: numSyncReplicas must not exceed the list length
				if *cfg.NumSyncReplicas > int32(len(cfg.StandbyNames)) {
					return nil, fmt.Errorf("spec.synchronousReplicationConfig.numSyncReplicas (%d) exceeds the number of standbyNames (%d)", *cfg.NumSyncReplicas, len(cfg.StandbyNames))
				}
			} else {
				// Auto-generated list: numSyncReplicas must be < total replicas to avoid
				// blocking all writes when a standby is down
				replicas := int32(1)
				if postgres.Spec.Replicas != nil {
					replicas = *postgres.Spec.Replicas
				}
				if *cfg.NumSyncReplicas >= replicas {
					return nil, fmt.Errorf("spec.synchronousReplicationConfig.numSyncReplicas (%d) must be less than spec.replicas (%d) to avoid blocking all writes if a standby goes down", *cfg.NumSyncReplicas, replicas)
				}
			}
		}
	}

	if postgres.Spec.ClientAuthMode == dbapi.ClientAuthModeScram && postgres.DeletionTimestamp == nil {
		if err := checkPgScramAuthMethodSupport(postgresVersion.Spec.Version); err != nil {
			return nil, err
		}
	}

	if postgres.Spec.Configuration != nil && len(postgres.Spec.Configuration.Inline) > 0 {
		if err := validatePostgresInlineConfig(postgres.Spec.Configuration.Inline); err != nil {
			return nil, err
		}
	}

	err = wh.validateVolumes(postgres)
	if err != nil {
		return nil, err
	}
	err = wh.validateVolumeMountsForAllContainers(postgres)
	if err != nil {
		return nil, err
	}

	// Guarded the same as the version-existence check above: postgresVersion is a zero
	// value while deleting, and validateSpecForDB dereferences its semver-parsed
	// Spec.Version unconditionally (would panic on an empty version string), so it must
	// not run against a zero value.
	if postgres.DeletionTimestamp == nil {
		err = wh.validateSpecForDB(postgres, &postgresVersion)
		if err != nil {
			return nil, err
		}
	}

	// if secret managed externally verify auth secret name is not empty
	if postgres.Spec.AuthSecret != nil &&
		postgres.Spec.AuthSecret.ExternallyManaged &&
		postgres.Spec.AuthSecret.Name == "" {
		return nil, fmt.Errorf(`for externallyManaged auth secret, user must configure "spec.authSecret.name"`)
	}

	if wh.StrictValidation && postgres.DeletionTimestamp == nil {

		// Check if postgresVersion is deprecated.
		// If deprecated, return error

		if postgresVersion.Spec.Deprecated {
			return nil, fmt.Errorf("postgres %s/%s is using deprecated version %v. Skipped processing",
				postgres.Namespace, postgres.Name, postgresVersion.Name)
		}

		if err := postgresVersion.ValidateSpecs(); err != nil {
			return nil, fmt.Errorf("postgres %s/%s is using invalid postgresVersion %v. Skipped processing. reason: %v", postgres.Namespace,
				postgres.Name, postgresVersion.Name, err)
		}
	}

	if postgres.Spec.DeletionPolicy == "" {
		return nil, fmt.Errorf(`'spec.deletionPolicy' is missing`)
	}

	if postgres.Spec.StorageType == dbapi.StorageTypeEphemeral && postgres.Spec.DeletionPolicy == dbapi.DeletionPolicyHalt {
		return nil, fmt.Errorf(`'spec.deletionPolicy: Halt' can not be used for 'Ephemeral' storage`)
	}

	monitorSpec := postgres.Spec.Monitor
	if monitorSpec != nil {
		if err := amv.ValidateMonitorSpec(monitorSpec); err != nil {
			return nil, err
		}
	}

	if err = amv.ValidateHealth(&postgres.Spec.HealthChecker); err != nil {
		return nil, err
	}
	if postgres.DeletionTimestamp == nil && postgres.IsRemoteReplica() && postgresVersion.Spec.Version < "13" {
		return nil, fmt.Errorf("remote replica is not currently supported for version bellow 13")
	}

	// Same reasoning as the PostgresVersion guard above (N210), for the PlacementPolicy a
	// distributed database references. A deletion in progress must never be blocked on that
	// object still existing: the database already ran on it and there is nothing left to
	// validate, but requiring it here wedges the delete FOREVER when the policy is removed
	// first. Reproduced live: deleting the PlacementPolicy before the Postgres left the CR
	// with a deletionTimestamp and a kubedb.com finalizer that could never be removed,
	// because every update to the object - including the finalizer-removal patch itself -
	// was denied with `PlacementPolicy "<name>" not found`. Recovering it required
	// re-creating the policy purely so the webhook would let the delete finish.
	if postgres.Spec.Distributed && postgres.DeletionTimestamp == nil {
		if postgres.Spec.PodTemplate.Spec.PodPlacementPolicy == nil {
			return nil, fmt.Errorf(`'spec.podPlacementPolicy' is required for distributed postgres`)
		}
		pp := psapi.PlacementPolicy{}
		err = wh.DefaultClient.Get(context.Background(), client.ObjectKey{Name: postgres.Spec.PodTemplate.Spec.PodPlacementPolicy.Name}, &pp)
		if err != nil {
			return nil, err
		}
		if pp.Spec.ClusterSpreadConstraint == nil {
			return nil, fmt.Errorf(`'spec.clusterSpreadConstraint' is required in %v/%v for distributed postgres`, pp.Namespace, pp.Name)
		}
	}

	return nil, nil
}

func (wh *PostgresCustomWebhook) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(obj) {
		return nil, nil
	}
	if err := amv.ValidateNameUniqueness(ctx, wh.DefaultClient, obj); err != nil {
		return nil, err
	}
	postgres, ok := obj.(*dbapi.Postgres)
	if !ok {
		return nil, fmt.Errorf("expected a Postgres but got a %T", obj)
	}
	pgLog.Info("validating", "name", postgres.GetName())
	// Need a validation on readReplica Name, can't set arbiter as read replica name
	return wh.validate(postgres)
}

func (wh *PostgresCustomWebhook) ValidateUpdate(ctx context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	if isDeletionInProgress(newObj) {
		return nil, nil
	}
	oldPostgres, ok := oldObj.(*dbapi.Postgres)
	if !ok {
		return nil, fmt.Errorf("expected a Postgres but got a %T", oldPostgres)
	}
	postgres, ok := newObj.(*dbapi.Postgres)
	if !ok {
		return nil, fmt.Errorf("expected a Postgres but got a %T", postgres)
	}

	// See validate()'s DeletionTimestamp guard (N210): the finalizer-removal patch on
	// WipeOut must not be blocked on the referenced PostgresVersion still existing.
	if postgres.DeletionTimestamp == nil {
		var postgresVersion catalogapi.PostgresVersion
		err := wh.DefaultClient.Get(context.TODO(), types.NamespacedName{
			Name: oldPostgres.Spec.Version,
		}, &postgresVersion)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to get PostgresVersion: %s", oldPostgres.Spec.Version)
		}
		if err := dbapi.SetDefaultsInNamespaceForVersion(ctx, wh.DefaultClient, oldPostgres.Namespace, postgresVersion.Spec.SecurityContext.RunAsAnyNonRoot, &oldPostgres.Spec, func() error { oldPostgres.SetDefaults(&postgresVersion); return nil }); err != nil {
			return nil, err
		}
	}
	if oldPostgres.Spec.AuthSecret == nil {
		oldPostgres.Spec.AuthSecret = postgres.Spec.AuthSecret
	}
	if err := wh.validateUpdate(postgres, oldPostgres); err != nil {
		return nil, fmt.Errorf("%v", err)
	}
	return wh.validate(postgres)
}

func (wh *PostgresCustomWebhook) ValidateDelete(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	postgres, ok := obj.(*dbapi.Postgres)
	if !ok {
		return nil, fmt.Errorf("expected a Postgres but got a %T", obj)
	}

	var pg dbapi.Postgres
	err := wh.DefaultClient.Get(context.TODO(), types.NamespacedName{
		Name:      postgres.Name,
		Namespace: postgres.Namespace,
	}, &pg)
	if err != nil && !kerr.IsNotFound(err) {
		return nil, errors.Wrapf(err, "failed to get Postgres: %s", postgres.Name)
	} else if err == nil && pg.Spec.DeletionPolicy == dbapi.DeletionPolicyDoNotTerminate {
		return nil, fmt.Errorf(`postgres "%v/%v" can't be terminated. To delete, change spec.deletionPolicy`, pg.Namespace, pg.Name)
	}
	return nil, nil
}

func checkPgScramAuthMethodSupport(v string) error {
	pgVersion, err := semver.NewVersion(v)
	if err != nil {
		return err
	}
	if pgVersion.Major() < 11 {
		return fmt.Errorf("scram auth method is available only for 11 or higher Versions")
	}
	return nil
}

// validatePostgresInlineConfig checks the keys of spec.configuration.inline (and the identically
// shaped applyConfig on a PostgresOpsRequest). Two keys are recognised:
//
//	user.conf     -> appended to postgresql.conf via include_if_exists
//	user_hba.conf -> spliced into $PGDATA/pg_hba.conf by the role scripts
//
// Anything else is rejected rather than silently dropped, which is what makes a mistyped key a
// visible failure instead of a cluster that starts fine and ignores every setting.
func validatePostgresInlineConfig(inline map[string]string) error {
	for key, val := range inline {
		switch key {
		case kubedb.PostgresCustomConfigFile:
			// postgresql.conf settings; PostgreSQL itself reports bad entries on reload.
		case kubedb.PostgresCustomHBAFile:
			if err := dbapi.ValidateHBAConfig(val); err != nil {
				return fmt.Errorf("invalid %q in spec.configuration.inline: %w", kubedb.PostgresCustomHBAFile, err)
			}
		default:
			return fmt.Errorf("invalid configuration source %q found in spec.configuration.inline; only %q and %q are allowed",
				key, kubedb.PostgresCustomConfigFile, kubedb.PostgresCustomHBAFile)
		}
	}
	return nil
}

// validateTDEKeyringPath checks the file key provider's path. It must be a clean
// absolute path on the persistent volume, but outside PGDATA: pg_tde keeps the
// keyring there so it survives a pod restart, and a keyring inside PGDATA would be
// removed or overwritten with the data directory.
func validateTDEKeyringPath(p string) error {
	const volume = "/var/pv/"
	if !path.IsAbs(p) || path.Clean(p) != p {
		return fmt.Errorf("spec.tde.keyProvider.file.path %q must be a clean absolute path", p)
	}
	if !strings.HasPrefix(p, volume) || strings.HasSuffix(p, "/") {
		return fmt.Errorf("spec.tde.keyProvider.file.path %q must be a file under %s so it persists across restarts", p, volume)
	}
	if p == "/var/pv/data" || strings.HasPrefix(p, "/var/pv/data/") {
		return fmt.Errorf("spec.tde.keyProvider.file.path %q must not be inside the data directory /var/pv/data", p)
	}
	return nil
}
