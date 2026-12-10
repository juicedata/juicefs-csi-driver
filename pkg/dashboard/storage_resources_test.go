/*
 * Copyright 2026 Juicedata Inc
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/secrets"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newTestSecretRouter(t *testing.T, objs ...runtime.Object) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1 scheme: %v", err)
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).Build()
	api := &API{
		secretManagementEnabled: true,
		cachedReader:            cli,
		mgrClient:               cli,
		secretSvc:               secrets.NewSecretService(cli, false),
	}
	router := gin.New()
	api.Handle(router.Group("/api/v1"))
	return router
}

func TestSecretAPIFilteringAndSanitization(t *testing.T) {
	jfsSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "juicefs-ee",
			Namespace: "default",
			Annotations: map[string]string{
				corev1.LastAppliedConfigAnnotation: `{"stringData":{"access-key":"AK","secret-key":"SK","token":"TOK"}}`,
				"example.com/keep":                 "yes",
			},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubectl-client-side-apply"}},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"name":       []byte("myfs"),
			"token":      []byte("tok"),
			"secret-key": []byte("sk"),
		},
	}
	csiSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "juicefs-pv-secret",
			Namespace: "kube-system",
			Labels:    map[string]string{common.JuicefsSecretLabelKey: "true"},
			Annotations: map[string]string{
				corev1.LastAppliedConfigAnnotation: `{"data":{"token":"dG9r"}}`,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"name": []byte("myfs"), "token": []byte("tok")},
	}
	saToken := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "default-token-abc",
			Namespace: "default",
		},
		Type: corev1.SecretTypeServiceAccountToken,
		Data: map[string][]byte{
			"token":     []byte("eyJhbGciOiJSUzI1NiJ9"),
			"ca.crt":    []byte("cert"),
			"namespace": []byte("default"),
		},
	}
	otherOpaqueToken := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "github-webhook",
			Namespace: "default",
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"token": []byte("ghp_xxx"),
		},
	}
	helmRelease := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sh.helm.release.v1.app.v1",
			Namespace: "default",
		},
		Type: corev1.SecretType("helm.sh/release.v1"),
		Data: map[string][]byte{"release": []byte("data")},
	}

	router := newTestSecretRouter(t, jfsSecret, csiSecret, saToken, otherOpaqueToken, helmRelease)

	// 1. GET /api/v1/secrets returns only JuiceFS secrets and strips last-applied-configuration & managedFields.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/secrets", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/secrets status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var summaries []secretSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &summaries); err != nil {
		t.Fatalf("unmarshal summaries: %v", err)
	}
	byName := make(map[string]secretSummary, len(summaries))
	for _, s := range summaries {
		byName[s.Metadata.Name] = s
	}
	if len(byName) != 2 {
		t.Fatalf("expected 2 JuiceFS secrets, got %d: %+v", len(byName), summaries)
	}
	ee, ok := byName["juicefs-ee"]
	if !ok {
		t.Fatalf("missing juicefs-ee in %+v", summaries)
	}
	if _, exists := ee.Metadata.Annotations[corev1.LastAppliedConfigAnnotation]; exists {
		t.Errorf("last-applied-configuration was not stripped from juicefs-ee")
	}
	if ee.Metadata.Annotations["example.com/keep"] != "yes" {
		t.Errorf("expected non-kubectl annotation to be preserved, got %v", ee.Metadata.Annotations)
	}
	if len(ee.Metadata.ManagedFields) != 0 {
		t.Errorf("managedFields was not stripped: %+v", ee.Metadata.ManagedFields)
	}
	csi, ok := byName["juicefs-pv-secret"]
	if !ok {
		t.Fatalf("missing juicefs-pv-secret in %+v", summaries)
	}
	if csi.Metadata.Annotations != nil {
		t.Errorf("expected nil annotations when only last-applied-configuration existed, got %v", csi.Metadata.Annotations)
	}
	if _, exists := jfsSecret.Annotations[corev1.LastAppliedConfigAnnotation]; !exists {
		t.Errorf("original Secret annotations were mutated")
	}

	// 2. GET /api/v1/secret/:ns/:name blocks service-account-token and non-JuiceFS opaque token secrets.
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/v1/secret/default/juicefs-ee", http.StatusOK},
		{"/api/v1/secret/default/default-token-abc", http.StatusNotFound},
		{"/api/v1/secret/default/github-webhook", http.StatusNotFound},
		{"/api/v1/secret/default/sh.helm.release.v1.app.v1", http.StatusNotFound},
	} {
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("GET %s status = %d, want %d (body=%s)", tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	// 3. GET /api/v1/secrets/basic returns only non-CSI Opaque secret names.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/secrets/basic?namespace=default", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/secrets/basic status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var names []string
	if err := json.Unmarshal(rec.Body.Bytes(), &names); err != nil {
		t.Fatalf("unmarshal names: %v", err)
	}
	wantNames := []string{"github-webhook", "juicefs-ee"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Errorf("GET /api/v1/secrets/basic = %v, want %v", names, wantNames)
	}
}
