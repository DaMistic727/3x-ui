package service

import (
	"sync"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"

	"gorm.io/gorm"
)

func TestApplySubscriptionMigration_PostgresCommitFailureAndConcurrentDisjointDuplicateURL(t *testing.T) {
	db := durablePostgresDB(t)
	emails := []string{"mig-pg-alice@example.test", "mig-pg-bob@example.test"}
	cleanup := func() {
		if err := db.Where("email IN ?", emails).Delete(&model.ClientRecord{}).Error; err != nil {
			t.Errorf("clean migration test clients: %v", err)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	clients := []model.ClientRecord{
		{Email: emails[0], SubID: "sub-pg-mig-alice", UUID: "11111111-1111-1111-1111-111111111111", Enable: true},
		{Email: emails[1], SubID: "sub-pg-mig-bob", UUID: "22222222-2222-2222-2222-222222222222", Enable: true},
	}
	if err := db.Create(&clients).Error; err != nil {
		t.Fatalf("seed postgres clients: %v", err)
	}

	svc := &ClientService{}
	settingSvc := &SettingService{}
	sameURL := "https://remna.example.com/api/sub/pg-disjoint-race"

	reqA := ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{emails[0]},
		URL:    sameURL,
	}
	reqB := ClientMigrationRequest{
		Mode:   ClientMigrationModeTemplate,
		Scope:  ClientMigrationScopeSelected,
		Emails: []string{emails[1]},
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

	// Run two independent PostgreSQL transactions concurrently to verify the
	// schema-scoped advisory lock prevents disjoint duplicate-URL write skew.
	start := make(chan struct{})
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	for _, req := range []ClientMigrationRequest{reqA, reqB} {
		wg.Add(1)
		go func(r ClientMigrationRequest) {
			defer wg.Done()
			<-start
			var res ClientMigrationApplyResponse
			errCh <- db.Transaction(func(tx *gorm.DB) error {
				return applySubscriptionMigrationTx(tx, r, r.PreviewToken, &res)
			})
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
		t.Fatalf("concurrent Postgres disjoint duplicate apply: succeeded=%d failed=%d, want 1/1", succeeded, failed)
	}

	var migratedCount int64
	if err := db.Model(&model.ClientRecord{}).
		Where("email IN ? AND sub_migration_url = ?", emails, sameURL).
		Count(&migratedCount).Error; err != nil {
		t.Fatalf("count migrated postgres rows: %v", err)
	}
	if migratedCount != 1 {
		t.Fatalf("postgres rows with %q = %d, want 1", sameURL, migratedCount)
	}
}
