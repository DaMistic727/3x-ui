package database

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestClientSubMigrationUrlSQLiteMigration(t *testing.T) {
	dbDir := t.TempDir()
	dbPath := filepath.Join(dbDir, "x-ui.db")
	legacy, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"CREATE TABLE clients (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL UNIQUE, sub_id TEXT DEFAULT '')",
		"INSERT INTO clients (email, sub_id) VALUES ('alice@example.com', 'sub-alice')",
	} {
		if _, err := legacy.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("XUI_DB_FOLDER", dbDir)
	t.Setenv("XUI_DB_TYPE", "sqlite")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB legacy schema: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })

	if !GetDB().Migrator().HasColumn(&model.ClientRecord{}, "sub_migration_url") {
		t.Fatal("expected sub_migration_url column on clients after migration")
	}

	var rec model.ClientRecord
	if err := GetDB().Where("email = ?", "alice@example.com").First(&rec).Error; err != nil {
		t.Fatalf("load migrated client: %v", err)
	}
	if rec.SubMigrationUrl != "" {
		t.Fatalf("SubMigrationUrl = %q, want empty default", rec.SubMigrationUrl)
	}

	wantURL := "https://remna.example.com/sub/new-alice"
	if err := GetDB().Model(&model.ClientRecord{}).Where("id = ?", rec.Id).Update("sub_migration_url", wantURL).Error; err != nil {
		t.Fatalf("update sub_migration_url: %v", err)
	}
	var reloaded model.ClientRecord
	if err := GetDB().Where("id = ?", rec.Id).First(&reloaded).Error; err != nil {
		t.Fatalf("reload client: %v", err)
	}
	if reloaded.SubMigrationUrl != wantURL || reloaded.SubID != "sub-alice" {
		t.Fatalf("reloaded = (%q, %q), want (%q, sub-alice)", reloaded.SubMigrationUrl, reloaded.SubID, wantURL)
	}
}
