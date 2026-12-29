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

package validator

import (
	"fmt"
	"time"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"

	kmapi "kmodules.xyz/client-go/api/v1"
)

const (
	// postgresGRPCCertDuration is the operator's default lifetime of the gRPC CA
	// and of the certificates it issues.
	postgresGRPCCertDuration = 5 * 365 * 24 * time.Hour
	// defaultCertRenewBefore mirrors lib.DefaultCertRenewBefore. pkg/lib is not
	// imported so that the webhooks don't pull in its dependencies.
	defaultCertRenewBefore = 5 * time.Minute
	// minCertDuration is the shortest duration cert-manager accepts.
	minCertDuration = time.Hour
)

// ValidatePostgresGRPCCertificates validates the grpc-ca, grpc-server and
// grpc-client entries of a Postgres TLS certificate list.
func ValidatePostgresGRPCCertificates(certs []kmapi.CertificateSpec) error {
	get := func(alias dbapi.PostgresCertificateAlias) *kmapi.CertificateSpec {
		_, cert := kmapi.GetCertificate(certs, string(alias))
		return cert
	}

	ca := get(dbapi.PostgresGRPCCaCert)
	customCA := ca != nil && ca.IssuerRef != nil
	caDuration := postgresGRPCCertDuration
	if ca != nil && ca.Duration != nil {
		caDuration = ca.Duration.Duration
	}
	if customCA && (ca.Duration != nil || ca.RenewBefore != nil) {
		return fmt.Errorf("duration and renewBefore of certificate %q can't be set together with its issuerRef", ca.Alias)
	}

	for _, alias := range []dbapi.PostgresCertificateAlias{dbapi.PostgresGRPCCaCert, dbapi.PostgresGRPCServerCert, dbapi.PostgresGRPCClientCert} {
		cert := get(alias)
		if cert == nil {
			continue
		}
		leaf := alias != dbapi.PostgresGRPCCaCert
		if leaf && cert.IssuerRef != nil {
			return fmt.Errorf("issuerRef can't be set on certificate %q, set it on %q so that both gRPC certificates share one CA", alias, dbapi.PostgresGRPCCaCert)
		}
		duration := postgresGRPCCertDuration
		if cert.Duration != nil {
			duration = cert.Duration.Duration
		}
		renewBefore := defaultCertRenewBefore
		if cert.RenewBefore != nil {
			renewBefore = cert.RenewBefore.Duration
		}
		if duration < minCertDuration {
			return fmt.Errorf("duration of certificate %q must be at least %s", alias, minCertDuration)
		}
		if renewBefore >= duration {
			return fmt.Errorf("renewBefore of certificate %q must be less than its duration", alias)
		}
		if leaf && !customCA && cert.Duration != nil && duration > caDuration {
			return fmt.Errorf("duration of certificate %q can't be longer than the gRPC CA's %s", alias, caDuration)
		}
	}
	return nil
}
