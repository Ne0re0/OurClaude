package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	"claude-proxy/internal/database"
)

func main() {
	sqlitePath := flag.String("sqlite", envOrDefault("DB_PATH", "/data/claude-proxy.db"), "path to the source SQLite database")
	mysqlDSN := flag.String("mysql-dsn", os.Getenv("MYSQL_DSN"), "destination MySQL DSN (or set MYSQL_DSN)")
	batchSize := flag.Int("batch-size", 500, "rows copied per insert batch")
	flag.Parse()

	if *mysqlDSN == "" {
		log.Fatal("MYSQL_DSN or --mysql-dsn is required")
	}

	source, err := database.OpenSQLiteReadOnly(*sqlitePath)
	if err != nil {
		log.Fatalf("open source: %v", err)
	}
	destination, err := database.New("mysql", "", *mysqlDSN)
	if err != nil {
		log.Fatalf("open destination: %v", err)
	}

	report, err := database.Migrate(source, destination, *batchSize)
	if err != nil {
		log.Fatalf("migration failed (destination transaction rolled back): %v", err)
	}
	for _, table := range report.Tables {
		fmt.Printf("%-24s %d", table.Table, table.Rows)
		if table.Skipped > 0 {
			fmt.Printf(" (skipped %d orphan rows)", table.Skipped)
		}
		fmt.Println()
	}
	if report.NormalizedZeroTimes > 0 {
		fmt.Printf("warning: normalized %d pre-1000 timestamps to MySQL's minimum DATETIME value\n", report.NormalizedZeroTimes)
	}
	if report.NormalizedOrphanReferences > 0 {
		fmt.Printf("warning: cleared %d optional references to deleted records\n", report.NormalizedOrphanReferences)
	}
	if report.SkippedOrphanRows > 0 {
		fmt.Printf("warning: skipped %d orphan join/cache rows\n", report.SkippedOrphanRows)
	}
	fmt.Printf("migration complete: %d rows across %d tables\n", report.TotalRows, len(report.Tables))
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
