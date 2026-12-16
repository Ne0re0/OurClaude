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
