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
	"testing"
	"time"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kmapi "kmodules.xyz/client-go/api/v1"
)

func TestValidatePostgresGRPCCertificates(t *testing.T) {
	d := func(v time.Duration) *metav1.Duration { return &metav1.Duration{Duration: v} }
	issuer := &core.TypedLocalObjectReference{Kind: "Issuer", Name: "ca"}
	year := 365 * 24 * time.Hour
	tests := []struct {
		name    string
		certs   []kmapi.CertificateSpec
		wantErr bool
	}{
		{name: "nothing set"},
		{name: "other aliases are ignored", certs: []kmapi.CertificateSpec{{Alias: "server", IssuerRef: issuer, Duration: d(time.Minute)}}},
		{name: "custom CA", certs: []kmapi.CertificateSpec{{Alias: "grpc-ca", IssuerRef: issuer}}},
		{name: "leaf duration", certs: []kmapi.CertificateSpec{{Alias: "grpc-server", Duration: d(year)}}},
		{name: "longer leaf under custom CA", certs: []kmapi.CertificateSpec{{Alias: "grpc-ca", IssuerRef: issuer}, {Alias: "grpc-server", Duration: d(10 * year)}}},
		{name: "leaf issuerRef", certs: []kmapi.CertificateSpec{{Alias: "grpc-client", IssuerRef: issuer}}, wantErr: true},
		{name: "leaf outlives our CA", certs: []kmapi.CertificateSpec{{Alias: "grpc-server", Duration: d(6 * year)}}, wantErr: true},
		{name: "too short", certs: []kmapi.CertificateSpec{{Alias: "grpc-server", Duration: d(time.Minute)}}, wantErr: true},
		{name: "renewBefore too long", certs: []kmapi.CertificateSpec{{Alias: "grpc-server", Duration: d(time.Hour), RenewBefore: d(time.Hour)}}, wantErr: true},
		{name: "duration of a custom CA", certs: []kmapi.CertificateSpec{{Alias: "grpc-ca", IssuerRef: issuer, Duration: d(year)}}, wantErr: true},
	}
	for _, tt := range tests {
		if err := ValidatePostgresGRPCCertificates(tt.certs); (err != nil) != tt.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
}
