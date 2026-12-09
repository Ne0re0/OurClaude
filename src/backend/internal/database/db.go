package database

import (
	"fmt"
	"strings"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// New opens a database connection based on the provided type.
// dbType: "sqlite" (default), "postgres", or "mysql"
// path: SQLite file path (ignored for server databases)
// dsn: PostgreSQL or MySQL DSN (ignored for sqlite)
func New(dbType, path, dsn string) (*gorm.DB, error) {
	var dialector gorm.Dialector

	switch strings.ToLower(dbType) {
	case "postgres":
		if dsn == "" {
			return nil, fmt.Errorf("POSTGRES_DSN is required when DB_TYPE=postgres")
		}
		dialector = postgres.Open(dsn)
	case "mysql":
		if dsn == "" {
			return nil, fmt.Errorf("MYSQL_DSN is required when DB_TYPE=mysql")
		}
		mysqlConfig, err := mysqldriver.ParseDSN(dsn)
		if err != nil {
			return nil, fmt.Errorf("parse MYSQL_DSN: %w", err)
		}
		mysqlConfig.ParseTime = true
		if mysqlConfig.Loc == nil {
			mysqlConfig.Loc = time.UTC
		}
		dialector = mysql.Open(mysqlConfig.FormatDSN())
	case "sqlite", "":
		dialector = sqlite.Open(path)
	default:
		return nil, fmt.Errorf("unsupported DB_TYPE %q (expected sqlite, postgres, or mysql)", dbType)
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, err
	}

	if db.Dialector.Name() == "sqlite" {
		sqlDB, err := db.DB()
		if err != nil {
			return nil, err
		}
		db.Exec("PRAGMA journal_mode=WAL")
		db.Exec("PRAGMA busy_timeout=5000")
		// WAL supports concurrent readers
		sqlDB.SetMaxOpenConns(10)
		sqlDB.SetMaxIdleConns(2)
	}

	err = db.AutoMigrate(schemaModels()...)
	if err != nil {
		return nil, err
	}

	// Composite indexes for frequent query patterns
	indexes := []struct {
		model   any
		name    string
		columns string
	}{
		{&UsageLog{}, "idx_usage_user_created", "user_id, created_at"},
		{&UsageLog{}, "idx_usage_account_created", "account_id, created_at"},
		{&ConversationLog{}, "idx_conv_user_created", "user_id, created_at"},
	}
	for _, index := range indexes {
		if !db.Migrator().HasIndex(index.model, index.name) {
			if err := db.Exec(fmt.Sprintf("CREATE INDEX %s ON %s(%s)", index.name, tableName(db, index.model), index.columns)).Error; err != nil {
				return nil, fmt.Errorf("create index %s: %w", index.name, err)
			}
		}
	}

	return db, nil
}

func tableName(db *gorm.DB, model any) string {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		panic(err)
	}
	return stmt.Schema.Table
}
