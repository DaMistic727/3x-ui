package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

func TestClientMigrationControllerEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	if err := database.GetDB().Create(&model.ClientRecord{
		Email:  "alice@example.com",
		SubID:  "sub-alice",
		UUID:   "11111111-2222-3333-4444-555555555555",
		Enable: true,
	}).Error; err != nil {
		t.Fatalf("seed client: %v", err)
	}

	router := gin.New()
	ctrl := NewClientController(router.Group("/panel/api/clients"))
	// Reset restart flag before exercising migration endpoints.
	_ = ctrl.xrayService.IsNeedRestartAndSetFalse()

	postJSON := func(path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal %s: %v", path, err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		return resp
	}

	t.Run("preview returns resolved URL without writing to DB", func(t *testing.T) {
		resp := postJSON("/panel/api/clients/migration/preview", service.ClientMigrationRequest{
			Mode:   service.ClientMigrationModeTemplate,
			Scope:  service.ClientMigrationScopeSelected,
			Emails: []string{"alice@example.com"},
			URL:    "https://remna.example.com/sub/{{SUB_ID}}",
		})
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", resp.Code, resp.Body.String())
		}
		var env struct {
			Success bool                                   `json:"success"`
			Obj     service.ClientMigrationPreviewResponse `json:"obj"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode preview: %v", err)
		}
		if !env.Success || !env.Obj.CanApply || env.Obj.ReadyCount != 1 {
			t.Fatalf("unexpected preview envelope: %+v", env)
		}
		var rec model.ClientRecord
		_ = database.GetDB().Where("email = ?", "alice@example.com").First(&rec).Error
		if rec.SubMigrationUrl != "" {
			t.Fatalf("preview mutated DB: %q", rec.SubMigrationUrl)
		}
	})

	t.Run("apply requires previewToken and updates migration URL without triggering Xray restart", func(t *testing.T) {
		mappingReq := service.ClientMigrationRequest{
			Mode:         service.ClientMigrationModeMapping,
			ImportFormat: "csv",
			ImportData:   "subId,url\nsub-alice,https://remna.example.com/api/sub/rw-1\n",
		}
		// Apply without previewToken must fail.
		noTokenResp := postJSON("/panel/api/clients/migration/apply", mappingReq)
		var noTokenEnv struct {
			Success bool `json:"success"`
		}
		if err := json.Unmarshal(noTokenResp.Body.Bytes(), &noTokenEnv); err != nil || noTokenEnv.Success {
			t.Fatalf("expected apply without previewToken to fail, got body=%s", noTokenResp.Body.String())
		}

		// Preview then apply with returned previewToken.
		prevResp := postJSON("/panel/api/clients/migration/preview", mappingReq)
		var prevEnv struct {
			Success bool                                   `json:"success"`
			Obj     service.ClientMigrationPreviewResponse `json:"obj"`
		}
		if err := json.Unmarshal(prevResp.Body.Bytes(), &prevEnv); err != nil || !prevEnv.Success || prevEnv.Obj.PreviewToken == "" {
			t.Fatalf("preview mapping failed: %+v body=%s", prevEnv, prevResp.Body.String())
		}

		mappingReq.PreviewToken = prevEnv.Obj.PreviewToken
		resp := postJSON("/panel/api/clients/migration/apply", mappingReq)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", resp.Code, resp.Body.String())
		}
		var env struct {
			Success bool                                 `json:"success"`
			Obj     service.ClientMigrationApplyResponse `json:"obj"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode apply: %v", err)
		}
		if !env.Success || env.Obj.Updated != 1 {
			t.Fatalf("unexpected apply envelope: %+v", env)
		}
		if ctrl.xrayService.IsNeedRestartAndSetFalse() {
			t.Fatal("subscription migration must not trigger Xray restart")
		}
		var rec model.ClientRecord
		_ = database.GetDB().Where("email = ?", "alice@example.com").First(&rec).Error
		if rec.SubMigrationUrl != "https://remna.example.com/api/sub/rw-1" || rec.SubID != "sub-alice" {
			t.Fatalf("unexpected record after apply: %+v", rec)
		}
	})

	t.Run("oversized payload is rejected", func(t *testing.T) {
		oversized := `{"mode":"mapping","importFormat":"csv","importData":"` + strings.Repeat("a", maxClientMigrationBodyBytes+1024) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/panel/api/clients/migration/preview", strings.NewReader(oversized))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		var env struct {
			Success bool `json:"success"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode oversized response: %v", err)
		}
		if env.Success {
			t.Fatal("expected oversized payload to be rejected")
		}
	})
}
