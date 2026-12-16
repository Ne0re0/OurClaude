package weeklyshare

import (
	"math"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"claude-proxy/internal/database"

	"gorm.io/gorm"
)

// flatCost prices every token the same except Opus, which costs 5x: enough to
// tell cost weighting from token counting.
func flatCost(model string, input, output, cacheRead, cacheWrite int64) float64 {
	tokens := float64(input + output + cacheRead + cacheWrite)
	if model == "claude-opus-5-5" {
		return tokens * 5
	}
	return tokens
}

func newDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "share.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func seed(t *testing.T, db *gorm.DB, rows ...any) {
	t.Helper()
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}
}

func account(id uint) *database.ClaudeAccount {
	return &database.ClaudeAccount{ID: id, Name: "acc", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: string(rune('a' + id)), Status: "active"}
}

func usage(user, acc uint, model string, tokens int, at time.Time) *database.UsageLog {
	return &database.UsageLog{UserID: user, AccountID: acc, Model: model, InputTokens: tokens, CreatedAt: at}
}

func TestForUserAttributesUtilizationByCost(t *testing.T) {
	db := newDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	resets := now.Add(3 * 24 * time.Hour) // window opened 4 days ago
	windowStart := resets.Add(-week)

	seed(t, db,
		account(1), account(2), account(3), account(4), account(5),
		&database.AccountQuota{AccountID: 1, SevenDayPct: 60, SevenDayResets: resets.Format(time.RFC3339)},
		// Account 2: the last reading belongs to a window that already ended.
		&database.AccountQuota{AccountID: 2, SevenDayPct: 90, SevenDayResets: now.Add(-time.Hour).Format(time.RFC3339)},
		// Account 3: the latest poll failed; the previous reading is still there.
		&database.AccountQuota{AccountID: 3, SevenDayPct: 90, SevenDayResets: resets.Format(time.RFC3339), Error: "rate limited (429) — will back off"},
		// Account 4: never polled. Account 5: polled, nobody used it through the proxy.
		// (with the microsecond timestamp format Anthropic actually returns)
		&database.AccountQuota{AccountID: 5, SevenDayPct: 40, SevenDayResets: resets.Format("2006-01-02T15:04:05.000000-07:00")},

		// Account 1, inside the window. User 1: 100 sonnet + 20 opus (=100) => cost 200.
		usage(1, 1, "claude-sonnet-5-5", 100, windowStart.Add(time.Hour)),
		usage(1, 1, "claude-opus-5-5", 20, now.Add(-time.Minute)),
		// User 2: 600 sonnet => cost 600. Total 800, user 1 holds a quarter.
		usage(2, 1, "claude-sonnet-5-5", 600, now.Add(-2*time.Hour)),
		// Before the window opened: must not count for anybody.
		usage(1, 1, "claude-sonnet-5-5", 100000, windowStart.Add(-time.Minute)),
		// Other accounts must not leak into account 1.
		usage(1, 2, "claude-sonnet-5-5", 5000, now.Add(-time.Hour)),
		usage(1, 3, "claude-sonnet-5-5", 5000, now.Add(-time.Hour)),
	)

	shares, err := ForUser(db, 1, []uint{1, 2, 3, 4, 5}, flatCost, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(shares) != 5 {
		t.Fatalf("got %d shares, want 5", len(shares))
	}
	byID := map[uint]AccountShare{}
	for _, s := range shares {
		byID[s.AccountID] = s
	}

	if s := byID[1]; !s.Known || s.WeeklyPct != 60 || math.Abs(s.UsedPct-15) > 1e-9 || s.ResetsAt == nil || !s.ResetsAt.Equal(resets) {
		t.Errorf("account 1: got %+v, want known, 60%% weekly, 15 points used", s)
	}
	for _, id := range []uint{2, 4} {
		if s := byID[id]; s.Known || s.UsedPct != 0 {
			t.Errorf("account %d has no reading for the current window and must be unknown, got %+v", id, s)
		}
	}
	// A failed poll must not lift the limit: user 1 is alone on account 3.
	if s := byID[3]; !s.Known || math.Abs(s.UsedPct-90) > 1e-9 {
		t.Errorf("account 3: a poll error should keep the last reading (90 points), got %+v", s)
	}
	if s := byID[5]; !s.Known || s.UsedPct != 0 {
		t.Errorf("account 5: unused through the proxy, want known with 0 points, got %+v", s)
	}

	// The other user holds the remaining three quarters; a stranger holds nothing.
	other, _ := ForUser(db, 2, []uint{1}, flatCost, now)
	if math.Abs(other[0].UsedPct-45) > 1e-9 {
		t.Errorf("user 2 on account 1: got %v points, want 45", other[0].UsedPct)
	}
	stranger, _ := ForUser(db, 3, []uint{1}, flatCost, now)
	if stranger[0].UsedPct != 0 {
		t.Errorf("user 3 on account 1: got %v points, want 0", stranger[0].UsedPct)
	}
}

func TestBlocked(t *testing.T) {
	soon := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	later := soon.Add(48 * time.Hour)
	shares := []AccountShare{
		{AccountID: 1, Known: true, UsedPct: 20, ResetsAt: &later},   // exactly at the limit
		{AccountID: 2, Known: true, UsedPct: 19.99, ResetsAt: &soon}, // just under
		{AccountID: 3, Known: true, UsedPct: 55, ResetsAt: &soon},    // over
		{AccountID: 4, Known: false, UsedPct: 0},                     // no reading: never blocked
	}
	blocked, reset := Blocked(shares, 20)
	if len(blocked) != 2 {
		t.Fatalf("blocked: got %v, want accounts 1 and 3", blocked)
	}
	for _, id := range []uint{1, 3} {
		if _, ok := blocked[id]; !ok {
			t.Errorf("account %d should be blocked", id)
		}
	}
	if reset == nil || !reset.Equal(soon) {
		t.Errorf("earliest reset: got %v, want %v", reset, soon)
	}
	if blocked, reset := Blocked(shares, 0); len(blocked) != 0 || reset != nil {
		t.Errorf("no limit must block nothing, got %v %v", blocked, reset)
	}
	if blocked, _ := Blocked(shares, 100); len(blocked) != 0 {
		t.Errorf("100%% must block nothing here, got %v", blocked)
	}
}

func TestAccountIDsInPools(t *testing.T) {
	db := newDB(t)
	failing := account(3)
	failing.Status = "error"
	seed(t, db, account(1), account(2), failing, account(4),
		&database.AccountPool{AccountID: 1, PoolID: 1},
		&database.AccountPool{AccountID: 1, PoolID: 2}, // in two of the user's pools: listed once
		&database.AccountPool{AccountID: 2, PoolID: 2},
		&database.AccountPool{AccountID: 3, PoolID: 1},
		&database.AccountPool{AccountID: 4, PoolID: 9}, // someone else's pool
	)
	ids, err := AccountIDsInPools(db, []uint{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) != 3 || ids[0] != 1 || ids[1] != 2 || ids[2] != 3 {
		t.Fatalf("got %v, want accounts 1, 2 and 3", ids)
	}
	if ids, _ := AccountIDsInPools(db, nil); len(ids) != 0 {
		t.Fatalf("no pools: got %v", ids)
	}
}

func TestForUsersSumsAGroup(t *testing.T) {
	db := newDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	resets := now.Add(3 * 24 * time.Hour)
	seed(t, db, account(1),
		&database.AccountQuota{AccountID: 1, SevenDayPct: 50, SevenDayResets: resets.Format(time.RFC3339)},
		usage(1, 1, "claude-sonnet-5-5", 100, now.Add(-time.Hour)),
		usage(2, 1, "claude-sonnet-5-5", 300, now.Add(-time.Hour)),
		usage(3, 1, "claude-sonnet-5-5", 600, now.Add(-time.Hour)),
	)
	group, err := ForUsers(db, []uint{1, 2}, []uint{1}, flatCost, now)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(group[0].UsedPct-20) > 1e-9 { // 400 of 1000 => 40% of the 50 points
		t.Errorf("users 1+2: got %v points, want 20", group[0].UsedPct)
	}
	if empty, _ := ForUsers(db, nil, []uint{1}, flatCost, now); empty[0].UsedPct != 0 || !empty[0].Known {
		t.Errorf("an empty group holds nothing, got %+v", empty[0])
	}
}

func TestRulesFor(t *testing.T) {
	db := newDB(t)
	for _, team := range []database.Team{
		{ID: 1, Name: "shared", WeeklySharePct: 30},
		{ID: 2, Name: "split", WeeklySharePct: 20, WeeklyShareSplit: true},
		{ID: 3, Name: "no-limit"},
	} {
		seed(t, db, &team)
	}
	for _, u := range []database.User{
		{ID: 1, Name: "a", APIToken: "t1", WeeklySharePct: 50},
		{ID: 2, Name: "b", APIToken: "t2"},
		{ID: 3, Name: "c", APIToken: "t3"},
		{ID: 4, Name: "d", APIToken: "t4"},
	} {
		seed(t, db, &u)
	}
	for _, m := range []database.UserTeam{{UserID: 1, TeamID: 1}, {UserID: 2, TeamID: 1}, {UserID: 1, TeamID: 2}, {UserID: 2, TeamID: 2}, {UserID: 3, TeamID: 2}, {UserID: 1, TeamID: 3}} {
		seed(t, db, &m)
	}
	load := func(id uint) []Rule {
		t.Helper()
		var u database.User
		if err := db.First(&u, id).Error; err != nil {
			t.Fatal(err)
		}
		rules, err := RulesFor(db, &u)
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}

	// User 1 has their own cap and sits in all three teams: three rules, the
	// team without a share adds none.
	rules := load(1)
	if len(rules) != 3 {
		t.Fatalf("user 1: got %d rules, want 3: %+v", len(rules), rules)
	}
	if r := rules[0]; r.TeamID != 0 || r.LimitPct != 50 || len(r.Group) != 1 || r.Group[0] != 1 {
		t.Errorf("own rule: %+v", r)
	}
	if r := rules[1]; r.TeamID != 1 || r.LimitPct != 30 || r.Split || len(r.Group) != 2 {
		t.Errorf("shared team rule: want 30%% for the 2 members together, got %+v", r)
	}
	// Split between 3 members: 20 / 3 each, counting the user's usage alone.
	if r := rules[2]; r.TeamID != 2 || !r.Split || math.Abs(r.LimitPct-20.0/3) > 1e-9 || r.Members != 3 || len(r.Group) != 1 || r.Group[0] != 1 {
		t.Errorf("split team rule: want 6.67%% on the user alone, got %+v", r)
	}
	if rules := load(3); len(rules) != 1 || rules[0].TeamID != 2 || math.Abs(rules[0].LimitPct-20.0/3) > 1e-9 {
		t.Errorf("user 3 only inherits the split team: %+v", rules)
	}
	if rules := load(4); len(rules) != 0 {
		t.Errorf("user 4 has no limit anywhere: %+v", rules)
	}

	// The split follows the head count.
	seed(t, db, &database.UserTeam{UserID: 4, TeamID: 2})
	if rules := load(3); math.Abs(rules[0].LimitPct-5) > 1e-9 {
		t.Errorf("with 4 members each gets 5%%, got %v", rules[0].LimitPct)
	}
	if err := db.Where("team_id = ?", 2).Delete(&database.UserTeam{}).Error; err != nil {
		t.Fatal(err)
	}
	seed(t, db, &database.UserTeam{UserID: 3, TeamID: 2})
	if rules := load(3); rules[0].LimitPct != 20 {
		t.Errorf("alone in a split team: the whole 20%%, got %v", rules[0].LimitPct)
	}
}

func TestRuleDescribe(t *testing.T) {
	for _, tc := range []struct {
		rule Rule
		want string
	}{
		{Rule{LimitPct: 20}, "your limit of 20%"},
		{Rule{TeamID: 1, TeamName: "Meowcorp", TeamPct: 20, Split: true, Members: 3, LimitPct: 20.0 / 3}, `team "Meowcorp" allows you 6.7% each: its 20% split equally between 3 members`},
		{Rule{TeamID: 1, TeamName: "Meowcorp", TeamPct: 30, Members: 4, LimitPct: 30}, `team "Meowcorp" limit of 30% shared by its 4 members`},
	} {
		if got := tc.rule.Describe(); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestConsumptionGroupsUsersByTeam(t *testing.T) {
	db := newDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	resets := now.Add(3 * 24 * time.Hour)
	windowStart := resets.Add(-week)

	seed(t, db, account(1), account(2), account(3),
		&database.AccountQuota{AccountID: 1, SevenDayPct: 50, SevenDayResets: resets.Format(time.RFC3339)},
		// Account 2: the reading belongs to a window that already ended.
		&database.AccountQuota{AccountID: 2, SevenDayPct: 90, SevenDayResets: now.Add(-time.Hour).Format(time.RFC3339)},
		// Account 3: polled, nobody used it through the proxy.
		&database.AccountQuota{AccountID: 3, SevenDayPct: 10, SevenDayResets: resets.Format(time.RFC3339)},
		&database.Team{ID: 1, Name: "Crew"}, &database.Team{ID: 2, Name: "Ops"},
		&database.User{ID: 1, Name: "ann", APIToken: "t1"}, &database.User{ID: 2, Name: "bob", APIToken: "t2"},
		&database.User{ID: 3, Name: "cat", APIToken: "t3"}, &database.User{ID: 4, Name: "dan", APIToken: "t4"},
		&database.UserTeam{UserID: 1, TeamID: 1}, &database.UserTeam{UserID: 2, TeamID: 1},
		&database.UserTeam{UserID: 2, TeamID: 2}, // bob is in two teams
		&database.UserTeam{UserID: 3, TeamID: 2},
		// user 4 has no team

		// Account 1, in the window: costs ann 100, bob 300, cat 100, dan 500 (of 1000).
		usage(1, 1, "claude-sonnet-5-5", 100, now.Add(-time.Hour)),
		usage(2, 1, "claude-sonnet-5-5", 300, now.Add(-time.Hour)),
		usage(3, 1, "claude-sonnet-5-5", 100, now.Add(-time.Hour)),
		usage(4, 1, "claude-sonnet-5-5", 500, now.Add(-time.Hour)),
		usage(1, 1, "claude-sonnet-5-5", 99999, windowStart.Add(-time.Minute)), // before the window
		usage(1, 2, "claude-sonnet-5-5", 700, now.Add(-time.Hour)),             // other account
	)
	got, err := Consumption(db, []uint{1, 2, 3}, flatCost, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d accounts, want 3", len(got))
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

	a := got[0]
	if !a.Known || a.WeeklyPct != 50 || a.ResetsAt == nil || !a.ResetsAt.Equal(resets) {
		t.Fatalf("account 1: %+v", a)
	}
	// 50 points split by cost: ann 5, bob 15, cat 5, dan 25.
	if len(a.Teams) != 2 {
		t.Fatalf("account 1 teams: %+v", a.Teams)
	}
	crew, ops := a.Teams[0], a.Teams[1] // biggest first: Crew 20, Ops 20 -> ties break by id
	if crew.TeamID != 1 || !near(crew.UsedPct, 20) || len(crew.Members) != 2 || crew.Members[0].Name != "bob" || !near(crew.Members[0].UsedPct, 15) || crew.Members[1].Name != "ann" {
		t.Errorf("Crew: want bob 15 then ann 5 = 20, got %+v", crew)
	}
	if ops.TeamID != 2 || !near(ops.UsedPct, 20) || len(ops.Members) != 2 || ops.Members[0].Name != "bob" || ops.Members[1].Name != "cat" {
		t.Errorf("Ops: bob counts in both teams: want bob 15 + cat 5 = 20, got %+v", ops)
	}
	if len(a.NoTeam) != 1 || a.NoTeam[0].Name != "dan" || !near(a.NoTeam[0].UsedPct, 25) {
		t.Errorf("users without a team: want dan 25, got %+v", a.NoTeam)
	}

	if b := got[1]; b.Known || len(b.Teams) != 0 || len(b.NoTeam) != 0 {
		t.Errorf("account 2 has no reading for the current window: %+v", b)
	}
	if c := got[2]; !c.Known || len(c.Teams) != 0 || len(c.NoTeam) != 0 {
		t.Errorf("account 3 is known but unused through the proxy: %+v", c)
	}
	if none, err := Consumption(db, nil, flatCost, now); err != nil || len(none) != 0 {
		t.Errorf("no accounts: %v %v", none, err)
	}
}
