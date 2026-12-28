package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

func TestBundleFileNameUsesFirstRootAsset(t *testing.T) {
	cases := []struct {
		name   string
		assets []domain.BundleAssetRef
		want   string
	}{
		{"root name", []domain.BundleAssetRef{{ID: "dep", Name: "Dep"}, {ID: "wf", Name: "Release / LOOP", Root: true}}, "Release-LOOP" + domain.BundleFileSuffix},
		{"root id when unnamed", []domain.BundleAssetRef{{ID: "wf-1", Root: true}}, "wf-1" + domain.BundleFileSuffix},
		{"no usable name", []domain.BundleAssetRef{{ID: "...", Root: true}}, "loopforge" + domain.BundleFileSuffix},
		{"no root", nil, "loopforge" + domain.BundleFileSuffix},
	}
	for _, tc := range cases {
		got := bundleFileName(domain.Bundle{Manifest: domain.BundleManifest{Assets: tc.assets}})
		if got != tc.want {
			t.Errorf("%s: file name = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRespondBundleErrorMapsCodesToStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &bundleHandlers{}
	cases := map[string]int{
		domain.BundleErrItemNotFound:   http.StatusNotFound,
		domain.BundleErrForbidden:      http.StatusForbidden,
		domain.BundleErrSecretDetected: http.StatusUnprocessableEntity,
		domain.BundleErrTooLarge:       http.StatusRequestEntityTooLarge,
		domain.BundleErrConflict:       http.StatusConflict,
		"bundle_other":                 http.StatusBadRequest,
	}
	for code, want := range cases {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		h.respondBundleError(c, &domain.BundleError{Code: code, Message: code})
		if rec.Code != want {
			t.Errorf("%s: status = %d, want %d", code, rec.Code, want)
		}
	}
}
