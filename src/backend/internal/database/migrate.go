package database

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

const defaultMigrationBatchSize = 500

type TableMigration struct {
	Table   string
	Rows    int64
	Skipped int64
}

type MigrationReport struct {
	Tables                     []TableMigration
	TotalRows                  int64
	NormalizedZeroTimes        int64
	NormalizedOrphanReferences int64
	SkippedOrphanRows          int64
}

// OpenSQLiteReadOnly opens an existing SQLite database without applying schema
// changes. The application must be stopped before migration so the snapshot is
// stable and no writes are lost during cutover.
func OpenSQLiteReadOnly(path string) (*gorm.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("SQLite path is required")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve SQLite path: %w", err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("stat SQLite database: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("SQLite path is not a regular file: %s", absPath)
	}

	dsn := (&url.URL{Scheme: "file", Path: absPath, RawQuery: "mode=ro&_busy_timeout=5000"}).String()
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, fmt.Errorf("open SQLite database read-only: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	if err := db.Exec("PRAGMA query_only=ON").Error; err != nil {
		return nil, fmt.Errorf("make SQLite connection read-only: %w", err)
	}
	return db, nil
}

// Migrate copies every application table while preserving primary keys. The
// destination must already have the current schema and must be completely
// empty. All destination inserts are committed atomically, then row counts are
// checked against the consistent source transaction.
func Migrate(source, destination *gorm.DB, batchSize int) (*MigrationReport, error) {
	if source == nil || destination == nil {
		return nil, fmt.Errorf("source and destination databases are required")
	}
	if batchSize <= 0 {
		batchSize = defaultMigrationBatchSize
	}

	report := &MigrationReport{}
	err := source.Transaction(func(sourceTx *gorm.DB) error {
		return destination.Transaction(func(destinationTx *gorm.DB) error {
			for _, model := range schemaModels() {
				table := tableName(sourceTx, model)
				var sourceCount, destinationCount int64
				if err := sourceTx.Model(model).Count(&sourceCount).Error; err != nil {
					return fmt.Errorf("count source table %s: %w", table, err)
				}
				expectedCount := sourceCount
				var skipped int64
				if destinationTx.Dialector.Name() == "mysql" {
					normalized, omitted, err := mysqlOrphanCounts(sourceTx, model)
					if err != nil {
						return fmt.Errorf("inspect source table %s: %w", table, err)
					}
					report.NormalizedOrphanReferences += normalized
					report.SkippedOrphanRows += omitted
					skipped = omitted
					expectedCount -= omitted
				}
				if err := destinationTx.Model(model).Count(&destinationCount).Error; err != nil {
					return fmt.Errorf("count destination table %s: %w", table, err)
				}
				if destinationCount != 0 {
					return fmt.Errorf("destination table %s is not empty (%d rows); refusing to merge databases", table, destinationCount)
				}
				report.Tables = append(report.Tables, TableMigration{Table: table, Rows: expectedCount, Skipped: skipped})
				report.TotalRows += expectedCount
			}

			for index, model := range schemaModels() {
				table := report.Tables[index].Table
				slice := reflect.New(reflect.SliceOf(reflect.TypeOf(model).Elem()))
				query := sourceTx.Model(model).Order(clause.PrimaryKey)
				if err := query.FindInBatches(slice.Interface(), batchSize, func(batch *gorm.DB, _ int) error {
					if batch.RowsAffected == 0 {
						return nil
					}
					destinationBatch := slice.Interface()
					if destinationTx.Dialector.Name() == "mysql" {
						report.NormalizedZeroTimes += normalizeMySQLTimes(slice.Elem())
						var err error
						destinationBatch, err = prepareMySQLBatch(sourceTx, slice.Interface())
						if err != nil {
							return fmt.Errorf("prepare table %s: %w", table, err)
						}
						if reflect.ValueOf(destinationBatch).Elem().Len() == 0 {
							return nil
						}
					}
					if err := destinationTx.Omit(clause.Associations).CreateInBatches(destinationBatch, batchSize).Error; err != nil {
						return fmt.Errorf("copy table %s: %w", table, err)
					}
					return nil
				}).Error; err != nil {
					return err
				}

				var copied int64
				if err := destinationTx.Model(model).Count(&copied).Error; err != nil {
					return fmt.Errorf("verify destination table %s: %w", table, err)
				}
				if copied != report.Tables[index].Rows {
					return fmt.Errorf("verify table %s: source has %d rows, destination has %d", table, report.Tables[index].Rows, copied)
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return report, nil
}

func mysqlOrphanCounts(source *gorm.DB, model any) (normalized, skipped int64, err error) {
	switch model.(type) {
	case *DownloadLink:
		err = source.Model(&DownloadLink{}).
			Where("user_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM users WHERE users.id = download_links.user_id)").
			Count(&normalized).Error
	case *InvitePool:
		err = source.Model(&InvitePool{}).
			Where("NOT EXISTS (SELECT 1 FROM invite_tokens WHERE invite_tokens.id = invite_pools.invite_id)").
			Count(&skipped).Error
	case *AccountQuota:
		err = source.Model(&AccountQuota{}).
			Where("NOT EXISTS (SELECT 1 FROM claude_accounts WHERE claude_accounts.id = account_quota.account_id)").
			Count(&skipped).Error
	}
	return normalized, skipped, err
}

func prepareMySQLBatch(source *gorm.DB, batch any) (any, error) {
	switch rows := batch.(type) {
	case *[]DownloadLink:
		prepared := append([]DownloadLink(nil), (*rows)...)
		for index := range prepared {
			userID := prepared[index].UserID
			if userID == nil {
				continue
			}
			var count int64
			if err := source.Model(&User{}).Where("id = ?", *userID).Count(&count).Error; err != nil {
				return nil, err
			}
			if count == 0 {
				prepared[index].UserID = nil
			}
		}
		return &prepared, nil
	case *[]InvitePool:
		kept := make([]InvitePool, 0, len(*rows))
		for _, row := range *rows {
			var count int64
			if err := source.Model(&InviteToken{}).Where("id = ?", row.InviteID).Count(&count).Error; err != nil {
				return nil, err
			}
			if count > 0 {
				kept = append(kept, row)
			}
		}
		return &kept, nil
	case *[]AccountQuota:
		kept := make([]AccountQuota, 0, len(*rows))
		for _, row := range *rows {
			var count int64
			if err := source.Model(&ClaudeAccount{}).Where("id = ?", row.AccountID).Count(&count).Error; err != nil {
				return nil, err
			}
			if count > 0 {
				kept = append(kept, row)
			}
		}
		return &kept, nil
	}
	return batch, nil
}

var (
	timeType         = reflect.TypeOf(time.Time{})
	timePointerType  = reflect.TypeOf((*time.Time)(nil))
	mysqlMinimumTime = time.Date(1000, time.January, 1, 0, 0, 0, 0, time.UTC)
)

// SQLite can store Go's year-one zero time, while MySQL DATETIME starts at
// year 1000. Preserve the "unset" meaning with MySQL's minimum valid value so
// one legacy row cannot abort an otherwise complete migration.
func normalizeMySQLTimes(rows reflect.Value) int64 {
	var normalized int64
	for rowIndex := 0; rowIndex < rows.Len(); rowIndex++ {
		row := rows.Index(rowIndex)
		for fieldIndex := 0; fieldIndex < row.NumField(); fieldIndex++ {
			field := row.Field(fieldIndex)
			switch field.Type() {
			case timeType:
				if field.CanSet() && field.Interface().(time.Time).Before(mysqlMinimumTime) {
					field.Set(reflect.ValueOf(mysqlMinimumTime))
					normalized++
				}
			case timePointerType:
				if field.CanSet() && !field.IsNil() && field.Elem().Interface().(time.Time).Before(mysqlMinimumTime) {
					value := mysqlMinimumTime
					field.Set(reflect.ValueOf(&value))
					normalized++
				}
			}
		}
	}
	return normalized
}
