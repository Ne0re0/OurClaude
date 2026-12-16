package proxy

import "strings"

// normalizeModel lower-cases a model ID and drops the display suffix Claude Code
// may append ("claude-opus-5-5[1m]"), so a rule cannot be dodged with it.
func normalizeModel(model string) string {
	if idx := strings.IndexByte(model, '['); idx != -1 {
		model = model[:idx]
	}
	return strings.ToLower(strings.TrimSpace(model))
}

// modelPatterns parses a comma-separated model list. Entries are
// case-insensitive and may use '*' as a wildcard ("claude-mythos-*").
func modelPatterns(list string) []string {
	var patterns []string
	for _, p := range strings.Split(list, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			patterns = append(patterns, p)
		}
	}
	return patterns
}

func wildcardMatch(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		idx := strings.Index(s, part)
		if idx == -1 {
			return false
		}
		s = s[idx+len(part):]
	}
	return strings.HasSuffix(s, last)
}

// matchesAny expects a model already passed through normalizeModel.
func matchesAny(patterns []string, model string) bool {
	for _, p := range patterns {
		if wildcardMatch(p, model) {
			return true
		}
	}
	return false
}

// modelRule is one layer of model restrictions (a user, a team or a pool).
// An empty allowlist allows everything; the blocklist always wins.
type modelRule struct {
	allowed []string
	blocked []string
}

func newModelRule(allowed, blocked string) modelRule {
	return modelRule{allowed: modelPatterns(allowed), blocked: modelPatterns(blocked)}
}

func (r modelRule) permits(model string) bool {
	model = normalizeModel(model)
	if len(r.allowed) > 0 && !matchesAny(r.allowed, model) {
		return false
	}
	return !matchesAny(r.blocked, model)
}
