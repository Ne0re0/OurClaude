package database

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestMigrateCopiesEverySchemaTableAndPreservesIDs(t *testing.T) {
	source := newMigrationTestDB(t, "source.db")
	destination := newMigrationTestDB(t, "destination.db")
	seedEverySchemaTable(t, source)

	report, err := Migrate(source, destination, 2)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(report.Tables) != len(schemaModels()) {
		t.Fatalf("reported %d tables, want %d", len(report.Tables), len(schemaModels()))
	}
	if report.TotalRows != int64(len(schemaModels())) {
		t.Fatalf("reported %d rows, want %d", report.TotalRows, len(schemaModels()))
	}

	for _, model := range schemaModels() {
		var sourceCount, destinationCount int64
		if err := source.Model(model).Count(&sourceCount).Error; err != nil {
			t.Fatalf("count source %T: %v", model, err)
		}
		if err := destination.Model(model).Count(&destinationCount).Error; err != nil {
			t.Fatalf("count destination %T: %v", model, err)
		}
		if destinationCount != sourceCount {
			t.Errorf("%T: destination has %d rows, source has %d", model, destinationCount, sourceCount)
		}
	}

	var admin Admin
	if err := destination.First(&admin).Error; err != nil {
		t.Fatalf("load migrated admin: %v", err)
	}
	if admin.ID != 101 || admin.Username != "migration-admin" {
		t.Fatalf("admin was not preserved: %+v", admin)
	}
}

func TestMigrateRefusesNonEmptyDestinationWithoutPartialCopy(t *testing.T) {
	source := newMigrationTestDB(t, "source.db")
	destination := newMigrationTestDB(t, "destination.db")
	if err := source.Create(&Admin{ID: 10, Username: "source", PasswordHash: "hash"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := destination.Create(&Setting{Key: "existing", Value: "keep"}).Error; err != nil {
		t.Fatal(err)
	}

	_, err := Migrate(source, destination, 10)
	if err == nil || !strings.Contains(err.Error(), "settings is not empty") {
		t.Fatalf("expected non-empty destination error, got %v", err)
	}
	var adminCount, settingCount int64
	destination.Model(&Admin{}).Count(&adminCount)
	destination.Model(&Setting{}).Count(&settingCount)
	if adminCount != 0 || settingCount != 1 {
		t.Fatalf("destination changed after refusal: admins=%d settings=%d", adminCount, settingCount)
	}
}

func TestOpenSQLiteReadOnlyRejectsWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	writable, err := New("sqlite", path, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := writable.Create(&Admin{Username: "admin", PasswordHash: "hash"}).Error; err != nil {
		t.Fatal(err)
	}
	closeTestDB(t, writable)

	readOnly, err := OpenSQLiteReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer closeTestDB(t, readOnly)
	var count int64
	if err := readOnly.Model(&Admin{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("read source: count=%d err=%v", count, err)
	}
	if err := readOnly.Create(&Admin{Username: "blocked", PasswordHash: "hash"}).Error; err == nil {
		fatalf := "expected read-only SQLite write to fail"
		t.Fatal(fatalf)
	}
}

func TestMigrateAcceptsReadOnlySQLiteSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	writable, err := New("sqlite", path, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := writable.Create(&Admin{ID: 42, Username: "admin", PasswordHash: "hash"}).Error; err != nil {
		t.Fatal(err)
	}
	closeTestDB(t, writable)

	readOnly, err := OpenSQLiteReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestDB(t, readOnly)
	destination := newMigrationTestDB(t, "destination.db")
	if _, err := Migrate(readOnly, destination, 10); err != nil {
		t.Fatalf("migrate read-only source: %v", err)
	}
	var admin Admin
	if err := destination.First(&admin, 42).Error; err != nil {
		t.Fatalf("load migrated admin: %v", err)
	}
}

func newMigrationTestDB(t *testing.T, name string) *gorm.DB {
	t.Helper()
	db, err := New("sqlite", filepath.Join(t.TempDir(), name), "")
	if err != nil {
		t.Fatalf("create test database: %v", err)
	}
	t.Cleanup(func() { closeTestDB(t, db) })
	return db
}

func closeTestDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err == nil {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	}
}

func seedEverySchemaTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	fixedTime := time.Date(2025, time.January, 2, 3, 4, 5, 0, time.UTC)
	for index, prototype := range schemaModels() {
		model := reflect.New(reflect.TypeOf(prototype).Elem()).Interface()
		value := reflect.ValueOf(model).Elem()
		if id := value.FieldByName("ID"); id.IsValid() && id.CanSet() {
			id.SetUint(uint64(101 + index))
		}
		switch row := model.(type) {
		case *Admin:
			row.Username = "migration-admin"
			row.PasswordHash = "hash"
		case *Team:
			row.Name = "migration-team"
		case *Pool:
			row.Name = "migration-pool"
		case *ClaudeAccount:
			row.Name = "migration-account"
			row.AccessToken = "access"
			row.RefreshToken = "refresh"
			row.RefreshTokenHash = "refresh-hash"
		case *User:
			row.Name = "migration-user"
			row.APIToken = "api-token"
		case *UsageLog:
			row.UserID = 105
			row.AccountID = 104
		case *WebhookConfig:
			row.URL = "https://example.test/hook"
			row.Events = "account.error"
		case *AuditLog:
			row.AdminID = 101
			row.Action = "migration.test"
		case *InviteToken:
			row.Token = "invite-token"
		case *DownloadLink:
			row.Token = "download-token"
			row.Platform = "linux-amd64"
			userID := uint(105)
			row.UserID = &userID
		case *AdminSession:
			row.AdminID = 101
			row.TokenHash = "session-hash"
		case *ModelAlias:
			row.Alias = "migration-alias"
			row.Target = "migration-target"
		case *UserBinaryDownload:
			row.UserID = 105
			row.BinaryKey = "binary-key"
		case *ConversationLog:
			row.UserID = 105
			usageID := uint(106)
			row.UsageLogID = &usageID
			row.MessagesJSON = strings.Repeat("m", 70*1024)
			row.ResponseText = strings.Repeat("r", 70*1024)
		case *AccountPool:
			row.AccountID = 104
			row.PoolID = 103
		case *UserPool:
			row.UserID = 105
			row.PoolID = 103
		case *InvitePool:
			row.InviteID = 109
			row.PoolID = 103
		case *SetupToken:
			row.Token = "setup-token"
			row.UserID = 105
		case *MCPServer:
			row.Name = "migration-mcp"
		case *AccountQuota:
			row.AccountID = 104
			row.RawJSON = strings.Repeat("q", 70*1024)
		case *Setting:
			row.Key = "migration-setting"
			row.Value = "enabled"
		}
		for fieldIndex := 0; fieldIndex < value.NumField(); fieldIndex++ {
			field := value.Field(fieldIndex)
			if field.CanSet() && field.Type() == reflect.TypeOf(time.Time{}) && field.Interface().(time.Time).IsZero() {
				field.Set(reflect.ValueOf(fixedTime))
			}
		}
		if err := db.Create(model).Error; err != nil {
			t.Fatalf("seed %T: %v", model, err)
		}
	}
}
