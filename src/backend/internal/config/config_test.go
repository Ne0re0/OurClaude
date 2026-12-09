package config

import "testing"

func TestLoadSelectsMySQLDSN(t *testing.T) {
	t.Setenv("DB_TYPE", "mysql")
	t.Setenv("MYSQL_DSN", "user:password@tcp(mysql:3306)/ourclaude")
	t.Setenv("POSTGRES_DSN", "postgres-dsn-must-not-be-used")

	cfg := Load()
	if cfg.DBType != "mysql" {
		t.Fatalf("DBType = %q, want mysql", cfg.DBType)
	}
	if got := cfg.DatabaseDSN(); got != "user:password@tcp(mysql:3306)/ourclaude" {
		t.Fatalf("DatabaseDSN = %q", got)
	}
}

func TestDatabaseDSNKeepsPostgresCompatibility(t *testing.T) {
	cfg := &Config{DBType: "postgres", PostgresDSN: "postgres-dsn", MySQLDSN: "mysql-dsn"}
	if got := cfg.DatabaseDSN(); got != "postgres-dsn" {
		t.Fatalf("DatabaseDSN = %q, want postgres-dsn", got)
	}
}
