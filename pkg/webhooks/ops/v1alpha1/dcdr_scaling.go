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
	"errors"
	"fmt"

	dbapi "kubedb.dev/apimachinery/apis/kubedb/v1"

	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// getDCDRPlacement returns the Member data centers of a DC-DR database's PlacementPolicy with their
// replica indices. It reads the policy unstructured, so any PlacementPolicy API version decodes.
func getDCDRPlacement(kc client.Client, ref *core.LocalObjectReference) (string, []dbapi.MySQLDCDRDataCenter, error) {
	if ref == nil || ref.Name == "" {
		return "", nil, errors.New("a DC-DR database needs spec.podTemplate.spec.podPlacementPolicy")
	}
	pp := &unstructured.Unstructured{}
	pp.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps.k8s.appscode.com", Version: "v1", Kind: "PlacementPolicy"})
	if err := kc.Get(context.TODO(), types.NamespacedName{Name: ref.Name}, pp); err != nil {
		return ref.Name, nil, fmt.Errorf("failed to get PlacementPolicy %q: %w", ref.Name, err)
	}
	rules, _, err := unstructured.NestedSlice(pp.Object, "spec", "clusterSpreadConstraint", "distributionRules")
	if err != nil {
		return ref.Name, nil, fmt.Errorf("PlacementPolicy %q: %w", ref.Name, err)
	}
	var placed []dbapi.MySQLDCDRDataCenter
	for _, r := range rules {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		if role, _, _ := unstructured.NestedString(m, "role"); role != "" && role != "Member" {
			continue
		}
		name, _, _ := unstructured.NestedString(m, "clusterName")
		dc := dbapi.MySQLDCDRDataCenter{Name: name}
		idx, _, _ := unstructured.NestedSlice(m, "replicaIndices")
		for _, v := range idx {
			switch n := v.(type) {
			case int64:
				dc.Ordinals = append(dc.Ordinals, int32(n))
			case float64:
				dc.Ordinals = append(dc.Ordinals, int32(n))
			}
		}
		placed = append(placed, dc)
	}
	return ref.Name, placed, nil
}

// dcdrScale returns the placement and spec.replicas a DC-DR HorizontalScaling leaves: member sets the
// total (its indices must already be placed), targets set the size of individual data centers.
func dcdrScale(placed []dbapi.MySQLDCDRDataCenter, cur int32, member *int32, targets map[string]int32) ([]dbapi.MySQLDCDRDataCenter, int32, error) {
	if (member == nil) == (len(targets) == 0) {
		return nil, 0, errors.New("set one of spec.horizontalScaling.member and spec.horizontalScaling.dataCenters")
	}
	if member != nil {
		if *member == cur {
			return nil, 0, fmt.Errorf("spec.horizontalScaling.member=%d equals the current spec.replicas", *member)
		}
		if _, err := dbapi.MySQLDCDRGroupSizes(placed, *member); err != nil {
			return nil, 0, fmt.Errorf("no room for member=%d: %w (add the new replica indices to the data center first, or use dataCenters)", *member, err)
		}
		return placed, *member, nil
	}
	sizes, err := dbapi.MySQLDCDRGroupSizes(placed, cur)
	if err != nil {
		return nil, 0, err
	}
	changed := false
	for dc, n := range targets {
		if sizes[dc] != n {
			changed = true
		}
	}
	if !changed {
		return nil, 0, errors.New("spec.horizontalScaling.dataCenters does not change the size of any data center")
	}
	return dbapi.DCDRScaledPlacement(placed, cur, targets)
}
