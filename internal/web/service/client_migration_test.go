package service

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func initMigrationTestDB(t *testing.T) {
	t.Helper()
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	settingSvc := &SettingService{}
	all, err := settingSvc.GetAllSetting()
	if err != nil {
		t.Fatalf("GetAllSetting: %v", err)
	}
	all.SubEnable = true
	all.SubHappAutoDetect = true
	if err := settingSvc.UpdateAllSetting(all, SecretClears{}); err != nil {
		t.Fatalf("UpdateAllSetting: %v", err)
	}
}

func seedMigrationClient(t *testing.T, email, subID, uuid string, tgID int64, migrationURL string) model.ClientRecord {
	t.Helper()
	rec := model.ClientRecord{
		Email:           email,
		SubID:           subID,
		UUID:            uuid,
		TgID:            tgID,
		Enable:          true,
		SubMigrationUrl: migrationURL,
	}
	if err := database.GetDB().Create(&rec).Error; err != nil {
		t.Fatalf("seed client %s: %v", email, err)
	}
	return rec
}

func TestClientMigrationTemplateSingleSelectedAndAll(t *testing.T) {
	initMigrationTestDB(t)
	seedMigrationClient(t, "alice@example.com", "sub-alice", "11111111-2222-3333-4444-555555555555", 101, "")
	seedMigrationClient(t, "bob+vip@example.com", "sub-bob", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", 0, "")

	svc := &ClientService{}
	settingSvc := &SettingService{}

	t.Run("single client literal Remnawave URL preview and apply", func(t *testing.T) {
		req := ClientMigrationRequest{
			Mode:   ClientMigrationModeTemplate,
			Scope:  ClientMigrationScopeSelected,
			Emails: []string{"alice@example.com"},
			URL:    "https://remna.example.com/api/sub/rw-token-1",
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if !prev.CanApply || prev.ReadyCount != 1 || prev.InvalidCount != 0 || prev.TotalTargeted != 1 {
			t.Fatalf("unexpected preview: %+v", prev)
		}
		if len(prev.Items) != 1 || prev.Items[0].ResolvedURL != "https://remna.example.com/api/sub/rw-token-1" {
			t.Fatalf("unexpected preview items: %+v", prev.Items)
		}

		res, err := svc.ApplySubscriptionMigration(req)
		if err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if res.Updated != 1 || res.Unchanged != 0 {
			t.Fatalf("unexpected apply result: %+v", res)
		}

		var got model.ClientRecord
		if err := database.GetDB().Where("email = ?", "alice@example.com").First(&got).Error; err != nil {
			t.Fatalf("reload alice: %v", err)
		}
		if got.SubMigrationUrl != "https://remna.example.com/api/sub/rw-token-1" || got.SubID != "sub-alice" {
			t.Fatalf("got (%q, %q), want migration URL updated and subId unchanged", got.SubMigrationUrl, got.SubID)
		}
	})

	t.Run("all clients template resolves variables contextually", func(t *testing.T) {
		req := ClientMigrationRequest{
			Mode:  ClientMigrationModeTemplate,
			Scope: ClientMigrationScopeAll,
			URL:   "new.example.com/sub/{{SUB_ID}}?email={{EMAIL}}&short={{SHORT_ID}}",
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if !prev.CanApply || prev.ReadyCount != 2 || prev.TotalTargeted != 2 {
			t.Fatalf("unexpected preview: %+v", prev)
		}
		if prev.Items[1].ResolvedURL != "https://new.example.com/sub/sub-bob?email=bob%2Bvip%40example.com&short=aaaaaaaa" {
			t.Fatalf("resolved bob URL = %q", prev.Items[1].ResolvedURL)
		}

		res, err := svc.ApplySubscriptionMigration(req)
		if err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if res.Updated != 2 {
			t.Fatalf("Updated = %d, want 2", res.Updated)
		}

		// Re-applying identical template reports unchanged.
		res2, err := svc.ApplySubscriptionMigration(req)
		if err != nil {
			t.Fatalf("second Apply: %v", err)
		}
		if res2.Updated != 0 || res2.Unchanged != 2 {
			t.Fatalf("second Apply = %+v, want 0 updated / 2 unchanged", res2)
		}
	})

	t.Run("unresolved placeholder fails preview and rolls back apply atomically", func(t *testing.T) {
		req := ClientMigrationRequest{
			Mode:  ClientMigrationModeTemplate,
			Scope: ClientMigrationScopeAll,
			URL:   "https://tg.example.com/sub/{{TELEGRAM_ID}}",
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if prev.CanApply || prev.InvalidCount != 1 || prev.ReadyCount != 1 {
			t.Fatalf("unexpected preview: %+v", prev)
		}
		if _, err := svc.ApplySubscriptionMigration(req); err == nil {
			t.Fatal("expected Apply to fail when one client lacks TELEGRAM_ID")
		}
		// Alice must keep her previous migration URL (atomic rollback).
		var alice model.ClientRecord
		if err := database.GetDB().Where("email = ?", "alice@example.com").First(&alice).Error; err != nil {
			t.Fatalf("reload alice: %v", err)
		}
		if alice.SubMigrationUrl != "https://new.example.com/sub/{{SUB_ID}}?email={{EMAIL}}&short={{SHORT_ID}}" {
			t.Fatalf("alice SubMigrationUrl mutated despite failed apply: %q", alice.SubMigrationUrl)
		}
	})

	t.Run("clear migration resets selected and all clients without touching subId", func(t *testing.T) {
		clearReq := ClientMigrationRequest{
			Mode:   ClientMigrationModeClear,
			Scope:  ClientMigrationScopeSelected,
			Emails: []string{"alice@example.com"},
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, clearReq)
		if err != nil {
			t.Fatalf("Preview clear: %v", err)
		}
		if !prev.CanApply || prev.ClearCount != 1 {
			t.Fatalf("unexpected clear preview: %+v", prev)
		}
		res, err := svc.ApplySubscriptionMigration(clearReq)
		if err != nil {
			t.Fatalf("Apply clear: %v", err)
		}
		if res.Cleared != 1 {
			t.Fatalf("Cleared = %d, want 1", res.Cleared)
		}

		var alice, bob model.ClientRecord
		_ = database.GetDB().Where("email = ?", "alice@example.com").First(&alice).Error
		_ = database.GetDB().Where("email = ?", "bob+vip@example.com").First(&bob).Error
		if alice.SubMigrationUrl != "" || alice.SubID != "sub-alice" {
			t.Fatalf("alice after clear = (%q, %q)", alice.SubMigrationUrl, alice.SubID)
		}
		if bob.SubMigrationUrl == "" {
			t.Fatal("bob should still have migration URL")
		}
	})
}

func TestClientMigrationCSVAndJSONMappingImport(t *testing.T) {
	initMigrationTestDB(t)
	seedMigrationClient(t, "a1@example.com", "sub-a", "11111111-1111-1111-1111-111111111111", 0, "")
	seedMigrationClient(t, "a2@example.com", "sub-a", "22222222-2222-2222-2222-222222222222", 0, "")
	seedMigrationClient(t, "b@example.com", "sub-b", "33333333-3333-3333-3333-333333333333", 0, "")

	svc := &ClientService{}
	settingSvc := &SettingService{}

	t.Run("CSV import with header, BOM, shared subId and unmatched entry", func(t *testing.T) {
		csvData := "\uFEFFsub_id,new_url\nsub-a,https://remna.example.com/sub/new-a\nsub-missing,https://remna.example.com/sub/ghost\n"
		req := ClientMigrationRequest{
			Mode:         ClientMigrationModeMapping,
			ImportFormat: "csv",
			ImportData:   csvData,
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview CSV: %v", err)
		}
		if !prev.CanApply || prev.ReadyCount != 2 || prev.UnmatchedCount != 1 || prev.InvalidCount != 0 {
			t.Fatalf("unexpected CSV preview: %+v", prev)
		}

		res, err := svc.ApplySubscriptionMigration(req)
		if err != nil {
			t.Fatalf("Apply CSV: %v", err)
		}
		if res.Updated != 2 || res.UnmatchedCount != 1 {
			t.Fatalf("unexpected CSV apply: %+v", res)
		}
		var rows []model.ClientRecord
		if err := database.GetDB().Where("sub_id = ?", "sub-a").Order("email ASC").Find(&rows).Error; err != nil {
			t.Fatalf("load sub-a rows: %v", err)
		}
		for _, r := range rows {
			if r.SubMigrationUrl != "https://remna.example.com/sub/new-a" {
				t.Fatalf("client %s SubMigrationUrl = %q", r.Email, r.SubMigrationUrl)
			}
		}
	})

	t.Run("JSON object map import updates mapped clients", func(t *testing.T) {
		jsonData := `{"sub-b": "https://remna.example.com/sub/new-b"}`
		req := ClientMigrationRequest{
			Mode:         ClientMigrationModeMapping,
			ImportFormat: "json",
			ImportData:   jsonData,
		}
		res, err := svc.ApplySubscriptionMigration(req)
		if err != nil {
			t.Fatalf("Apply JSON map: %v", err)
		}
		if res.Updated != 1 {
			t.Fatalf("Updated = %d, want 1", res.Updated)
		}
		var b model.ClientRecord
		_ = database.GetDB().Where("email = ?", "b@example.com").First(&b).Error
		if b.SubMigrationUrl != "https://remna.example.com/sub/new-b" {
			t.Fatalf("b SubMigrationUrl = %q", b.SubMigrationUrl)
		}
	})

	t.Run("JSON array import and invalid row blocks apply atomically", func(t *testing.T) {
		jsonArray := `[{"old_sub_id":"sub-a","new_url":"https://ok.example.com/a"},{"old_sub_id":"sub-b","new_url":"javascript:alert(1)"}]`
		req := ClientMigrationRequest{
			Mode:         ClientMigrationModeMapping,
			ImportFormat: "json",
			ImportData:   jsonArray,
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview invalid JSON array: %v", err)
		}
		if prev.CanApply || prev.InvalidCount != 1 {
			t.Fatalf("expected invalid preview, got %+v", prev)
		}
		if _, err := svc.ApplySubscriptionMigration(req); err == nil {
			t.Fatal("expected Apply to fail on invalid URL row")
		}
		var a1 model.ClientRecord
		_ = database.GetDB().Where("email = ?", "a1@example.com").First(&a1).Error
		if a1.SubMigrationUrl != "https://remna.example.com/sub/new-a" {
			t.Fatalf("a1 mutated despite failed atomic batch: %q", a1.SubMigrationUrl)
		}
	})

	t.Run("conflicting duplicate subId in mapping is rejected", func(t *testing.T) {
		csvData := "sub-a,https://one.example.com/a\nsub-a,https://two.example.com/a\n"
		req := ClientMigrationRequest{
			Mode:         ClientMigrationModeMapping,
			ImportFormat: "csv",
			ImportData:   csvData,
		}
		if _, err := svc.PreviewSubscriptionMigration(settingSvc, req); err == nil {
			t.Fatal("expected conflicting duplicate subId in CSV to fail")
		}
		jsonObjDup := `{"sub-a":"https://one.example.com/a","sub-a":"https://two.example.com/a"}`
		if _, err := svc.PreviewSubscriptionMigration(settingSvc, ClientMigrationRequest{
			Mode:         ClientMigrationModeMapping,
			ImportFormat: "json",
			ImportData:   jsonObjDup,
		}); err == nil {
			t.Fatal("expected conflicting duplicate subId in JSON object to fail")
		}
	})
}

func TestClientMigrationPreviewWarningsAndTruncation(t *testing.T) {
	initMigrationTestDB(t)
	settingSvc := &SettingService{}
	all, err := settingSvc.GetAllSetting()
	if err != nil {
		t.Fatalf("GetAllSetting: %v", err)
	}
	all.SubEnable = false
	all.SubHappAutoDetect = false
	all.SubHappNewDomain = "global.example.com"
	if err := settingSvc.UpdateAllSetting(all, SecretClears{}); err != nil {
		t.Fatalf("UpdateAllSetting: %v", err)
	}

	for i := range 205 {
		subID := fmt.Sprintf("sub-%03d", i)
		if i == 0 {
			subID = ""
		}
		seedMigrationClient(t, fmt.Sprintf("u%03d@example.com", i), subID, fmt.Sprintf("11111111-1111-1111-1111-%012d", i), 0, "")
	}

	svc := &ClientService{}
	prev, err := svc.PreviewSubscriptionMigration(settingSvc, ClientMigrationRequest{
		Mode:  ClientMigrationModeTemplate,
		Scope: ClientMigrationScopeAll,
		URL:   "https://remna.example.com/static",
	})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if !prev.Truncated || len(prev.Items) != maxMigrationPreviewItems || prev.TotalItems != 205 || prev.ReadyCount != 205 {
		t.Fatalf("unexpected truncation: truncated=%v len=%d totalItems=%d ready=%d", prev.Truncated, len(prev.Items), prev.TotalItems, prev.ReadyCount)
	}
	for _, wantWarn := range []string{"sub_disabled", "happ_autodetect_disabled", "overrides_global_migration", "clients_without_sub_id"} {
		if !slices.Contains(prev.Warnings, wantWarn) {
			t.Fatalf("missing warning %q in %v", wantWarn, prev.Warnings)
		}
	}
}
