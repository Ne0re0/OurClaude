package database

import (
	"os"
	"strings"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// The code checks RowsAffected == 0 to mean "no such row" (session renewal,
// link revocation, pool resets...). That is how SQLite and PostgreSQL count,
// but MySQL only counts rows whose values changed unless clientFoundRows is set.
func TestMySQLDSNCountsMatchedRows(t *testing.T) {
	for _, dsn := range []string{
		"u:p@tcp(mysql:3306)/ourclaude?charset=utf8mb4",
		"u:p@tcp(mysql:3306)/ourclaude?clientFoundRows=false&loc=Europe%2FParis",
	} {
		formatted, err := mysqlDSN(dsn)
		if err != nil {
			t.Fatalf("mysqlDSN(%q): %v", dsn, err)
		}
		cfg, err := mysqldriver.ParseDSN(formatted)
		if err != nil {
			t.Fatalf("parse %q: %v", formatted, err)
		}
		if !cfg.ClientFoundRows || !cfg.ParseTime || cfg.Loc == nil {
			t.Fatalf("mysqlDSN(%q) = %q: clientFoundRows=%v parseTime=%v loc=%v", dsn, formatted, cfg.ClientFoundRows, cfg.ParseTime, cfg.Loc)
		}
	}
	formatted, _ := mysqlDSN("u:p@tcp(mysql:3306)/ourclaude?loc=Europe%2FParis")
	if cfg, _ := mysqldriver.ParseDSN(formatted); cfg.Loc.String() != "Europe/Paris" {
		t.Fatalf("explicit loc was overridden: %v", cfg.Loc)
	}
}

// Two web requests renewing one admin session in the same millisecond write
// identical values. Reporting 0 rows for the second one logged the admin out.
func TestMySQLUpdateWithUnchangedValuesReportsTheRow(t *testing.T) {
	db := openMySQLTestDB(t)
	admin := Admin{Username: "rows-admin", PasswordHash: "hash"}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	session := AdminSession{AdminID: admin.ID, TokenHash: "rows-session", LastUsedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	if err := db.Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	renewed := time.Now().Add(7 * 24 * time.Hour).Truncate(time.Millisecond)
	for attempt := 1; attempt <= 2; attempt++ {
		result := db.Model(&AdminSession{}).Where("id = ?", session.ID).
			Updates(map[string]any{"last_used_at": renewed, "expires_at": renewed})
		if result.Error != nil {
			t.Fatal(result.Error)
		}
		if result.RowsAffected != 1 {
			t.Fatalf("update %d affected %d rows, want 1", attempt, result.RowsAffected)
		}
	}
}

// openMySQLTestDB opens the throwaway database named by MYSQL_TEST_DSN and
// drops every table afterwards.
func openMySQLTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("MYSQL_TEST_DSN")
	if dsn == "" {
		t.Skip("MYSQL_TEST_DSN is not set")
	}
	if !strings.Contains(dsn, "ourclaude_test") {
		t.Fatal("MYSQL_TEST_DSN must target a database named ourclaude_test")
	}
	db, err := New("mysql", "", dsn)
	if err != nil {
		t.Fatalf("open MySQL: %v", err)
	}
	t.Cleanup(func() {
		db.Exec("SET FOREIGN_KEY_CHECKS=0")
		for index := len(schemaModels()) - 1; index >= 0; index-- {
			_ = db.Migrator().DropTable(schemaModels()[index])
		}
		db.Exec("SET FOREIGN_KEY_CHECKS=1")
		closeTestDB(t, db)
	})
	return db
}
