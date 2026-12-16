// Package weeklyshare estimates how much of each Claude account's weekly quota
// a given proxy user has consumed, so a user can be capped to a percentage of
// every account ("20% of the week of each account").
//
// Anthropic only reports an account's overall weekly utilization, not who
// caused it. The share is therefore an attribution: the account's utilization
// is split between proxy users in proportion to the cost of what each of them
// sent through that account since the weekly window opened. Usage made on the
// account outside the proxy cannot be told apart and is spread the same way.
package weeklyshare

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"claude-proxy/internal/database"

	"gorm.io/gorm"
)

// CostFunc prices a usage row; it weights models the way the weekly quota does
// much better than raw token counts would.
type CostFunc func(model string, input, output, cacheRead, cacheWrite int64) float64

// AccountShare is one user's standing on one account for the current week.
type AccountShare struct {
	AccountID   uint       `json:"account_id"`
	AccountName string     `json:"account_name"`
	WeeklyPct   int        `json:"weekly_pct"`          // the account's overall weekly utilization
	UsedPct     float64    `json:"used_pct"`            // points of that utilization attributed to the user
	ResetsAt    *time.Time `json:"resets_at,omitempty"` // end of the account's weekly window
	// Known is false when there is no quota reading for the current window
	// (never polled, or the window has rolled over since the last poll). The
	// limit is not enforced on such an account.
	Known bool `json:"known"`
}

const week = 7 * 24 * time.Hour

// AccountIDsInPools lists every account of the given pools, whatever its
// status: the pool manager may still fall back to an exhausted or failing one.
func AccountIDsInPools(db *gorm.DB, poolIDs []uint) ([]uint, error) {
	var ids []uint
	if len(poolIDs) == 0 {
		return ids, nil
	}
	err := db.Table("claude_accounts").
		Joins("JOIN account_pools ON account_pools.account_id = claude_accounts.id").
		Where("account_pools.pool_id IN ?", poolIDs).
		Distinct().Pluck("claude_accounts.id", &ids).Error
	return ids, err
}

// AccountIDsForUserTeams lists the accounts linked to any team of the user.
func AccountIDsForUserTeams(db *gorm.DB, userID uint) ([]uint, error) {
	var ids []uint
	err := db.Table("team_accounts").
		Joins("JOIN user_teams ON user_teams.team_id = team_accounts.team_id").
		Joins("JOIN claude_accounts ON claude_accounts.id = team_accounts.account_id").
		Where("user_teams.user_id = ?", userID).
		Distinct().Pluck("team_accounts.account_id", &ids).Error
	return ids, err
}

// MergeIDs returns the union of two ID lists without duplicates.
func MergeIDs(a, b []uint) []uint {
	seen := make(map[uint]struct{}, len(a)+len(b))
	out := make([]uint, 0, len(a)+len(b))
	for _, list := range [][]uint{a, b} {
		for _, id := range list {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				out = append(out, id)
			}
		}
	}
	return out
}

// ForUser computes the user's share on each of the given accounts.
func ForUser(db *gorm.DB, userID uint, accountIDs []uint, cost CostFunc, now time.Time) ([]AccountShare, error) {
	return ForUsers(db, []uint{userID}, accountIDs, cost, now)
}

// ForUsers computes the combined share of a group of users (a whole team, or
// a single member) on each of the given accounts.
func ForUsers(db *gorm.DB, userIDs []uint, accountIDs []uint, cost CostFunc, now time.Time) ([]AccountShare, error) {
	shares := make([]AccountShare, 0, len(accountIDs))
	if len(accountIDs) == 0 {
		return shares, nil
	}
	var accounts []database.ClaudeAccount
	if err := db.Select("id", "name").Where("id IN ?", accountIDs).Order("id").Find(&accounts).Error; err != nil {
		return nil, err
	}
	var quotas []database.AccountQuota
	if err := db.Where("account_id IN ?", accountIDs).Find(&quotas).Error; err != nil {
		return nil, err
	}
	quotaByAccount := make(map[uint]database.AccountQuota, len(quotas))
	for _, q := range quotas {
		quotaByAccount[q.AccountID] = q
	}

	for _, account := range accounts {
		share := AccountShare{AccountID: account.ID, AccountName: account.Name}
		q, ok := quotaByAccount[account.ID]
		resetsAt, err := time.Parse(time.RFC3339, q.SevenDayResets)
		// A failed poll keeps the previous reading and only sets q.Error; that
		// reading still belongs to this window (utilization only grows within
		// one), so it is used rather than lifting the limit on every hiccup.
		if !ok || err != nil || !resetsAt.After(now) {
			shares = append(shares, share)
			continue
		}
		share.Known = true
		share.WeeklyPct = q.SevenDayPct
		share.ResetsAt = &resetsAt

		windowStart := resetsAt.Add(-week)
		total, err := windowCost(db.Where("account_id = ? AND created_at >= ?", account.ID, windowStart), cost)
		if err != nil {
			return nil, err
		}
		var mine float64
		if len(userIDs) > 0 {
			mine, err = windowCost(db.Where("account_id = ? AND created_at >= ? AND user_id IN ?", account.ID, windowStart, userIDs), cost)
			if err != nil {
				return nil, err
			}
		}
		if total > 0 {
			share.UsedPct = float64(q.SevenDayPct) * mine / total
		}
		shares = append(shares, share)
	}
	return shares, nil
}

func windowCost(scope *gorm.DB, cost CostFunc) (float64, error) {
	var rows []struct {
		Model        string
		InputTokens  int64
		OutputTokens int64
		CacheRead    int64
		CacheWrite   int64
	}
	err := scope.Model(&database.UsageLog{}).
		Select("model, COALESCE(SUM(input_tokens),0) AS input_tokens, COALESCE(SUM(output_tokens),0) AS output_tokens, " +
			"COALESCE(SUM(cache_read),0) AS cache_read, COALESCE(SUM(cache_write),0) AS cache_write").
		Group("model").Scan(&rows).Error
	if err != nil {
		return 0, err
	}
	var total float64
	for _, r := range rows {
		total += cost(r.Model, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheWrite)
	}
	return total, nil
}

// Blocked returns the accounts on which the group has reached limitPct, and the
// earliest moment one of them frees up. limitPct <= 0 means no limit.
func Blocked(shares []AccountShare, limitPct float64) (map[uint]struct{}, *time.Time) {
	blocked := make(map[uint]struct{})
	if limitPct <= 0 {
		return blocked, nil
	}
	var earliest *time.Time
	for _, s := range shares {
		if !s.Known || s.UsedPct < limitPct {
			continue
		}
		blocked[s.AccountID] = struct{}{}
		if s.ResetsAt != nil && (earliest == nil || s.ResetsAt.Before(*earliest)) {
			earliest = s.ResetsAt
		}
	}
	return blocked, earliest
}

// Rule is one cap that applies to a user: their own, or one inherited from a
// team they belong to.
type Rule struct {
	Label    string  `json:"label"`
	TeamID   uint    `json:"team_id,omitempty"` // 0 for the user's own limit
	TeamName string  `json:"team_name,omitempty"`
	LimitPct float64 `json:"limit_pct"` // the cap that applies to Group, per account
	TeamPct  int     `json:"team_limit_pct,omitempty"`
	Split    bool    `json:"split,omitempty"`   // team cap divided equally between its members
	Members  int     `json:"members,omitempty"` // team size when it matters
	// Group is whose usage counts against LimitPct: the user alone, or for a
	// shared (not split) team cap every member together.
	Group []uint `json:"-"`
}

// RulesFor lists every weekly cap that binds the user. All of them apply; on
// each account the tightest one decides.
//
//   - the user's own weekly_share_pct counts the user's usage alone;
//   - a team with a share and "split equally" gives each member
//     pct / members and counts each member's own usage;
//   - a team with a share and no split is one pot: the usage of all members
//     counts together against pct.
func RulesFor(db *gorm.DB, user *database.User) ([]Rule, error) {
	var rules []Rule
	if user.WeeklySharePct > 0 {
		rules = append(rules, Rule{Label: "user", LimitPct: float64(user.WeeklySharePct), Group: []uint{user.ID}})
	}
	var teams []database.Team
	if err := db.Select("teams.id", "teams.name", "teams.weekly_share_pct", "teams.weekly_share_split").
		Joins("JOIN user_teams ON user_teams.team_id = teams.id").
		Where("user_teams.user_id = ? AND teams.weekly_share_pct > 0", user.ID).
		Order("teams.id").Find(&teams).Error; err != nil {
		return nil, err
	}
	for _, team := range teams {
		var members []uint
		if err := db.Model(&database.UserTeam{}).Where("team_id = ?", team.ID).Order("user_id").Pluck("user_id", &members).Error; err != nil {
			return nil, err
		}
		rule := Rule{Label: "team", TeamID: team.ID, TeamName: team.Name, TeamPct: team.WeeklySharePct, Split: team.WeeklyShareSplit, Members: len(members)}
		if team.WeeklyShareSplit && len(members) > 0 {
			rule.LimitPct = float64(team.WeeklySharePct) / float64(len(members))
			rule.Group = []uint{user.ID}
		} else {
			rule.LimitPct = float64(team.WeeklySharePct)
			rule.Group = members
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func fmtPct(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

// Describe says in one phrase what the rule is, for refusal messages.
func (r Rule) Describe() string {
	switch {
	case r.TeamID == 0:
		return fmt.Sprintf("your limit of %s%%", fmtPct(r.LimitPct))
	case r.Split:
		return fmt.Sprintf("team %q allows you %s%% each: its %d%% split equally between %d members", r.TeamName, fmtPct(r.LimitPct), r.TeamPct, r.Members)
	default:
		return fmt.Sprintf("team %q limit of %d%% shared by its %d members", r.TeamName, r.TeamPct, r.Members)
	}
}
