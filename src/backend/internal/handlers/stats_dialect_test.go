package handlers

import (
	"strings"
	"testing"
)

func TestHeatmapTimeSelectByDialect(t *testing.T) {
	tests := map[string]string{
		"sqlite":   "strftime",
		"postgres": "EXTRACT(DOW",
		"mysql":    "DAYOFWEEK",
	}
	for dialect, expected := range tests {
		t.Run(dialect, func(t *testing.T) {
			if query := heatmapTimeSelect(dialect); !strings.Contains(query, expected) {
				t.Fatalf("query %q does not contain %q", query, expected)
			}
		})
	}
}
