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
	missingUserID := uint(9999)
	if err := source.Create(&DownloadLink{ID: 201, Token: "orphan-download", Platform: "linux-amd64", UserID: &missingUserID}).Error; err != nil {
		t.Fatalf("seed orphan download: %v", err)
	}
	if err := source.Create(&InvitePool{ID: 202, InviteID: 9999, PoolID: 103}).Error; err != nil {
		t.Fatalf("seed orphan invite link: %v", err)
	}
	if err := source.Create(&AccountQuota{ID: 203, AccountID: 9999}).Error; err != nil {
		t.Fatalf("seed orphan quota: %v", err)
	}
	if err := source.Model(&ClaudeAccount{}).Where("id = ?", 104).UpdateColumn("expires_at", time.Time{}).Error; err != nil {
		t.Fatalf("seed legacy zero timestamp: %v", err)
	}
	report, err := Migrate(source, destination, 3)
	if err != nil {
		t.Fatalf("migrate to MySQL: %v", err)
	}
	if report.TotalRows != int64(len(schemaModels())+1) {
		t.Fatalf("migrated %d rows, want %d", report.TotalRows, len(schemaModels())+1)
	}
	if report.NormalizedZeroTimes != 1 {
		t.Fatalf("normalized %d zero timestamps, want 1", report.NormalizedZeroTimes)
	}
	if report.NormalizedOrphanReferences != 1 || report.SkippedOrphanRows != 2 {
		t.Fatalf("orphan handling: normalized=%d skipped=%d", report.NormalizedOrphanReferences, report.SkippedOrphanRows)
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
	var orphanDownload DownloadLink
	if err := destination.First(&orphanDownload, 201).Error; err != nil {
		t.Fatalf("load normalized orphan download: %v", err)
	}
	if orphanDownload.UserID != nil {
		t.Fatalf("orphan download user reference was not cleared: %v", *orphanDownload.UserID)
	}
	var orphanInviteCount, orphanQuotaCount int64
	destination.Model(&InvitePool{}).Where("id = ?", 202).Count(&orphanInviteCount)
	destination.Model(&AccountQuota{}).Where("id = ?", 203).Count(&orphanQuotaCount)
	if orphanInviteCount != 0 || orphanQuotaCount != 0 {
		t.Fatalf("orphan rows were copied: invite=%d quota=%d", orphanInviteCount, orphanQuotaCount)
	}
}
