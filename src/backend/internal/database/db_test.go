package database

import (
	"strings"
	"testing"
)

func TestNewRejectsUnsupportedDatabaseType(t *testing.T) {
	_, err := New("oracle", "", "")
	if err == nil || !strings.Contains(err.Error(), "unsupported DB_TYPE") {
		t.Fatalf("expected unsupported DB_TYPE error, got %v", err)
	}
}

func TestNewRequiresMySQLDSN(t *testing.T) {
	_, err := New("mysql", "", "")
	if err == nil || !strings.Contains(err.Error(), "MYSQL_DSN is required") {
		t.Fatalf("expected missing MYSQL_DSN error, got %v", err)
	}
}
