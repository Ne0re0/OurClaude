package database

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestMySQLMigrationIntegration(t *testing.T) {
	dsn := os.Getenv("MYSQL_TEST_DSN")
	if dsn == "" {
		t.Skip("MYSQL_TEST_DSN is not set")
	}
	if !strings.Contains(dsn, "ourclaude_test") {
		t.Fatal("MYSQL_TEST_DSN must target a database named ourclaude_test")
	}

	destination, err := New("mysql", "", dsn)
	if err != nil {
		t.Fatalf("open MySQL destination: %v", err)
	}
	t.Cleanup(func() {
		destination.Exec("SET FOREIGN_KEY_CHECKS=0")
		for index := len(schemaModels()) - 1; index >= 0; index-- {
			_ = destination.Migrator().DropTable(schemaModels()[index])
		}
		destination.Exec("SET FOREIGN_KEY_CHECKS=1")
		closeTestDB(t, destination)
	})

	source := newMigrationTestDB(t, "mysql-source.db")
	seedEverySchemaTable(t, source)
	if err := source.Model(&ClaudeAccount{}).Where("id = ?", 104).UpdateColumn("expires_at", time.Time{}).Error; err != nil {
		t.Fatalf("seed legacy zero timestamp: %v", err)
	}
	report, err := Migrate(source, destination, 3)
	if err != nil {
		t.Fatalf("migrate to MySQL: %v", err)
	}
	if report.TotalRows != int64(len(schemaModels())) {
		t.Fatalf("migrated %d rows, want %d", report.TotalRows, len(schemaModels()))
	}
	if report.NormalizedZeroTimes != 1 {
		t.Fatalf("normalized %d zero timestamps, want 1", report.NormalizedZeroTimes)
	}

	var admin Admin
	if err := destination.First(&admin, 101).Error; err != nil {
		t.Fatalf("load preserved MySQL row: %v", err)
	}
	if admin.Username != "migration-admin" {
		t.Fatalf("unexpected migrated admin: %+v", admin)
	}
	newAdmin := Admin{Username: "after-migration", PasswordHash: "hash"}
	if err := destination.Create(&newAdmin).Error; err != nil {
		t.Fatalf("create row after migration: %v", err)
	}
	if newAdmin.ID <= admin.ID {
		t.Fatalf("MySQL auto-increment did not advance: migrated=%d new=%d", admin.ID, newAdmin.ID)
	}
	var account ClaudeAccount
	if err := destination.First(&account, 104).Error; err != nil {
		t.Fatalf("load normalized account: %v", err)
	}
	if !account.ExpiresAt.Equal(mysqlMinimumTime) {
		t.Fatalf("zero timestamp normalized to %v, want %v", account.ExpiresAt, mysqlMinimumTime)
	}
	var conversation ConversationLog
	if err := destination.First(&conversation, 114).Error; err != nil {
		t.Fatalf("load large conversation: %v", err)
	}
	if len(conversation.MessagesJSON) != 70*1024 || len(conversation.ResponseText) != 70*1024 {
		t.Fatalf("large conversation was truncated: messages=%d response=%d", len(conversation.MessagesJSON), len(conversation.ResponseText))
	}
}
