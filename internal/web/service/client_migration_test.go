package service

import (
	"fmt"
	"path/filepath"
	"slices"
	"sync"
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
		if !prev.CanApply || prev.PreviewToken == "" || prev.ReadyCount != 1 || prev.InvalidCount != 0 || prev.TotalTargeted != 1 {
			t.Fatalf("unexpected preview: %+v", prev)
		}
		if len(prev.Items) != 1 || prev.Items[0].ResolvedURL != "https://remna.example.com/api/sub/rw-token-1" {
			t.Fatalf("unexpected preview items: %+v", prev.Items)
		}

		req.PreviewToken = prev.PreviewToken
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
		if !prev.CanApply || prev.PreviewToken == "" || prev.ReadyCount != 2 || prev.TotalTargeted != 2 {
			t.Fatalf("unexpected preview: %+v", prev)
		}
		if prev.Items[1].ResolvedURL != "https://new.example.com/sub/sub-bob?email=bob%2Bvip%40example.com&short=aaaaaaaa" {
			t.Fatalf("resolved bob URL = %q", prev.Items[1].ResolvedURL)
		}

		req.PreviewToken = prev.PreviewToken
		res, err := svc.ApplySubscriptionMigration(req)
		if err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if res.Updated != 2 {
			t.Fatalf("Updated = %d, want 2", res.Updated)
		}

		// Re-previewing identical template reports unchanged and CanApply=false.
		prev2, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("second Preview: %v", err)
		}
		if prev2.CanApply || prev2.ReadyCount != 0 || prev2.UnchangedCount != 2 {
			t.Fatalf("second Preview = %+v, want 0 ready / 2 unchanged / CanApply=false", prev2)
		}
		// Replaying stale token from first apply must fail.
		if _, err := svc.ApplySubscriptionMigration(req); err == nil {
			t.Fatal("expected replaying previous PreviewToken to fail")
		}
	})

	t.Run("unresolved placeholder fails preview and rolls back apply atomically", func(t *testing.T) {
		req := ClientMigrationRequest{
			Mode:         ClientMigrationModeTemplate,
			Scope:        ClientMigrationScopeAll,
			URL:          "https://tg.example.com/sub/{{TELEGRAM_ID}}",
			PreviewToken: "forged-token",
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if prev.CanApply || prev.PreviewToken != "" || prev.InvalidCount != 1 || prev.ReadyCount != 1 {
			t.Fatalf("unexpected preview: %+v", prev)
		}
		if _, err := svc.ApplySubscriptionMigration(req); err == nil {
			t.Fatal("expected Apply to fail when one client lacks TELEGRAM_ID")
		}
		var alice model.ClientRecord
		if err := database.GetDB().Where("email = ?", "alice@example.com").First(&alice).Error; err != nil {
			t.Fatalf("reload alice: %v", err)
		}
		if alice.SubMigrationUrl != "https://new.example.com/sub/{{SUB_ID}}?email={{EMAIL}}&short={{SHORT_ID}}" {
			t.Fatalf("alice SubMigrationUrl mutated despite failed apply: %q", alice.SubMigrationUrl)
		}
	})

	t.Run("clear migration resets selected client without touching subId", func(t *testing.T) {
		clearReq := ClientMigrationRequest{
			Mode:   ClientMigrationModeClear,
			Scope:  ClientMigrationScopeSelected,
			Emails: []string{"alice@example.com"},
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, clearReq)
		if err != nil {
			t.Fatalf("Preview clear: %v", err)
		}
		if !prev.CanApply || prev.ClearCount != 1 || prev.PreviewToken == "" {
			t.Fatalf("unexpected clear preview: %+v", prev)
		}
		clearReq.PreviewToken = prev.PreviewToken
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

func TestClientMigrationStrictScopeGuard(t *testing.T) {
	initMigrationTestDB(t)
	seedMigrationClient(t, "alice@example.com", "sub-alice", "11111111-1111-1111-1111-111111111111", 0, "https://old.example.com/a")

	svc := &ClientService{}
	settingSvc := &SettingService{}

	cases := []struct {
		name string
		req  ClientMigrationRequest
	}{
		{
			name: "omitted scope with empty emails in template mode must not default to all",
			req:  ClientMigrationRequest{Mode: ClientMigrationModeTemplate, URL: "https://new.example.com/sub/{{SUB_ID}}"},
		},
		{
			name: "omitted scope with empty emails in clear mode must not default to all",
			req:  ClientMigrationRequest{Mode: ClientMigrationModeClear},
		},
		{
			name: "omitted scope with emails in template mode rejected",
			req:  ClientMigrationRequest{Mode: ClientMigrationModeTemplate, Emails: []string{"alice@example.com"}, URL: "https://new.example.com/sub/{{SUB_ID}}"},
		},
		{
			name: "scope all combined with emails rejected",
			req:  ClientMigrationRequest{Mode: ClientMigrationModeTemplate, Scope: ClientMigrationScopeAll, Emails: []string{"alice@example.com"}, URL: "https://new.example.com/sub/{{SUB_ID}}"},
		},
		{
			name: "scope selected with empty emails rejected",
			req:  ClientMigrationRequest{Mode: ClientMigrationModeClear, Scope: ClientMigrationScopeSelected, Emails: []string{}},
		},
		{
			name: "mapping mode with scope rejected",
			req:  ClientMigrationRequest{Mode: ClientMigrationModeMapping, Scope: ClientMigrationScopeAll, ImportData: "sub-alice,https://new.example.com/a"},
		},
		{
			name: "mapping mode with emails rejected",
			req:  ClientMigrationRequest{Mode: ClientMigrationModeMapping, Emails: []string{"alice@example.com"}, ImportData: "sub-alice,https://new.example.com/a"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.PreviewSubscriptionMigration(settingSvc, tc.req); err == nil {
				t.Fatalf("Preview(%s) succeeded, want error", tc.name)
			}
			applyReq := tc.req
			applyReq.PreviewToken = "dummy-token"
			if _, err := svc.ApplySubscriptionMigration(applyReq); err == nil {
				t.Fatalf("Apply(%s) succeeded, want error", tc.name)
			}
		})
	}
}

func TestClientMigrationPreviewTokenBindingAndStaleDetection(t *testing.T) {
	initMigrationTestDB(t)
	seedMigrationClient(t, "alice@example.com", "sub-alice", "11111111-1111-1111-1111-111111111111", 0, "")
	seedMigrationClient(t, "bob@example.com", "sub-bob", "22222222-2222-2222-2222-222222222222", 0, "")

	svc := &ClientService{}
	settingSvc := &SettingService{}

	baseReq := ClientMigrationRequest{
		Mode:  ClientMigrationModeTemplate,
		Scope: ClientMigrationScopeAll,
		URL:   "https://new.example.com/sub/{{SUB_ID}}",
	}
	prev, err := svc.PreviewSubscriptionMigration(settingSvc, baseReq)
	if err != nil || !prev.CanApply || prev.PreviewToken == "" {
		t.Fatalf("Preview failed: %+v, err=%v", prev, err)
	}

	t.Run("apply without previewToken is rejected", func(t *testing.T) {
		if _, err := svc.ApplySubscriptionMigration(baseReq); err == nil {
			t.Fatal("expected Apply without previewToken to fail")
		}
	})

	t.Run("apply with modified URL using old previewToken is rejected", func(t *testing.T) {
		tampered := baseReq
		tampered.URL = "https://other.example.com/sub/{{SUB_ID}}"
		tampered.PreviewToken = prev.PreviewToken
		if _, err := svc.ApplySubscriptionMigration(tampered); err == nil {
			t.Fatal("expected Apply with tampered URL to fail")
		}
	})

	t.Run("apply fails when client set changes between preview and apply", func(t *testing.T) {
		seedMigrationClient(t, "carol@example.com", "sub-carol", "33333333-3333-3333-3333-333333333333", 0, "")
		stale := baseReq
		stale.PreviewToken = prev.PreviewToken
		if _, err := svc.ApplySubscriptionMigration(stale); err == nil {
			t.Fatal("expected Apply to fail after new client entered scope=all")
		}
		// Ensure zero rows were mutated.
		var count int64
		_ = database.GetDB().Model(&model.ClientRecord{}).Where("sub_migration_url <> ''").Count(&count).Error
		if count != 0 {
			t.Fatalf("expected 0 migrated rows after stale reject, got %d", count)
		}
	})

	t.Run("apply fails when existing subMigrationUrl changes concurrently", func(t *testing.T) {
		freshPrev, err := svc.PreviewSubscriptionMigration(settingSvc, baseReq)
		if err != nil || !freshPrev.CanApply {
			t.Fatalf("fresh Preview: %+v, err=%v", freshPrev, err)
		}
		if err := database.GetDB().Model(&model.ClientRecord{}).
			Where("email = ?", "alice@example.com").
			Update("sub_migration_url", "https://concurrent.example.com/a").Error; err != nil {
			t.Fatalf("concurrent update: %v", err)
		}
		stale := baseReq
		stale.PreviewToken = freshPrev.PreviewToken
		if _, err := svc.ApplySubscriptionMigration(stale); err == nil {
			t.Fatal("expected Apply to fail after concurrent sub_migration_url change")
		}
	})
}

func TestClientMigrationDuplicateResolvedURLDetection(t *testing.T) {
	initMigrationTestDB(t)
	seedMigrationClient(t, "alice@example.com", "sub-alice", "11111111-1111-1111-1111-111111111111", 0, "")
	seedMigrationClient(t, "bob@example.com", "sub-bob", "22222222-2222-2222-2222-222222222222", 0, "")

	svc := &ClientService{}
	settingSvc := &SettingService{}

	t.Run("static URL across two subscribers is flagged and blocked by default", func(t *testing.T) {
		req := ClientMigrationRequest{
			Mode:  ClientMigrationModeTemplate,
			Scope: ClientMigrationScopeAll,
			URL:   "https://remna.example.com/api/sub/one-shared-token",
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if prev.DuplicateURLCount != 2 || prev.CanApply || prev.PreviewToken != "" {
			t.Fatalf("expected duplicate URL to block apply by default: %+v", prev)
		}
		if !slices.Contains(prev.Warnings, "duplicate_resolved_urls") {
			t.Fatalf("missing duplicate_resolved_urls warning in %v", prev.Warnings)
		}
		if len(prev.DuplicateURLs) != 1 || prev.DuplicateURLs[0] != "https://remna.example.com/api/sub/one-shared-token" {
			t.Fatalf("unexpected DuplicateURLs: %v", prev.DuplicateURLs)
		}

		// Explicit opt-in produces a token bound to AllowDuplicateURLs=true.
		req.AllowDuplicateURLs = true
		prevAllow, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil || !prevAllow.CanApply || prevAllow.PreviewToken == "" {
			t.Fatalf("Preview with AllowDuplicateURLs: %+v, err=%v", prevAllow, err)
		}
		// Using that token with AllowDuplicateURLs=false must fail.
		disallowed := req
		disallowed.AllowDuplicateURLs = false
		disallowed.PreviewToken = prevAllow.PreviewToken
		if _, err := svc.ApplySubscriptionMigration(disallowed); err == nil {
			t.Fatal("expected Apply to fail when AllowDuplicateURLs=false")
		}
		// Applying with matching AllowDuplicateURLs=true succeeds.
		req.PreviewToken = prevAllow.PreviewToken
		res, err := svc.ApplySubscriptionMigration(req)
		if err != nil || res.Updated != 2 {
			t.Fatalf("Apply with AllowDuplicateURLs: %+v, err=%v", res, err)
		}
	})

	t.Run("CSV mapping assigning same URL to two different Sub IDs is flagged", func(t *testing.T) {
		req := ClientMigrationRequest{
			Mode:         ClientMigrationModeMapping,
			ImportFormat: "csv",
			ImportData:   "sub-alice,https://remna.example.com/sub/dup\nsub-bob,https://remna.example.com/sub/dup\n",
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if prev.DuplicateURLCount != 2 || prev.CanApply {
			t.Fatalf("expected CSV duplicate URL block, got %+v", prev)
		}
	})

	t.Run("single client colliding with already-migrated other subscriber is detected", func(t *testing.T) {
		if err := database.GetDB().Model(&model.ClientRecord{}).
			Where("email = ?", "alice@example.com").
			Update("sub_migration_url", "https://remna.example.com/sub/alice-only").Error; err != nil {
			t.Fatalf("seed alice: %v", err)
		}
		if err := database.GetDB().Model(&model.ClientRecord{}).
			Where("email = ?", "bob@example.com").
			Update("sub_migration_url", "").Error; err != nil {
			t.Fatalf("clear bob: %v", err)
		}

		req := ClientMigrationRequest{
			Mode:   ClientMigrationModeTemplate,
			Scope:  ClientMigrationScopeSelected,
			Emails: []string{"bob@example.com"},
			URL:    "https://remna.example.com/sub/alice-only",
		}
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if prev.DuplicateURLCount != 1 || prev.CanApply {
			t.Fatalf("expected cross-batch collision with alice to block bob, got %+v", prev)
		}
	})
}

func TestClientMigrationSharedSubIDConsistency(t *testing.T) {
	initMigrationTestDB(t)
	seedMigrationClient(t, "first@example.com", "sub-shared", "11111111-1111-1111-1111-111111111111", 0, "")
	seedMigrationClient(t, "second@example.com", "sub-shared", "22222222-2222-2222-2222-222222222222", 0, "")

	svc := &ClientService{}
	settingSvc := &SettingService{}

	// Selecting only second@example.com expands to both records sharing sub-shared and renders
	// with canonical lowest-ID record (first@example.com), matching runtime behavior.
	assignReq := ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{"second@example.com"},
		URL:    "https://new.example.com/u/{{EMAIL}}",
	}
	prev, err := svc.PreviewSubscriptionMigration(settingSvc, assignReq)
	if err != nil {
		t.Fatalf("Preview shared assign: %v", err)
	}
	if !prev.CanApply || prev.TotalTargeted != 2 || prev.ReadyCount != 2 || prev.DuplicateURLCount != 0 {
		t.Fatalf("unexpected shared assign preview: %+v", prev)
	}
	if !slices.Contains(prev.Warnings, "shared_sub_id_clients") {
		t.Fatalf("expected shared_sub_id_clients warning in %v", prev.Warnings)
	}
	for _, it := range prev.Items {
		if !it.SharedSubID {
			t.Fatalf("expected SharedSubID=true on item %+v", it)
		}
		if it.ResolvedURL != "https://new.example.com/u/first@example.com" {
			t.Fatalf("item %s ResolvedURL = %q, want canonical first@example.com", it.Email, it.ResolvedURL)
		}
	}

	assignReq.PreviewToken = prev.PreviewToken
	res, err := svc.ApplySubscriptionMigration(assignReq)
	if err != nil || res.Updated != 2 {
		t.Fatalf("Apply shared assign = %+v, err=%v", res, err)
	}

	// Selecting only first@example.com for clear expands and clears BOTH sibling records.
	clearReq := ClientMigrationRequest{
		Mode:   ClientMigrationModeClear,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{"first@example.com"},
	}
	clearPrev, err := svc.PreviewSubscriptionMigration(settingSvc, clearReq)
	if err != nil || !clearPrev.CanApply || clearPrev.ClearCount != 2 {
		t.Fatalf("Preview shared clear = %+v, err=%v", clearPrev, err)
	}
	clearReq.PreviewToken = clearPrev.PreviewToken
	clearRes, err := svc.ApplySubscriptionMigration(clearReq)
	if err != nil || clearRes.Cleared != 2 {
		t.Fatalf("Apply shared clear = %+v, err=%v", clearRes, err)
	}

	var rows []model.ClientRecord
	_ = database.GetDB().Where("sub_id = ?", "sub-shared").Find(&rows).Error
	for _, r := range rows {
		if r.SubMigrationUrl != "" {
			t.Fatalf("sibling %s still has SubMigrationUrl=%q after clear", r.Email, r.SubMigrationUrl)
		}
	}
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
		if !prev.CanApply || prev.ReadyCount != 2 || prev.UnmatchedCount != 1 || prev.InvalidCount != 0 || prev.DuplicateURLCount != 0 {
			t.Fatalf("unexpected CSV preview: %+v", prev)
		}

		req.PreviewToken = prev.PreviewToken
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
		prev, err := svc.PreviewSubscriptionMigration(settingSvc, req)
		if err != nil || !prev.CanApply {
			t.Fatalf("Preview JSON map: %+v, err=%v", prev, err)
		}
		req.PreviewToken = prev.PreviewToken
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
			PreviewToken: "forged-token",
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
		URL:   "https://remna.example.com/u/{{EMAIL}}",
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

func TestSubMigrationUrlPreservedAcrossUpdatesAndNodeSync(t *testing.T) {
	initMigrationTestDB(t)
	wantURL := "https://remna.example.com/api/sub/keep-me"
	rec := seedMigrationClient(t, "keep@example.com", "sub-keep", "11111111-2222-3333-4444-555555555555", 0, wantURL)

	svc := &ClientService{}
	inboundSvc := &InboundService{}

	// 1. Update on client without attached inbounds preserves SubMigrationUrl.
	updated := *rec.ToClient()
	updated.Comment = "updated-no-inbound"
	if _, err := svc.Update(inboundSvc, rec.Id, updated, 0); err != nil {
		t.Fatalf("Update (no inbound): %v", err)
	}
	var got model.ClientRecord
	_ = database.GetDB().Where("id = ?", rec.Id).First(&got).Error
	if got.SubMigrationUrl != wantURL || got.Comment != "updated-no-inbound" {
		t.Fatalf("after Update(no inbound): url=%q comment=%q", got.SubMigrationUrl, got.Comment)
	}

	// 2. SyncInbound (regular + node snapshot merge) preserves SubMigrationUrl.
	ib := &model.Inbound{
		UserId:   1,
		Enable:   true,
		Remark:   "vless-test",
		Tag:      "inbound-443",
		Port:     443,
		Protocol: model.VLESS,
		Settings: `{"clients":[{"id":"11111111-2222-3333-4444-555555555555","email":"keep@example.com","subId":"sub-keep","enable":true}]}`,
	}
	if err := database.GetDB().Create(ib).Error; err != nil {
		t.Fatalf("seed inbound: %v", err)
	}
	clientForSync := *got.ToClient()
	clientForSync.Comment = "synced-comment"
	if err := svc.SyncInbound(database.GetDB(), ib.Id, []model.Client{clientForSync}); err != nil {
		t.Fatalf("SyncInbound: %v", err)
	}
	_ = database.GetDB().Where("id = ?", rec.Id).First(&got).Error
	if got.SubMigrationUrl != wantURL || got.Comment != "synced-comment" {
		t.Fatalf("after SyncInbound: url=%q comment=%q", got.SubMigrationUrl, got.Comment)
	}

	// Node snapshot sync (node != nil) preserves SubMigrationUrl as well.
	clientForNode := *got.ToClient()
	clientForNode.TotalGB = 1024
	if err := svc.syncInboundClients(database.GetDB(), ib.Id, []model.Client{clientForNode}, nil, false, &nodeInboundSyncResult{}); err != nil {
		t.Fatalf("node syncInboundClients: %v", err)
	}
	_ = database.GetDB().Where("id = ?", rec.Id).First(&got).Error
	if got.SubMigrationUrl != wantURL {
		t.Fatalf("after node sync: SubMigrationUrl = %q, want %q", got.SubMigrationUrl, wantURL)
	}

	// Update on client attached to inbound (including email rename) preserves SubMigrationUrl.
	renamed := *got.ToClient()
	renamed.Email = "keep-renamed@example.com"
	if _, err := svc.Update(inboundSvc, rec.Id, renamed, 0); err != nil {
		t.Fatalf("Update (attached inbound + rename): %v", err)
	}
	_ = database.GetDB().Where("id = ?", rec.Id).First(&got).Error
	if got.SubMigrationUrl != wantURL || got.Email != "keep-renamed@example.com" {
		t.Fatalf("after Update(attached + rename): url=%q email=%q", got.SubMigrationUrl, got.Email)
	}

	// 3. guardMoveClientIdentities accepts a record with SubMigrationUrl set.
	if err := guardMoveClientIdentities(database.GetDB(), []model.Client{*got.ToClient()}); err != nil {
		t.Fatalf("guardMoveClientIdentities rejected migrated client: %v", err)
	}

	// 4. model.MergeClientRecord preserves existing SubMigrationUrl when incoming is empty.
	existingCopy := got
	incomingEmpty := *got.ToClient().ToRecord()
	incomingEmpty.UpdatedAt = existingCopy.UpdatedAt + 1000
	model.MergeClientRecord(&existingCopy, &incomingEmpty)
	if existingCopy.SubMigrationUrl != wantURL {
		t.Fatalf("MergeClientRecord dropped SubMigrationUrl: %q", existingCopy.SubMigrationUrl)
	}
}

func TestClientMigrationConcurrentDisjointDuplicateURL(t *testing.T) {
	initMigrationTestDB(t)
	seedMigrationClient(t, "race-a@example.com", "sub-race-a", "11111111-1111-1111-1111-111111111111", 0, "")
	seedMigrationClient(t, "race-b@example.com", "sub-race-b", "22222222-2222-2222-2222-222222222222", 0, "")

	svc := &ClientService{}
	settingSvc := &SettingService{}
	sameURL := "https://remna.example.com/api/sub/shared-race-token"

	reqA := ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{"race-a@example.com"},
		URL:    sameURL,
	}
	reqB := ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{"race-b@example.com"},
		URL:    sameURL,
	}
	prevA, err := svc.PreviewSubscriptionMigration(settingSvc, reqA)
	if err != nil || !prevA.CanApply || prevA.PreviewToken == "" {
		t.Fatalf("Preview A: %+v, err=%v", prevA, err)
	}
	prevB, err := svc.PreviewSubscriptionMigration(settingSvc, reqB)
	if err != nil || !prevB.CanApply || prevB.PreviewToken == "" {
		t.Fatalf("Preview B: %+v, err=%v", prevB, err)
	}
	reqA.PreviewToken = prevA.PreviewToken
	reqB.PreviewToken = prevB.PreviewToken

	start := make(chan struct{})
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	for _, req := range []ClientMigrationRequest{reqA, reqB} {
		wg.Add(1)
		go func(r ClientMigrationRequest) {
			defer wg.Done()
			<-start
			_, applyErr := svc.ApplySubscriptionMigration(r)
			errCh <- applyErr
		}(req)
	}
	close(start)
	wg.Wait()
	close(errCh)

	succeeded, failed := 0, 0
	for err := range errCh {
		if err == nil {
			succeeded++
		} else {
			failed++
		}
	}
	if succeeded != 1 || failed != 1 {
		t.Fatalf("concurrent disjoint duplicate apply: succeeded=%d failed=%d, want 1/1", succeeded, failed)
	}

	var migratedCount int64
	if err := database.GetDB().Model(&model.ClientRecord{}).
		Where("sub_migration_url = ?", sameURL).
		Count(&migratedCount).Error; err != nil {
		t.Fatalf("count migrated rows: %v", err)
	}
	if migratedCount != 1 {
		t.Fatalf("migrated rows with %q = %d, want 1", sameURL, migratedCount)
	}
}

func TestClientMigrationDuplicateDetectionUsesCanonicalSharedSubID(t *testing.T) {
	initMigrationTestDB(t)
	// Lower-ID sibling has empty sub_migration_url while higher-ID sibling carries the template;
	// runtime resolves using the canonical lowest-ID record (first@example.com).
	seedMigrationClient(t, "first@example.com", "sub-shared", "11111111-1111-1111-1111-111111111111", 0, "")
	seedMigrationClient(t, "second@example.com", "sub-shared", "22222222-2222-2222-2222-222222222222", 0, "https://shared.example.com/u/{{EMAIL}}")
	seedMigrationClient(t, "other@example.com", "sub-other", "33333333-3333-3333-3333-333333333333", 0, "")

	svc := &ClientService{}
	settingSvc := &SettingService{}

	// Colliding with the canonical runtime URL (first@example.com) must be detected.
	prevHit, err := svc.PreviewSubscriptionMigration(settingSvc, ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{"other@example.com"},
		URL:    "https://shared.example.com/u/first@example.com",
	})
	if err != nil {
		t.Fatalf("Preview hit: %v", err)
	}
	if prevHit.DuplicateURLCount != 1 || prevHit.CanApply {
		t.Fatalf("expected canonical shared SubID collision, got %+v", prevHit)
	}

	// Targeting the non-canonical sibling's email URL must not trigger a false collision.
	prevMiss, err := svc.PreviewSubscriptionMigration(settingSvc, ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{"other@example.com"},
		URL:    "https://shared.example.com/u/second@example.com",
	})
	if err != nil {
		t.Fatalf("Preview miss: %v", err)
	}
	if prevMiss.DuplicateURLCount != 0 || !prevMiss.CanApply {
		t.Fatalf("unexpected false collision against non-canonical sibling: %+v", prevMiss)
	}

	// Conflicting overrides across siblings fail closed in runtime and must not emit collisions.
	if err := database.GetDB().Model(&model.ClientRecord{}).
		Where("email = ?", "first@example.com").
		Update("sub_migration_url", "https://conflict.example.com/u/{{EMAIL}}").Error; err != nil {
		t.Fatalf("create sibling conflict: %v", err)
	}
	prevConflict, err := svc.PreviewSubscriptionMigration(settingSvc, ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{"other@example.com"},
		URL:    "https://shared.example.com/u/first@example.com",
	})
	if err != nil {
		t.Fatalf("Preview after conflict: %v", err)
	}
	if prevConflict.DuplicateURLCount != 0 || !prevConflict.CanApply {
		t.Fatalf("conflicted shared SubID should not report active URL collision: %+v", prevConflict)
	}
}
