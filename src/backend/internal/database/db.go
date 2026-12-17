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
		mysqlDSN, err := mysqlDSN(dsn)
		if err != nil {
			return nil, err
		}
		dialector = mysql.Open(mysqlDSN)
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

	if err := migrateLegacyUserTeams(db); err != nil {
		return nil, fmt.Errorf("migrate users.team_id to user_teams: %w", err)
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

// mysqlDSN forces the driver options the code relies on. clientFoundRows makes
// RowsAffected count matched rows, as SQLite and PostgreSQL do: without it an
// UPDATE that writes identical values reports 0 rows, which callers read as
// "row not found" (two simultaneous admin session renewals logged the admin out).
func mysqlDSN(dsn string) (string, error) {
	mysqlConfig, err := mysqldriver.ParseDSN(dsn)
	if err != nil {
		return "", fmt.Errorf("parse MYSQL_DSN: %w", err)
	}
	mysqlConfig.ParseTime = true
	mysqlConfig.ClientFoundRows = true
	if mysqlConfig.Loc == nil {
		mysqlConfig.Loc = time.UTC
	}
	return mysqlConfig.FormatDSN(), nil
}

// migrateLegacyUserTeams moves memberships from the old single users.team_id
// column into user_teams. The column is cleared afterwards so that the copy
// runs once: otherwise a user removed from a team would rejoin it on restart.
func migrateLegacyUserTeams(db *gorm.DB) error {
	if !db.Migrator().HasColumn(&User{}, "team_id") {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO user_teams (user_id, team_id)
			SELECT u.id, u.team_id FROM users u
			WHERE u.team_id IS NOT NULL
			  AND EXISTS (SELECT 1 FROM teams t WHERE t.id = u.team_id)
			  AND NOT EXISTS (SELECT 1 FROM user_teams ut WHERE ut.user_id = u.id AND ut.team_id = u.team_id)`).Error; err != nil {
			return err
		}
		return tx.Exec("UPDATE users SET team_id = NULL WHERE team_id IS NOT NULL").Error
	})
}

func tableName(db *gorm.DB, model any) string {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		panic(err)
	}
	return stmt.Schema.Table
}
