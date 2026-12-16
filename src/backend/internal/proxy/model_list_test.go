package proxy

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"claude-proxy/internal/database"
)

func TestFilterModelListUsesAccountsInUsersPools(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "models.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []database.ClaudeAccount{
		{ID: 1, Name: "eligible", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "hash-1", Status: "active", MythosModels: "claude-mythos-5-2"},
		{ID: 2, Name: "other-pool", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "hash-2", Status: "active", MythosModels: "claude-mythos-5-1"},
		{ID: 3, Name: "legacy", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "hash-3", Status: "active"},
	} {
		if err := db.Create(&account).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec("UPDATE claude_accounts SET mythos_models = NULL WHERE id = 3").Error; err != nil {
		t.Fatal(err)
	}
	for _, link := range []database.AccountPool{{AccountID: 1, PoolID: 1}, {AccountID: 2, PoolID: 2}, {AccountID: 3, PoolID: 1}} {
		if err := db.Create(&link).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{db: db}
	input := `{"type":"list","data":[{"id":"claude-mythos-5-1"},{"id":"claude-mythos-5-2"},{"id":"claude-opus-5-5"}],"has_more":false}`
	output, err := h.filterModelList(strings.NewReader(input), []uint{1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Data) != 2 || result.Data[0].ID != "claude-mythos-5-2" || result.Data[1].ID != "claude-opus-5-5" {
		t.Fatalf("unexpected model list: %s", output)
	}
}

func TestFilterModelListAddsAssignedMythosMissingUpstream(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "models.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	account := database.ClaudeAccount{Name: "assigned", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "assigned-hash", Status: "active", MythosModels: "claude-mythos-5-2"}
	if err := db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.AccountPool{AccountID: account.ID, PoolID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	h := &Handler{db: db}
	output, err := h.filterModelList(strings.NewReader(`{"type":"list","data":[{"id":"claude-opus-5-5"}],"has_more":false}`), []uint{1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Data) != 2 || result.Data[1].ID != "claude-mythos-5-2" {
		t.Fatalf("unexpected model list: %s", output)
	}
}

func modelListIDs(t *testing.T, output []byte) []string {
	t.Helper()
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(result.Data))
	for _, m := range result.Data {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestFilterModelListAppliesAllowlists(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "models.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	// Pool 1 only allows Opus and holds the Mythos account; pool 2 allows Sonnet
	// and Mythos but has no account assigned to Mythos; pool 3 is unrestricted.
	for _, pool := range []database.Pool{
		{ID: 1, Name: "opus-only", AllowedModels: "claude-opus-5-5"},
		{ID: 2, Name: "sonnet", AllowedModels: " Claude-Sonnet-5-5 , claude-mythos-5-2"},
		{ID: 3, Name: "open"},
	} {
		if err := db.Create(&pool).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []database.ClaudeAccount{
		{ID: 1, Name: "mythos", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "hash-1", Status: "active", MythosModels: "claude-mythos-5-2"},
		{ID: 2, Name: "plain", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "hash-2", Status: "active"},
	} {
		if err := db.Create(&account).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []database.AccountPool{{AccountID: 1, PoolID: 1}, {AccountID: 2, PoolID: 2}, {AccountID: 2, PoolID: 3}} {
		if err := db.Create(&link).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{db: db}
	const input = `{"type":"list","data":[{"id":"claude-mythos-5-2"},{"id":"claude-opus-5-5"},{"id":"claude-sonnet-5-5"},{"id":"claude-haiku-5-5"}],"first_id":"claude-mythos-5-2","last_id":"claude-haiku-5-5","has_more":false}`

	for _, tc := range []struct {
		name        string
		pools       []uint
		userAllowed string
		want        string
		userBlocked string
		teamAllowed string
		teamBlocked string
	}{
		{"pool allowlist", []uint{1}, "", "claude-opus-5-5", "", "", ""},
		{"union of pools, mythos needs an assigned account in an allowing pool", []uint{1, 2}, "", "claude-opus-5-5,claude-sonnet-5-5", "", "", ""},
		{"unrestricted pool", []uint{3}, "", "claude-opus-5-5,claude-sonnet-5-5,claude-haiku-5-5", "", "", ""},
		{"user allowlist", []uint{3}, "claude-haiku-5-5, CLAUDE-OPUS-5-5", "claude-opus-5-5,claude-haiku-5-5", "", "", ""},
		{"user and pool allowlists intersect", []uint{1, 2}, "claude-sonnet-5-5,claude-haiku-5-5", "claude-sonnet-5-5", "", "", ""},
		{"nothing allowed", []uint{1}, "claude-haiku-5-5", "", "", "", ""},
		{"user blocklist", []uint{3}, "", "claude-sonnet-5-5,claude-haiku-5-5", "claude-opus-*", "", ""},
		{"team blocklist", []uint{3}, "", "claude-opus-5-5", "", "", "*sonnet*, claude-haiku-5-5"},
		{"team allowlist and user blocklist combine", []uint{3}, "", "claude-sonnet-5-5", "claude-opus-5-5", "claude-opus-5-5,claude-sonnet-5-5", ""},
		{"blocklist wins over allowlist", []uint{3}, "claude-opus-5-5", "", "", "", "claude-opus-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := h.filterModelList(strings.NewReader(input), tc.pools, nil, newModelRule(tc.userAllowed, tc.userBlocked), newModelRule(tc.teamAllowed, tc.teamBlocked))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(modelListIDs(t, output), ","); got != tc.want {
				t.Fatalf("got %q, want %q (%s)", got, tc.want, output)
			}
		})
	}

	// An empty result must not keep pointing at filtered-out models.
	output, err := h.filterModelList(strings.NewReader(input), []uint{1}, nil, newModelRule("claude-haiku-5-5", ""))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), `"first_id":null`) || !strings.Contains(string(output), `"last_id":null`) {
		t.Fatalf("stale pagination ids: %s", output)
	}
}

func TestFilterModelListHidesAssignedMythosOutsideUserAllowlist(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "models.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	account := database.ClaudeAccount{Name: "assigned", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "assigned-hash", Status: "active", MythosModels: "claude-mythos-5-2"}
	if err := db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.AccountPool{AccountID: account.ID, PoolID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	h := &Handler{db: db}
	// Upstream omits Mythos: the synthetic entry must respect the allowlist too.
	output, err := h.filterModelList(strings.NewReader(`{"type":"list","data":[{"id":"claude-opus-5-5"}],"has_more":false}`), []uint{1}, nil, newModelRule("claude-opus-5-5", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(modelListIDs(t, output), ","); got != "claude-opus-5-5" {
		t.Fatalf("got %q: %s", got, output)
	}
}

func TestFilterModelListTeamBlocksAssignedMythos(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "models.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	account := database.ClaudeAccount{Name: "assigned", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "assigned-hash", Status: "active", MythosModels: "claude-mythos-5-1,claude-mythos-5-2"}
	if err := db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.AccountPool{AccountID: account.ID, PoolID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	h := &Handler{db: db}
	const input = `{"type":"list","data":[{"id":"claude-mythos-5-2"},{"id":"claude-fable-5-2"},{"id":"claude-opus-5-5"}],"has_more":false}`
	// Upstream lists Mythos 5.2 and omits 5.1: neither may come back, listed or synthesized.
	output, err := h.filterModelList(strings.NewReader(input), []uint{1}, nil, modelRule{}, newModelRule("", "claude-mythos-*,claude-fable-*"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(modelListIDs(t, output), ","); got != "claude-opus-5-5" {
		t.Fatalf("got %q: %s", got, output)
	}
}
