package proxy

import "testing"

func TestModelRulePermits(t *testing.T) {
	for _, tc := range []struct {
		name             string
		allowed, blocked string
		model            string
		want             bool
	}{
		{"empty rule allows everything", "", "", "claude-mythos-5-2", true},
		{"allowlist exact", "claude-opus-5-5, claude-haiku-5-5", "", "claude-opus-5-5", true},
		{"allowlist miss", "claude-opus-5-5", "", "claude-opus-5", false},
		{"allowlist is case-insensitive", "Claude-Opus-5-5", "", "CLAUDE-OPUS-5-5", true},
		{"allowlist wildcard", "claude-opus-*", "", "claude-opus-4-8", true},
		{"blocklist exact", "", "claude-mythos-5-2", "claude-mythos-5-2", false},
		{"blocklist leaves others", "", "claude-mythos-5-2", "claude-mythos-5-1", true},
		{"blocklist prefix wildcard", "", "claude-mythos-*,claude-fable-*", "claude-fable-5-1", false},
		{"blocklist infix wildcard", "", "*mythos*", "claude-mythos-5-2", false},
		{"wildcard does not over-match", "", "claude-mythos-*", "claude-opus-5-5", true},
		{"multi-star pattern", "", "claude-*-5-2", "claude-fable-5-2", false},
		{"multi-star pattern miss", "", "claude-*-5-2", "claude-fable-5-1", true},
		{"blocklist wins over allowlist", "claude-*", "claude-mythos-*", "claude-mythos-5-2", false},
		{"display suffix cannot dodge a blocklist", "", "claude-mythos-5-2", "claude-mythos-5-2[1m]", false},
		{"display suffix still matches an allowlist", "claude-opus-5-5", "", "claude-opus-5-5[1m]", true},
		{"blank entries are ignored", " , ,", " ,", "claude-opus-5-5", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := newModelRule(tc.allowed, tc.blocked).permits(tc.model); got != tc.want {
				t.Fatalf("permits(%q) with allowed=%q blocked=%q = %v, want %v", tc.model, tc.allowed, tc.blocked, got, tc.want)
			}
		})
	}
}
