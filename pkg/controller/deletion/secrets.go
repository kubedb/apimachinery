/*
Copyright AppsCode Inc. and Contributors

Licensed under the AppsCode Community License 1.0.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    https://github.com/appscode/licenses/raw/1.0.0/AppsCode-Community-1.0.0.md

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package deletion

import (
	"context"
	"encoding/json"

	kerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/sets"
)

var certificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

// syncSecrets applies the DeletionPolicy to every Secret of the DB, not only the persistent (auth)
// Secrets: the TLS certificate Secrets (the Secrets of the cert-manager Certificates the DB
// controls) and any other Secret the operator created for the DB, e.g. config Secrets.
//
//	Halt, DoNotTerminate, Delete -> keep them: remove the DB owner reference from every Secret
//	                                and a non-controller Certificate owner reference from the
//	                                TLS certificate Secrets.
//	WipeOut                      -> delete them: add the Certificate as a non-controller owner of
//	                                its Secret, and make the DB the owner of a Secret that carries
//	                                the DB's offshoot labels but has lost its owner, e.g. a Secret
//	                                kept by an earlier Halt and reused by the re-created DB.
//
// On WipeOut the DB owns both a Certificate and its Secret, so the garbage collector deletes them
// in parallel. When the Secret goes first, cert-manager issues it again for the Certificate that
// still exists, with no owner reference, and the new Secret is left behind. With the Certificate as
// a second owner, the garbage collector keeps the Secret until the Certificate is gone.
//
// The persistent Secrets and the Secrets used by peer DBs are left to wipeOut, which also checks
// that they are managed by KubeDB.
func syncSecrets(ctx context.Context, opts Options) error {
	ns := opts.DB.GetNamespace()
	certs, err := certificatesBySecret(ctx, opts)
	if err != nil {
		return err
	}
	secrets, err := opts.DynamicClient.Resource(secretGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}

	wipeOut := opts.DB.GetDeletionPolicy() == DeletionPolicyWipeOut
	var owner *metav1.OwnerReference
	skip := sets.New[string]()
	if wipeOut {
		if owner, err = buildOwnerRef(opts); err != nil {
			return err
		}
		if skip, err = secretsUsedByPeers(ctx, opts); err != nil {
			return err
		}
		skip.Insert(opts.DB.GetPersistentSecrets()...)
	}

	var errs []error
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		cert := certs[secret.GetName()]
		var refs []any
		if wipeOut {
			refs = wipeOutSecretRefs(opts, secret, cert, owner, skip)
		} else {
			refs = keepSecretRefs(opts, secret, cert)
		}
		if len(refs) == 0 {
			continue
		}
		if err := patchOwnerRefs(ctx, opts, secret.GetName(), refs); err != nil {
			errs = append(errs, err)
		}
	}
	return utilerrors.NewAggregate(errs)
}

// certificatesBySecret returns the cert-manager Certificates the DB controls, by spec.secretName.
// Without cert-manager it returns none.
func certificatesBySecret(ctx context.Context, opts Options) (map[string]*unstructured.Unstructured, error) {
	list, err := opts.DynamicClient.Resource(certificateGVR).Namespace(opts.DB.GetNamespace()).List(ctx, metav1.ListOptions{})
	if kerr.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	certs := map[string]*unstructured.Unstructured{}
	for i := range list.Items {
		cert := &list.Items[i]
		// KubeDB creates the Certificates of a DB with the DB as controller.
		if ctrl := metav1.GetControllerOfNoCopy(cert); ctrl == nil || ctrl.UID != opts.DB.GetUID() {
			continue
		}
		if name, _, _ := unstructured.NestedString(cert.Object, "spec", "secretName"); name != "" {
			certs[name] = cert
		}
	}
	return certs, nil
}

// keepSecretRefs returns the owner reference removals that keep the Secret after the DB is gone.
func keepSecretRefs(opts Options, secret, cert *unstructured.Unstructured) []any {
	var refs []any
	for _, r := range secret.GetOwnerReferences() {
		isDB := r.UID == opts.DB.GetUID()
		isCert := cert != nil && r.UID == cert.GetUID() && (r.Controller == nil || !*r.Controller)
		if isDB || isCert {
			refs = append(refs, map[string]any{"$patch": "delete", "uid": r.UID})
		}
	}
	return refs
}

// wipeOutSecretRefs returns the owner references to add so the Secret is deleted with the DB.
func wipeOutSecretRefs(opts Options, secret, cert *unstructured.Unstructured, owner *metav1.OwnerReference, skip sets.Set[string]) []any {
	var hasDB, hasCert, hasController bool
	for _, r := range secret.GetOwnerReferences() {
		hasDB = hasDB || r.UID == opts.DB.GetUID()
		hasCert = hasCert || (cert != nil && r.UID == cert.GetUID())
		hasController = hasController || (r.Controller != nil && *r.Controller)
	}

	if cert != nil {
		if hasCert {
			return nil
		}
		return []any{map[string]any{
			"apiVersion": certificateGVR.GroupVersion().String(),
			"kind":       "Certificate",
			"name":       cert.GetName(),
			"uid":        cert.GetUID(),
		}}
	}

	if hasDB || skip.Has(secret.GetName()) || len(opts.Selectors) == 0 ||
		!labels.SelectorFromSet(opts.Selectors).Matches(labels.Set(secret.GetLabels())) {
		return nil
	}
	ref := map[string]any{
		"apiVersion":         owner.APIVersion,
		"kind":               owner.Kind,
		"name":               owner.Name,
		"uid":                owner.UID,
		"blockOwnerDeletion": true,
	}
	if !hasController {
		ref["controller"] = true
	}
	return []any{ref}
}

// patchOwnerRefs applies owner reference changes with a strategic merge patch. ownerReferences of
// a core object merge by uid, so the patch adds or removes only the given references and cannot
// drop a concurrent change.
func patchOwnerRefs(ctx context.Context, opts Options, name string, refs []any) error {
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"ownerReferences": refs},
	})
	if err != nil {
		return err
	}
	_, err = opts.DynamicClient.Resource(secretGVR).Namespace(opts.DB.GetNamespace()).
		Patch(ctx, name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	if kerr.IsNotFound(err) {
		return nil
	}
	return err
}
