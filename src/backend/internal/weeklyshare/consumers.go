package weeklyshare

import (
	"sort"
	"time"

	"claude-proxy/internal/database"

	"gorm.io/gorm"
)

// Consumer is one proxy user's attributed part of an account's weekly quota.
type Consumer struct {
	UserID  uint    `json:"user_id"`
	Name    string  `json:"name"`
	UsedPct float64 `json:"used_pct"` // points of the account's weekly utilization
}

// TeamConsumption is what the members of one team consumed on an account. A
// user in several teams counts in each of them.
type TeamConsumption struct {
	TeamID  uint       `json:"team_id"`
	Name    string     `json:"name"`
	UsedPct float64    `json:"used_pct"`
	Members []Consumer `json:"members"`
}

// AccountConsumption says who consumed an account's current weekly window.
type AccountConsumption struct {
	AccountID uint              `json:"account_id"`
	Known     bool              `json:"known"` // false: no quota reading for the current window
	WeeklyPct int               `json:"weekly_pct"`
	ResetsAt  *time.Time        `json:"resets_at,omitempty"`
	Teams     []TeamConsumption `json:"teams"`
	NoTeam    []Consumer        `json:"no_team"` // consumers who belong to no team
}

// Consumption attributes each account's weekly utilization to the users who
// sent traffic through it, in proportion to the cost of what each sent since
// the window opened (see the package comment for the caveats), then groups the
// users by team. Only users with some consumption are listed, biggest first.
func Consumption(db *gorm.DB, accountIDs []uint, cost CostFunc, now time.Time) ([]AccountConsumption, error) {
	result := make([]AccountConsumption, 0, len(accountIDs))
	if len(accountIDs) == 0 {
		return result, nil
	}
	var quotas []database.AccountQuota
	if err := db.Where("account_id IN ?", accountIDs).Find(&quotas).Error; err != nil {
		return nil, err
	}
	quotaByAccount := make(map[uint]database.AccountQuota, len(quotas))
	for _, q := range quotas {
		quotaByAccount[q.AccountID] = q
	}

	type usageRow struct {
		UserID       uint
		Model        string
		InputTokens  int64
		OutputTokens int64
		CacheRead    int64
		CacheWrite   int64
	}
	perAccount := make(map[uint]map[uint]float64) // account -> user -> cost
	userSet := make(map[uint]struct{})
	for _, id := range accountIDs {
		q, ok := quotaByAccount[id]
		resetsAt, err := time.Parse(time.RFC3339, q.SevenDayResets)
		if !ok || err != nil || !resetsAt.After(now) {
			continue
		}
		var rows []usageRow
		if err := db.Model(&database.UsageLog{}).
			Select("user_id, model, COALESCE(SUM(input_tokens),0) AS input_tokens, COALESCE(SUM(output_tokens),0) AS output_tokens, "+
				"COALESCE(SUM(cache_read),0) AS cache_read, COALESCE(SUM(cache_write),0) AS cache_write").
			Where("account_id = ? AND created_at >= ?", id, resetsAt.Add(-week)).
			Group("user_id, model").Scan(&rows).Error; err != nil {
			return nil, err
		}
		costs := make(map[uint]float64)
		for _, r := range rows {
			costs[r.UserID] += cost(r.Model, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheWrite)
			userSet[r.UserID] = struct{}{}
		}
		perAccount[id] = costs
	}

	names := make(map[uint]string, len(userSet))
	userTeams := make(map[uint][]database.Team)
	if len(userSet) > 0 {
		userIDs := make([]uint, 0, len(userSet))
		for id := range userSet {
			userIDs = append(userIDs, id)
		}
		var users []database.User
		if err := db.Select("id", "name").Where("id IN ?", userIDs).Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			names[u.ID] = u.Name
		}
		var memberships []struct {
			UserID uint
			TeamID uint
			Name   string
		}
		if err := db.Table("user_teams").
			Select("user_teams.user_id AS user_id, teams.id AS team_id, teams.name AS name").
			Joins("JOIN teams ON teams.id = user_teams.team_id").
			Where("user_teams.user_id IN ?", userIDs).Order("teams.id").Scan(&memberships).Error; err != nil {
			return nil, err
		}
		for _, m := range memberships {
			userTeams[m.UserID] = append(userTeams[m.UserID], database.Team{ID: m.TeamID, Name: m.Name})
		}
	}

	for _, id := range accountIDs {
		entry := AccountConsumption{AccountID: id, Teams: []TeamConsumption{}, NoTeam: []Consumer{}}
		q, ok := quotaByAccount[id]
		resetsAt, err := time.Parse(time.RFC3339, q.SevenDayResets)
		if !ok || err != nil || !resetsAt.After(now) {
			result = append(result, entry)
			continue
		}
		entry.Known, entry.WeeklyPct, entry.ResetsAt = true, q.SevenDayPct, &resetsAt

		var total float64
		for _, c := range perAccount[id] {
			total += c
		}
		byTeam := make(map[uint]*TeamConsumption)
		for userID, c := range perAccount[id] {
			if total <= 0 || c <= 0 {
				continue
			}
			consumer := Consumer{UserID: userID, Name: names[userID], UsedPct: float64(q.SevenDayPct) * c / total}
			teams := userTeams[userID]
			if len(teams) == 0 {
				entry.NoTeam = append(entry.NoTeam, consumer)
				continue
			}
			for _, team := range teams {
				tc := byTeam[team.ID]
				if tc == nil {
					tc = &TeamConsumption{TeamID: team.ID, Name: team.Name, Members: []Consumer{}}
					byTeam[team.ID] = tc
				}
				tc.UsedPct += consumer.UsedPct
				tc.Members = append(tc.Members, consumer)
			}
		}
		byUsed := func(c []Consumer) {
			sort.Slice(c, func(i, j int) bool {
				if c[i].UsedPct != c[j].UsedPct {
					return c[i].UsedPct > c[j].UsedPct
				}
				return c[i].UserID < c[j].UserID
			})
		}
		for _, tc := range byTeam {
			byUsed(tc.Members)
			entry.Teams = append(entry.Teams, *tc)
		}
		sort.Slice(entry.Teams, func(i, j int) bool {
			if entry.Teams[i].UsedPct != entry.Teams[j].UsedPct {
				return entry.Teams[i].UsedPct > entry.Teams[j].UsedPct
			}
			return entry.Teams[i].TeamID < entry.Teams[j].TeamID
		})
		byUsed(entry.NoTeam)
		result = append(result, entry)
	}
	return result, nil
}
