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
	Table string
	Rows  int64
}

type MigrationReport struct {
	Tables              []TableMigration
	TotalRows           int64
	NormalizedZeroTimes int64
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
				if err := destinationTx.Model(model).Count(&destinationCount).Error; err != nil {
					return fmt.Errorf("count destination table %s: %w", table, err)
				}
				if destinationCount != 0 {
					return fmt.Errorf("destination table %s is not empty (%d rows); refusing to merge databases", table, destinationCount)
				}
				report.Tables = append(report.Tables, TableMigration{Table: table, Rows: sourceCount})
				report.TotalRows += sourceCount
			}

			for index, model := range schemaModels() {
				table := report.Tables[index].Table
				slice := reflect.New(reflect.SliceOf(reflect.TypeOf(model).Elem()))
				query := sourceTx.Model(model).Order(clause.PrimaryKey)
				if err := query.FindInBatches(slice.Interface(), batchSize, func(batch *gorm.DB, _ int) error {
					if batch.RowsAffected == 0 {
						return nil
					}
					if destinationTx.Dialector.Name() == "mysql" {
						report.NormalizedZeroTimes += normalizeMySQLTimes(slice.Elem())
					}
					if err := destinationTx.Omit(clause.Associations).CreateInBatches(slice.Interface(), batchSize).Error; err != nil {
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
