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

	olddbapi "kubedb.dev/apimachinery/apis/kubedb/v1alpha2"

	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	ofstv2 "kmodules.xyz/offshoot-api/api/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestMilvusValidateInitContainerImages(t *testing.T) {
	podTemplate := func(containers ...core.Container) *ofstv2.PodTemplateSpec {
		return &ofstv2.PodTemplateSpec{Spec: ofstv2.PodSpec{InitContainers: containers}}
	}
	distributed := func(pt *ofstv2.PodTemplateSpec) *olddbapi.Milvus {
		return &olddbapi.Milvus{Spec: olddbapi.MilvusSpec{Topology: &olddbapi.MilvusTopology{
			Mode: ptr.To(olddbapi.MilvusMode("Distributed")),
			Distributed: &olddbapi.MilvusDistributedSpec{
				QueryNode: &olddbapi.MilvusNode{Groups: []olddbapi.MilvusNodeGroup{{Name: "a", PodTemplate: pt}}},
			},
		}}}
	}

	tests := []struct {
		name    string
		db      *olddbapi.Milvus
		wantErr bool
	}{
		{"no pod template", &olddbapi.Milvus{}, false},
		{"init container with image", &olddbapi.Milvus{Spec: olddbapi.MilvusSpec{PodTemplate: podTemplate(core.Container{Name: "x", Image: "busybox"})}}, false},
		{"init container without image", &olddbapi.Milvus{Spec: olddbapi.MilvusSpec{PodTemplate: podTemplate(core.Container{Name: "milvus-init"})}}, true},
		{"sriov init container in standalone pod template", &olddbapi.Milvus{Spec: olddbapi.MilvusSpec{PodTemplate: podTemplate(core.Container{Name: milvusSRIOVUserConfigInitContainer})}}, true},
		{"group init container without image", distributed(podTemplate(core.Container{Name: "x"})), true},
		{"group sriov init container", distributed(podTemplate(core.Container{Name: milvusSRIOVUserConfigInitContainer})), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := milvusValidateInitContainerImages(tt.db)
			if (len(errs) > 0) != tt.wantErr {
				t.Fatalf("wantErr=%v, got %v", tt.wantErr, errs)
			}
		})
	}
}

type mapperClient struct {
	client.Client
	mapper meta.RESTMapper
}

func (c mapperClient) RESTMapper() meta.RESTMapper { return c.mapper }

func TestMilvusValidateInternalMetaStorage(t *testing.T) {
	withEtcd := meta.NewDefaultRESTMapper([]schema.GroupVersion{olddbapi.SchemeGroupVersion})
	withEtcd.Add(olddbapi.SchemeGroupVersion.WithKind(olddbapi.ResourceKindEtcd), meta.RESTScopeNamespace)
	withoutEtcd := meta.NewDefaultRESTMapper(nil)

	tests := []struct {
		name    string
		mapper  meta.RESTMapper
		meta    *olddbapi.MetaStorageSpec
		wantErr bool
	}{
		{"internal with Etcd served", withEtcd, &olddbapi.MetaStorageSpec{}, false},
		{"internal without Etcd served", withoutEtcd, &olddbapi.MetaStorageSpec{}, true},
		{"unset without Etcd served", withoutEtcd, nil, true},
		{"external without Etcd served", withoutEtcd, &olddbapi.MetaStorageSpec{ExternallyManaged: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &MilvusCustomWebhook{DefaultClient: mapperClient{mapper: tt.mapper}}
			err := m.milvusValidateInternalMetaStorage(&olddbapi.Milvus{Spec: olddbapi.MilvusSpec{MetaStorage: tt.meta}})
			if (err != nil) != tt.wantErr {
				t.Fatalf("wantErr=%v, got %v", tt.wantErr, err)
			}
		})
	}
}
