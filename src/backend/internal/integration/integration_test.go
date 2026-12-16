package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"claude-proxy/internal/config"
	"claude-proxy/internal/crypto"
	"claude-proxy/internal/database"
	"claude-proxy/internal/server"

	"golang.org/x/crypto/bcrypt"
)

// setupServer creates an in-memory test server with SQLite :memory: DB.
func setupServer(t *testing.T) (*httptest.Server, *config.Config) {
	t.Helper()
	return setupServerWithDB(t, ":memory:")
}

// setupServerWithDB is for tests with concurrent requests: each pooled connection
// to ":memory:" opens its own empty database, so those need a file.
func setupServerWithDB(t *testing.T, dbPath string) (*httptest.Server, *config.Config) {
	t.Helper()
	return setupServerWithUpstream(t, dbPath, "http://localhost:9999")
}

// setupServerWithUpstream also points the proxy at a fake Anthropic API.
func setupServerWithUpstream(t *testing.T, dbPath, anthropicURL string) (*httptest.Server, *config.Config) {
	t.Helper()

	cfg := &config.Config{
		WebPort:       "0",
		JWTSecret:     "test-secret-1234567890",
		JWTExpiry:     1 * time.Hour,
		DBType:        "sqlite",
		DBPath:        dbPath,
		AnthropicURL:  anthropicURL,
		EncryptionKey: "test-enc-key-12345",
	}

	db, err := database.New(cfg.DBType, cfg.DBPath, "")
	if err != nil {
		t.Fatalf("failed to create db: %v", err)
	}

	// Seed admin
	hash, _ := bcrypt.GenerateFromPassword([]byte("testpass123"), bcrypt.MinCost)
	db.Create(&database.Admin{
		Username:     "admin",
		PasswordHash: string(hash),
		Role:         "super_admin",
	})

	srv := server.New(cfg, db, nil)
	ts := httptest.NewServer(srv.SetupAdminRouter())
	t.Cleanup(ts.Close)

	return ts, cfg
}

func postJSON(t *testing.T, ts *httptest.Server, path string, body interface{}, cookies []*http.Cookie) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", path, err)
	}
	return resp
}

func getJSON(t *testing.T, ts *httptest.Server, path string, cookies []*http.Cookie) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s failed: %v", path, err)
	}
	return resp
}

func login(t *testing.T, ts *httptest.Server) []*http.Cookie {
	t.Helper()
	resp := postJSON(t, ts, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "testpass123",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %d", resp.StatusCode)
	}
	return resp.Cookies()
}

// --- Tests ---

func TestHealthCheck(t *testing.T) {
	ts, _ := setupServer(t)
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

func TestLogin_Success(t *testing.T) {
	ts, _ := setupServer(t)
	resp := postJSON(t, ts, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "testpass123",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	hasCookie := false
	for _, c := range resp.Cookies() {
		if c.Name == "claude_proxy_session" {
			hasCookie = true
		}
	}
	if !hasCookie {
		t.Error("expected session cookie")
	}
}

func TestLogin_WrongPassword(t *testing.T) {
	ts, _ := setupServer(t)
	resp := postJSON(t, ts, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "wrong",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", resp.StatusCode)
	}
}

func TestMe_Authenticated(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)
	resp := getJSON(t, ts, "/api/auth/me", cookies)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

func TestMe_Unauthenticated(t *testing.T) {
	ts, _ := setupServer(t)
	resp := getJSON(t, ts, "/api/auth/me", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", resp.StatusCode)
	}
}

func TestRenewedSessionIsRevokedOnLogout(t *testing.T) {
	ts, _ := setupServer(t)
	loginCookies := login(t, ts)
	me := getJSON(t, ts, "/api/auth/me", loginCookies)
	if me.StatusCode != http.StatusOK {
		t.Fatalf("me = %d", me.StatusCode)
	}
	renewed := me.Cookies()
	if len(renewed) == 0 || renewed[0].MaxAge != 3600 {
		t.Fatalf("renewal cookie = %#v", renewed)
	}
	logout := postJSON(t, ts, "/api/auth/logout", nil, renewed)
	if logout.StatusCode != http.StatusOK {
		t.Fatalf("logout = %d", logout.StatusCode)
	}
	if got := getJSON(t, ts, "/api/auth/me", renewed).StatusCode; got != http.StatusUnauthorized {
		t.Fatalf("renewed token after logout = %d", got)
	}
	if got := getJSON(t, ts, "/api/auth/me", loginCookies).StatusCode; got != http.StatusUnauthorized {
		t.Fatalf("original token after logout = %d", got)
	}
}

func TestUserCRUD(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	// Create pool first
	poolResp := postJSON(t, ts, "/api/admin/pools", map[string]string{
		"name": "Test Pool",
	}, cookies)
	if poolResp.StatusCode != http.StatusCreated {
		t.Fatalf("create pool: expected 201, got %d", poolResp.StatusCode)
	}

	// Create user
	resp := postJSON(t, ts, "/api/admin/users", map[string]interface{}{
		"name":  "Alice",
		"email": "alice@example.com",
	}, cookies)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create user: expected 201, got %d", resp.StatusCode)
	}

	var user struct {
		ID       int    `json:"id"`
		APIToken string `json:"api_token"`
	}
	json.NewDecoder(resp.Body).Decode(&user)

	if !strings.HasPrefix(user.APIToken, "sk-proxy-") {
		t.Errorf("expected sk-proxy- prefix, got %s", user.APIToken)
	}

	// List users
	listResp := getJSON(t, ts, "/api/admin/users", cookies)
	if listResp.StatusCode != http.StatusOK {
		t.Errorf("list users: expected 200, got %d", listResp.StatusCode)
	}

	// A second user gets a distinct API token.
	dup := postJSON(t, ts, "/api/admin/users", map[string]interface{}{
		"name": "Alice2",
	}, cookies)
	if dup.StatusCode != http.StatusCreated {
		t.Fatalf("second user: expected 201, got %d", dup.StatusCode)
	}
	var second struct {
		APIToken string `json:"api_token"`
	}
	json.NewDecoder(dup.Body).Decode(&second)
	if second.APIToken == user.APIToken {
		t.Error("second user received the first user's token")
	}
}

func TestPoolCRUD(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	resp := postJSON(t, ts, "/api/admin/pools", map[string]string{
		"name":        "Main Pool",
		"description": "Primary account pool",
	}, cookies)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create pool: expected 201, got %d", resp.StatusCode)
	}

	listResp := getJSON(t, ts, "/api/admin/pools", cookies)
	if listResp.StatusCode != http.StatusOK {
		t.Errorf("list pools: expected 200, got %d", listResp.StatusCode)
	}
}

func TestInviteFlow(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	// Create invite
	createResp := postJSON(t, ts, "/api/admin/invites", map[string]interface{}{
		"label":            "Test invite",
		"expires_in_hours": 24,
	}, cookies)
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create invite: expected 201, got %d", createResp.StatusCode)
	}

	var invite struct {
		Token string `json:"token"`
	}
	json.NewDecoder(createResp.Body).Decode(&invite)

	if invite.Token == "" {
		t.Fatal("expected non-empty token")
	}

	// Use invite
	useResp := postJSON(t, ts, "/api/invite/use", map[string]string{
		"token": invite.Token,
		"name":  "Bob",
	}, nil) // no auth cookies - public endpoint
	if useResp.StatusCode != http.StatusCreated {
		t.Fatalf("use invite: expected 201, got %d", useResp.StatusCode)
	}

	var result struct {
		APIToken string `json:"api_token"`
		Name     string `json:"name"`
	}
	json.NewDecoder(useResp.Body).Decode(&result)

	if !strings.HasPrefix(result.APIToken, "sk-proxy-") {
		t.Errorf("expected sk-proxy- prefix, got %s", result.APIToken)
	}
	if result.Name != "Bob" {
		t.Errorf("expected Bob, got %s", result.Name)
	}

	// Reuse should fail
	reuse := postJSON(t, ts, "/api/invite/use", map[string]string{
		"token": invite.Token,
		"name":  "Bob2",
		"email": "bob2@example.com",
	}, nil)
	if reuse.StatusCode != http.StatusGone {
		t.Errorf("reuse invite: expected 410, got %d", reuse.StatusCode)
	}
}

func TestMultiUseInvite(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	createResp := postJSON(t, ts, "/api/admin/invites", map[string]interface{}{
		"label":            "Team invite",
		"expires_in_hours": 24,
		"multi_use":        true,
	}, cookies)
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create invite: expected 201, got %d", createResp.StatusCode)
	}
	var invite struct {
		Token string `json:"token"`
	}
	json.NewDecoder(createResp.Body).Decode(&invite)

	tokens := map[string]bool{}
	for _, name := range []string{"Alice", "Bob"} {
		resp := postJSON(t, ts, "/api/invite/use", map[string]string{"token": invite.Token, "name": name}, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("use invite as %s: expected 201, got %d", name, resp.StatusCode)
		}
		var result struct {
			APIToken string `json:"api_token"`
		}
		json.NewDecoder(resp.Body).Decode(&result)
		tokens[result.APIToken] = true
	}
	if len(tokens) != 2 {
		t.Errorf("expected 2 distinct API tokens, got %d", len(tokens))
	}

	listResp := getJSON(t, ts, "/api/admin/invites", cookies)
	var invites []struct {
		MultiUse bool    `json:"multi_use"`
		UseCount int     `json:"use_count"`
		UsedAt   *string `json:"used_at"`
	}
	json.NewDecoder(listResp.Body).Decode(&invites)
	if len(invites) != 1 {
		t.Fatalf("expected 1 invite, got %d", len(invites))
	}
	if !invites[0].MultiUse || invites[0].UseCount != 2 || invites[0].UsedAt != nil {
		t.Errorf("expected active multi-use invite with use_count=2, got %+v", invites[0])
	}
}

func TestInviteUseLeadsToAutoSetup(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	createResp := postJSON(t, ts, "/api/admin/invites", map[string]interface{}{"expires_in_hours": 24}, cookies)
	var invite struct {
		Token string `json:"token"`
	}
	json.NewDecoder(createResp.Body).Decode(&invite)

	useResp := postJSON(t, ts, "/api/invite/use", map[string]string{"token": invite.Token, "name": "Carol"}, nil)
	if useResp.StatusCode != http.StatusCreated {
		t.Fatalf("use invite: expected 201, got %d", useResp.StatusCode)
	}
	var result struct {
		APIToken string `json:"api_token"`
		SetupURL string `json:"setup_url"`
	}
	json.NewDecoder(useResp.Body).Decode(&result)
	setupToken, ok := strings.CutPrefix(result.SetupURL, "/setup/")
	if !ok || setupToken == "" {
		t.Fatalf("expected setup_url like /setup/<token>, got %q", result.SetupURL)
	}

	setupResp := getJSON(t, ts, "/api/setup/"+setupToken, nil)
	if setupResp.StatusCode != http.StatusOK {
		t.Fatalf("setup page data: expected 200, got %d", setupResp.StatusCode)
	}
	var setup struct {
		Name     string `json:"name"`
		APIToken string `json:"api_token"`
	}
	json.NewDecoder(setupResp.Body).Decode(&setup)
	if setup.Name != "Carol" || setup.APIToken != result.APIToken {
		t.Errorf("setup page returned %+v, want Carol with the invite's API token", setup)
	}

	scriptResp := getJSON(t, ts, "/api/install/"+setupToken, nil)
	script, _ := io.ReadAll(scriptResp.Body)
	if scriptResp.StatusCode != http.StatusOK || !strings.Contains(string(script), result.APIToken) {
		t.Errorf("install script: expected 200 embedding the API token, got %d", scriptResp.StatusCode)
	}
}

func TestUserSelfService(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	// Create a user
	createResp := postJSON(t, ts, "/api/admin/users", map[string]interface{}{
		"name":  "Carol",
		"email": "carol@example.com",
	}, cookies)
	var user struct {
		APIToken string `json:"api_token"`
	}
	json.NewDecoder(createResp.Body).Decode(&user)

	// Hit /api/user/me with user token
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/user/me", nil)
	req.Header.Set("Authorization", "Bearer "+user.APIToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("self /me: expected 200, got %d", resp.StatusCode)
	}
}

func TestWebhookCRUD(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	resp := postJSON(t, ts, "/api/admin/webhooks", map[string]string{
		"url":    "https://example.com/hook",
		"events": "account.exhausted,account.error",
		"secret": "mysecret",
	}, cookies)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create webhook: expected 201, got %d", resp.StatusCode)
	}

	listResp := getJSON(t, ts, "/api/admin/webhooks", cookies)
	if listResp.StatusCode != http.StatusOK {
		t.Errorf("list webhooks: expected 200, got %d", listResp.StatusCode)
	}
}

func TestTokenExpiry(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	// Create user with already-expired token
	past := time.Now().Add(-1 * time.Hour)
	createResp := postJSON(t, ts, "/api/admin/users", map[string]interface{}{
		"name":             "Dave",
		"email":            "dave@example.com",
		"token_expires_at": past.Format(time.RFC3339),
	}, cookies)
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create user: %d", createResp.StatusCode)
	}
	var user struct {
		APIToken string `json:"api_token"`
	}
	json.NewDecoder(createResp.Body).Decode(&user)

	// Self-service should still work (expiry only enforced on proxy)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/user/me", nil)
	req.Header.Set("Authorization", "Bearer "+user.APIToken)
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("self /me with expired token: expected 200 (expiry only on proxy), got %d", resp.StatusCode)
	}
}

func TestAuditLog(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	// Trigger an auditable action
	postJSON(t, ts, "/api/admin/users", map[string]interface{}{
		"name":  "Eve",
		"email": "eve@example.com",
	}, cookies)

	// Check audit log
	resp := getJSON(t, ts, "/api/admin/audit", cookies)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit log: expected 200, got %d", resp.StatusCode)
	}

	var result struct {
		Total int `json:"total"`
	}
	json.NewDecoder(resp.Body).Decode(&result)
	if result.Total < 1 {
		t.Errorf("expected at least 1 audit entry, got %d", result.Total)
	}
}

func TestStatsExportCSV(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	resp := getJSON(t, ts, "/api/admin/stats/export", cookies)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export CSV: expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("expected text/csv, got %s", ct)
	}
}

func TestPoolAddAccounts(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	decode := func(resp *http.Response, v interface{}) {
		t.Helper()
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}
	type idOnly struct {
		ID uint `json:"id"`
	}

	var poolA, poolB idOnly
	decode(postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "A"}, cookies), &poolA)
	decode(postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "B"}, cookies), &poolB)

	creds := `{"claudeAiOauth":{"accessToken":"at-test","refreshToken":"rt-test","expiresAt":4102444800000}}`
	resp := postJSON(t, ts, "/api/admin/accounts", map[string]interface{}{
		"name":             "acc1",
		"credentials_json": creds,
		"pool_ids":         []uint{poolA.ID, poolB.ID},
	}, cookies)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create account: expected 201, got %d", resp.StatusCode)
	}
	var acc idOnly
	decode(resp, &acc)

	// Remove the account from pool A only.
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/admin/accounts/"+itoa(acc.ID)+"/pool?pool_id="+itoa(poolA.ID), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	delResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("unlink: expected 204, got %d", delResp.StatusCode)
	}

	// Add it back to pool A.
	type addResult struct {
		Added int64 `json:"added"`
		Pool  struct {
			Accounts []idOnly `json:"accounts"`
		} `json:"pool"`
	}
	resp = postJSON(t, ts, "/api/admin/pools/"+itoa(poolA.ID)+"/accounts", map[string]interface{}{"account_ids": []uint{acc.ID}}, cookies)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add accounts: expected 200, got %d", resp.StatusCode)
	}
	var res addResult
	decode(resp, &res)
	if res.Added != 1 || len(res.Pool.Accounts) != 1 || res.Pool.Accounts[0].ID != acc.ID {
		t.Fatalf("add accounts: unexpected result %+v", res)
	}

	// The account must be in both pools again (pool B link untouched).
	var got struct {
		Pools []idOnly `json:"pools"`
	}
	decode(getJSON(t, ts, "/api/admin/accounts/"+itoa(acc.ID), cookies), &got)
	if len(got.Pools) != 2 {
		t.Fatalf("expected account in 2 pools, got %+v", got.Pools)
	}

	// Adding again is a no-op, not an error.
	resp = postJSON(t, ts, "/api/admin/pools/"+itoa(poolA.ID)+"/accounts", map[string]interface{}{"account_ids": []uint{acc.ID}}, cookies)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-add: expected 200, got %d", resp.StatusCode)
	}
	decode(resp, &res)
	if res.Added != 0 || len(res.Pool.Accounts) != 1 {
		t.Fatalf("re-add: unexpected result %+v", res)
	}

	// Bad input.
	if r := postJSON(t, ts, "/api/admin/pools/"+itoa(poolA.ID)+"/accounts", map[string]interface{}{"account_ids": []uint{}}, cookies); r.StatusCode != http.StatusBadRequest {
		t.Errorf("empty ids: expected 400, got %d", r.StatusCode)
	}
	if r := postJSON(t, ts, "/api/admin/pools/"+itoa(poolA.ID)+"/accounts", map[string]interface{}{"account_ids": []uint{99999}}, cookies); r.StatusCode != http.StatusNotFound {
		t.Errorf("unknown account: expected 404, got %d", r.StatusCode)
	}
	if r := postJSON(t, ts, "/api/admin/pools/99999/accounts", map[string]interface{}{"account_ids": []uint{acc.ID}}, cookies); r.StatusCode != http.StatusNotFound {
		t.Errorf("unknown pool: expected 404, got %d", r.StatusCode)
	}
}

func itoa(n uint) string { return strconv.FormatUint(uint64(n), 10) }

func doJSON(t *testing.T, ts *httptest.Server, method, path string, body interface{}, cookies []*http.Cookie) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, ts.URL+path, reader)
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, path, err)
	}
	return resp
}

type teamJSON struct {
	ID            uint   `json:"id"`
	AllowedModels string `json:"allowed_models"`
	BlockedModels string `json:"blocked_models"`
	MemberCount   int    `json:"member_count"`
}

type userJSON struct {
	ID            uint   `json:"id"`
	APIToken      string `json:"api_token"`
	BlockedModels string `json:"blocked_models"`
	Teams         []struct {
		ID   uint   `json:"id"`
		Name string `json:"name"`
	} `json:"teams"`
}

func (u userJSON) teamIDs() string {
	ids := make([]string, 0, len(u.Teams))
	for _, tm := range u.Teams {
		ids = append(ids, itoa(tm.ID))
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func decode[T any](t *testing.T, resp *http.Response, want int) T {
	t.Helper()
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: expected %d, got %d: %s", resp.Request.Method, resp.Request.URL.Path, want, resp.StatusCode, body)
	}
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return v
}

func TestTeamMembership(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	team := decode[teamJSON](t, postJSON(t, ts, "/api/admin/teams", map[string]string{"name": "Interns"}, cookies), http.StatusCreated)
	other := decode[teamJSON](t, postJSON(t, ts, "/api/admin/teams", map[string]string{"name": "Staff"}, cookies), http.StatusCreated)
	var users []userJSON
	for _, name := range []string{"a", "b", "c"} {
		users = append(users, decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]string{"name": name}, cookies), http.StatusCreated))
	}
	teamPath := "/api/admin/teams/" + itoa(team.ID)
	otherPath := "/api/admin/teams/" + itoa(other.ID)
	getUser := func(u userJSON) userJSON {
		t.Helper()
		return decode[userJSON](t, getJSON(t, ts, "/api/admin/users/"+itoa(u.ID), cookies), http.StatusOK)
	}
	both := itoa(team.ID) + "," + itoa(other.ID)

	// Bulk add; a user already in another team keeps it and now has both.
	decode[teamJSON](t, postJSON(t, ts, otherPath+"/members", map[string][]uint{"user_ids": {users[1].ID}}, cookies), http.StatusOK)
	got := decode[teamJSON](t, postJSON(t, ts, teamPath+"/members", map[string][]uint{"user_ids": {users[0].ID, users[1].ID}}, cookies), http.StatusOK)
	if got.MemberCount != 2 {
		t.Fatalf("member_count after add: got %d, want 2", got.MemberCount)
	}
	if ids := getUser(users[1]).teamIDs(); ids != both {
		t.Fatalf("user b teams: got %q, want %q", ids, both)
	}
	// Adding someone twice is harmless.
	if got = decode[teamJSON](t, postJSON(t, ts, teamPath+"/members", map[string][]uint{"user_ids": {users[0].ID, users[0].ID}}, cookies), http.StatusOK); got.MemberCount != 2 {
		t.Fatalf("member_count after re-adding a member: got %d, want 2", got.MemberCount)
	}
	teams := decode[[]teamJSON](t, getJSON(t, ts, "/api/admin/teams", cookies), http.StatusOK)
	for _, tm := range teams {
		if want := map[uint]int{team.ID: 2, other.ID: 1}[tm.ID]; tm.MemberCount != want {
			t.Errorf("team %d member_count: got %d, want %d", tm.ID, tm.MemberCount, want)
		}
	}
	// The user list carries each user's teams (what the Users page shows).
	for _, u := range decode[[]userJSON](t, getJSON(t, ts, "/api/admin/users", cookies), http.StatusOK) {
		want := map[uint]string{users[0].ID: itoa(team.ID), users[1].ID: both, users[2].ID: ""}[u.ID]
		if u.teamIDs() != want {
			t.Errorf("user %d teams in list: got %q, want %q", u.ID, u.teamIDs(), want)
		}
	}

	// Bad input changes nothing.
	if resp := postJSON(t, ts, teamPath+"/members", map[string][]uint{"user_ids": {users[2].ID, 9999}}, cookies); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown user: expected 400, got %d", resp.StatusCode)
	}
	if resp := postJSON(t, ts, teamPath+"/members", map[string][]uint{"user_ids": {}}, cookies); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("empty user_ids: expected 400, got %d", resp.StatusCode)
	}
	if resp := postJSON(t, ts, "/api/admin/teams/9999/members", map[string][]uint{"user_ids": {users[2].ID}}, cookies); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown team: expected 404, got %d", resp.StatusCode)
	}
	if ids := getUser(users[2]).teamIDs(); ids != "" {
		t.Errorf("user c must not have joined a team, got %q", ids)
	}

	// Removing from one team leaves the other membership alone.
	got = decode[teamJSON](t, doJSON(t, ts, http.MethodDelete, teamPath+"/members/"+itoa(users[1].ID), nil, cookies), http.StatusOK)
	if got.MemberCount != 1 {
		t.Fatalf("member_count after remove: got %d, want 1", got.MemberCount)
	}
	if ids := getUser(users[1]).teamIDs(); ids != itoa(other.ID) {
		t.Fatalf("user b teams after leaving one: got %q, want %q", ids, itoa(other.ID))
	}
	if resp := doJSON(t, ts, http.MethodDelete, teamPath+"/members/"+itoa(users[1].ID), nil, cookies); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removing a non-member: expected 404, got %d", resp.StatusCode)
	}

	// The user form sends the full team_ids set.
	userPath := "/api/admin/users/" + itoa(users[2].ID)
	if u := decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"team_ids": []uint{team.ID, other.ID}}, cookies), http.StatusOK); u.teamIDs() != both {
		t.Fatalf("team_ids set: got %q, want %q", u.teamIDs(), both)
	}
	if u := decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"name": "c2"}, cookies), http.StatusOK); u.teamIDs() != both {
		t.Fatalf("an update without team_ids must not change the teams, got %q", u.teamIDs())
	}
	if resp := doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"team_ids": []uint{team.ID, 9999}}, cookies); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown team in team_ids: expected 400, got %d", resp.StatusCode)
	}
	if ids := getUser(users[2]).teamIDs(); ids != both {
		t.Errorf("a rejected update must not change the teams, got %q", ids)
	}
	if u := decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"team_ids": []uint{other.ID}}, cookies), http.StatusOK); u.teamIDs() != itoa(other.ID) {
		t.Fatalf("team_ids replace: got %q, want %q", u.teamIDs(), itoa(other.ID))
	}
	if u := decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"team_ids": []uint{}}, cookies), http.StatusOK); u.teamIDs() != "" {
		t.Fatalf("team_ids: [] must clear the teams, got %q", u.teamIDs())
	}
	// Teams can be given at creation too.
	if u := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "d", "team_ids": []uint{team.ID, other.ID}}, cookies), http.StatusCreated); u.teamIDs() != both {
		t.Fatalf("team_ids at creation: got %q, want %q", u.teamIDs(), both)
	}
	if resp := postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "e", "team_ids": []uint{9999}}, cookies); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown team at creation: expected 400, got %d", resp.StatusCode)
	}

	// Deleting a team frees its members instead of failing or deleting them.
	if resp := doJSON(t, ts, http.MethodDelete, otherPath, nil, cookies); resp.StatusCode != http.StatusOK {
		t.Fatalf("delete team: expected 200, got %d", resp.StatusCode)
	}
	if ids := getUser(users[1]).teamIDs(); ids != "" {
		t.Errorf("member of a deleted team should have no team, got %q", ids)
	}
	if ids := getUser(users[0]).teamIDs(); ids != itoa(team.ID) {
		t.Errorf("members of the surviving team must stay, got %q", ids)
	}
}

// proxyStatus sends a request through /proxy as the given user and returns the
// status and error message. No Claude account exists in these tests, so a
// request that passes the model rules ends in 503, never in a 403.
func proxyStatus(t *testing.T, ts *httptest.Server, token, method, path, model string) (int, string) {
	t.Helper()
	var reader io.Reader
	if method == http.MethodPost {
		b, _ := json.Marshal(map[string]interface{}{"model": model, "max_tokens": 1, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
		reader = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, ts.URL+"/proxy"+path, reader)
	req.Header.Set("x-api-key", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestModelBlocklistsOnProxy(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	pool := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "Pool"}, cookies), http.StatusCreated)
	team := decode[teamJSON](t, postJSON(t, ts, "/api/admin/teams", map[string]string{
		"name": "Guests", "blocked_models": " Claude-Mythos-* , claude-fable-*",
	}, cookies), http.StatusCreated)
	if team.BlockedModels != "claude-mythos-*,claude-fable-*" {
		t.Fatalf("blocked_models not normalized: %q", team.BlockedModels)
	}
	member := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{
		"name": "member", "pool_ids": []uint{pool.ID}, "team_ids": []uint{team.ID},
	}, cookies), http.StatusCreated)
	solo := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{
		"name": "solo", "pool_ids": []uint{pool.ID}, "blocked_models": "claude-opus-5-5",
	}, cookies), http.StatusCreated)
	if solo.BlockedModels != "claude-opus-5-5" {
		t.Fatalf("user blocked_models not stored: %q", solo.BlockedModels)
	}

	expect := func(name, token, model string, blocked bool, reason string) {
		t.Helper()
		for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
			code, body := proxyStatus(t, ts, token, http.MethodPost, path, model)
			if blocked && (code != http.StatusForbidden || !strings.Contains(body, reason)) {
				t.Errorf("%s: %s %s should be refused with %q, got %d: %s", name, path, model, reason, code, body)
			}
			if !blocked && code == http.StatusForbidden {
				t.Errorf("%s: %s %s should pass the model rules, got 403: %s", name, path, model, body)
			}
		}
	}

	expect("team blocklist", member.APIToken, "claude-mythos-5-2", true, "not allowed for your team")
	expect("team blocklist wildcard", member.APIToken, "claude-fable-5-1", true, "not allowed for your team")
	expect("team blocklist display suffix", member.APIToken, "claude-mythos-5-2[1m]", true, "not allowed for your team")
	expect("team blocklist case", member.APIToken, "Claude-Mythos-5-2", true, "not allowed for your team")
	expect("team member other model", member.APIToken, "claude-opus-5-5", false, "")
	expect("user blocklist", solo.APIToken, "claude-opus-5-5", true, "not allowed for your account")
	expect("user without team", solo.APIToken, "claude-mythos-5-2", false, "")

	// Lifting the team rule restores access immediately; so does leaving the team.
	teamPath := "/api/admin/teams/" + itoa(team.ID)
	decode[teamJSON](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]string{"blocked_models": ""}, cookies), http.StatusOK)
	expect("blocklist cleared", member.APIToken, "claude-mythos-5-2", false, "")

	decode[teamJSON](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]string{"allowed_models": "claude-haiku-*"}, cookies), http.StatusOK)
	expect("team allowlist", member.APIToken, "claude-opus-5-5", true, "not allowed for your team")
	expect("team allowlist match", member.APIToken, "claude-haiku-5-5", false, "")
	decode[teamJSON](t, doJSON(t, ts, http.MethodDelete, teamPath+"/members/"+itoa(member.ID), nil, cookies), http.StatusOK)
	expect("left the team", member.APIToken, "claude-opus-5-5", false, "")

	// A user in several teams is bound by all of them: the most restrictive wins.
	noOpus := decode[teamJSON](t, postJSON(t, ts, "/api/admin/teams", map[string]string{"name": "No Opus", "blocked_models": "claude-opus-*"}, cookies), http.StatusCreated)
	decode[userJSON](t, doJSON(t, ts, http.MethodPut, "/api/admin/users/"+itoa(member.ID), map[string]interface{}{"team_ids": []uint{team.ID, noOpus.ID}}, cookies), http.StatusOK)
	expect("two teams: second team's blocklist", member.APIToken, "claude-opus-5-5", true, "not allowed for your team")
	expect("two teams: first team's allowlist", member.APIToken, "claude-sonnet-5-5", true, "not allowed for your team")
	expect("two teams: permitted by both", member.APIToken, "claude-haiku-5-5", false, "")
	decode[teamJSON](t, doJSON(t, ts, http.MethodDelete, teamPath+"/members/"+itoa(member.ID), nil, cookies), http.StatusOK)
	expect("one team left: its blocklist still applies", member.APIToken, "claude-opus-5-5", true, "not allowed for your team")
	expect("one team left: the other's allowlist is gone", member.APIToken, "claude-sonnet-5-5", false, "")

	// Renaming a team must not wipe its model rules.
	renamed := decode[teamJSON](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]string{"name": "Guests 2"}, cookies), http.StatusOK)
	if renamed.AllowedModels != "claude-haiku-*" {
		t.Errorf("rename dropped allowed_models: %q", renamed.AllowedModels)
	}
}

func TestDeleteUserThroughAPI(t *testing.T) {
	ts, _ := setupServer(t)
	cookies := login(t, ts)

	pool := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "Pool"}, cookies), http.StatusCreated)
	user := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "gone", "pool_ids": []uint{pool.ID}}, cookies), http.StatusCreated)
	userPath := "/api/admin/users/" + itoa(user.ID)
	if resp := postJSON(t, ts, userPath+"/setup-link", nil, cookies); resp.StatusCode >= 300 {
		t.Fatalf("setup link: %d", resp.StatusCode)
	}

	if resp := doJSON(t, ts, http.MethodDelete, userPath, nil, cookies); resp.StatusCode != http.StatusOK {
		t.Fatalf("delete user: expected 200, got %d", resp.StatusCode)
	}
	if resp := getJSON(t, ts, userPath, cookies); resp.StatusCode != http.StatusNotFound {
		t.Errorf("deleted user still readable: %d", resp.StatusCode)
	}
	if code, _ := proxyStatus(t, ts, user.APIToken, http.MethodGet, "/v1/models", ""); code != http.StatusUnauthorized {
		t.Errorf("deleted user's token still accepted by the proxy: %d", code)
	}
}

func TestWeeklyShareLimit(t *testing.T) {
	// Fake Anthropic API: records which pooled account served each request.
	var mu sync.Mutex
	var served []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		served = append(served, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)
	lastServed := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(served) == 0 {
			return ""
		}
		return served[len(served)-1]
	}
	servedCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(served)
	}

	dbPath := filepath.Join(t.TempDir(), "share.db")
	ts, cfg := setupServerWithUpstream(t, dbPath, upstream.URL)
	cookies := login(t, ts)
	db, err := database.New("sqlite", dbPath, "")
	if err != nil {
		t.Fatal(err)
	}

	pool := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "Pool"}, cookies), http.StatusCreated)
	newUser := func(name string, sharePct int) userJSON {
		t.Helper()
		return decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{
			"name": name, "pool_ids": []uint{pool.ID}, "weekly_share_pct": sharePct,
		}, cookies), http.StatusCreated)
	}
	everywhere := newUser("over-on-both", 20) // past 20% on both accounts
	partly := newUser("over-on-one", 20)      // past 20% on account A only
	unlimited := newUser("no-limit", 0)       // heavy user without a limit

	enc := crypto.NewEncryptor(cfg.EncryptionKey)
	now := time.Now()
	resets := now.Add(72 * time.Hour)
	for i, name := range []string{"A", "B"} {
		id := uint(i + 1)
		token, _ := enc.Encrypt("token-" + name)
		for _, row := range []any{
			&database.ClaudeAccount{ID: id, Name: name, AccessToken: token, RefreshToken: token, RefreshTokenHash: "hash-" + name, ExpiresAt: now.Add(24 * time.Hour), AccountType: "oauth", Status: "active"},
			&database.AccountPool{AccountID: id, PoolID: pool.ID},
			// Both accounts sit at 80% of their week.
			&database.AccountQuota{AccountID: id, SevenDayPct: 80, SevenDayResets: resets.Format(time.RFC3339), FiveHourAvailable: true, FiveHourPct: int(id) * 10},
		} {
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("seed %T: %v", row, err)
			}
		}
	}
	use := func(user userJSON, accountID uint, tokens int) {
		t.Helper()
		if err := db.Create(&database.UsageLog{UserID: user.ID, AccountID: accountID, Model: "claude-sonnet-5-5", InputTokens: tokens, CreatedAt: now.Add(-time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Account A (80%): everywhere 30% of the cost => 24 pts, partly 30% => 24 pts, unlimited 40% => 32 pts.
	use(everywhere, 1, 300)
	use(partly, 1, 300)
	use(unlimited, 1, 400)
	// Account B (80%): everywhere 50% => 40 pts, partly 10% => 8 pts, unlimited 40% => 32 pts.
	use(everywhere, 2, 500)
	use(partly, 2, 100)
	use(unlimited, 2, 400)

	send := func(user userJSON, method, path string) (*http.Response, string) {
		t.Helper()
		var reader io.Reader
		if method == http.MethodPost {
			reader = strings.NewReader(`{"model":"claude-sonnet-5-5","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`)
		}
		req, _ := http.NewRequest(method, ts.URL+"/proxy"+path, reader)
		req.Header.Set("x-api-key", user.APIToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	// Over the share on every account: refused, nothing reaches Anthropic.
	before := servedCount()
	resp, body := send(everywhere, http.MethodPost, "/v1/messages")
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "weekly share reached") || !strings.Contains(body, "20%") || !strings.Contains(body, "all 2 account(s)") {
		t.Fatalf("over on both accounts: expected a 429 weekly-share error, got %d: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("the refusal should carry Retry-After")
	}
	if servedCount() != before {
		t.Error("a refused request must not be forwarded upstream")
	}
	// Endpoints that spend no quota stay open.
	if resp, body := send(everywhere, http.MethodPost, "/v1/messages/count_tokens"); resp.StatusCode == http.StatusTooManyRequests {
		t.Errorf("count_tokens must not be share-limited: %s", body)
	}
	if resp, body := send(everywhere, http.MethodGet, "/v1/models"); resp.StatusCode == http.StatusTooManyRequests {
		t.Errorf("the model list must not be share-limited: %s", body)
	}

	// Over on A only: served, and by B. Account A would otherwise win the pick
	// (lower five-hour usage), so this shows the skip and not luck.
	for i := 0; i < 3; i++ {
		if resp, body := send(partly, http.MethodPost, "/v1/messages"); resp.StatusCode != http.StatusOK {
			t.Fatalf("over on one account: expected 200 through the other, got %d: %s", resp.StatusCode, body)
		}
		if got := lastServed(); got != "token-B" {
			t.Fatalf("over on account A: request %d was served by %q, want token-B", i, got)
		}
	}
	// No limit: served by the preferred account even far past 20 points.
	if resp, body := send(unlimited, http.MethodPost, "/v1/messages"); resp.StatusCode != http.StatusOK {
		t.Fatalf("unlimited user: expected 200, got %d: %s", resp.StatusCode, body)
	}
	if got := lastServed(); got != "token-A" {
		t.Fatalf("unlimited user should get the preferred account, got %q", got)
	}

	// Raising the limit takes effect at once (the standing is cached, the limit is not).
	userPath := "/api/admin/users/" + itoa(everywhere.ID)
	decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"weekly_share_pct": 30}, cookies), http.StatusOK)
	if resp, body := send(everywhere, http.MethodPost, "/v1/messages"); resp.StatusCode != http.StatusOK {
		t.Fatalf("limit raised to 30%% (24 pts on A): expected 200, got %d: %s", resp.StatusCode, body)
	}
	if got := lastServed(); got != "token-A" {
		t.Fatalf("with a 30%% limit only account A is open, got %q", got)
	}
	decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"weekly_share_pct": 0}, cookies), http.StatusOK)
	if resp, body := send(everywhere, http.MethodPost, "/v1/messages"); resp.StatusCode != http.StatusOK {
		t.Fatalf("limit removed: expected 200, got %d: %s", resp.StatusCode, body)
	}

	// Validation.
	for _, bad := range []int{-1, 101} {
		if resp := doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"weekly_share_pct": bad}, cookies); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("weekly_share_pct=%d on update: expected 400, got %d", bad, resp.StatusCode)
		}
		if resp := postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "bad", "weekly_share_pct": bad}, cookies); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("weekly_share_pct=%d on create: expected 400, got %d", bad, resp.StatusCode)
		}
	}

	// The admin sees each user's standing per account.
	stats := decode[struct {
		WeeklySharePct int `json:"weekly_share_pct"`
		WeeklyShare    []struct {
			AccountID   uint    `json:"account_id"`
			AccountName string  `json:"account_name"`
			WeeklyPct   int     `json:"weekly_pct"`
			UsedPct     float64 `json:"used_pct"`
			Known       bool    `json:"known"`
		} `json:"weekly_share"`
	}](t, getJSON(t, ts, "/api/admin/users/"+itoa(partly.ID)+"/stats", cookies), http.StatusOK)
	if stats.WeeklySharePct != 20 || len(stats.WeeklyShare) != 2 {
		t.Fatalf("stats: got limit %d and %d account(s), want 20 and 2", stats.WeeklySharePct, len(stats.WeeklyShare))
	}
	a := stats.WeeklyShare[0]
	if a.AccountName != "A" || !a.Known || a.WeeklyPct != 80 || a.UsedPct < 22 || a.UsedPct > 24.1 {
		// 24 points from the seed, slightly diluted by the requests served above.
		t.Errorf("stats for account A: got %+v, want about 24 points of 80%%", a)
	}
}

func TestTeamWeeklyShare(t *testing.T) {
	var mu sync.Mutex
	served := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		served++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)

	dbPath := filepath.Join(t.TempDir(), "teamshare.db")
	ts, cfg := setupServerWithUpstream(t, dbPath, upstream.URL)
	cookies := login(t, ts)
	db, err := database.New("sqlite", dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	pool := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "Pool"}, cookies), http.StatusCreated)
	newUser := func(name string, extra map[string]interface{}) userJSON {
		t.Helper()
		body := map[string]interface{}{"name": name, "pool_ids": []uint{pool.ID}}
		for k, v := range extra {
			body[k] = v
		}
		return decode[userJSON](t, postJSON(t, ts, "/api/admin/users", body, cookies), http.StatusCreated)
	}
	heavy, light, outsider, third := newUser("heavy", nil), newUser("light", nil), newUser("outsider", nil), newUser("third", nil)

	// One account at 80% of its week. Costs: heavy 300, light 100, outsider 600
	// of 1000 => 24, 8 and 48 points.
	enc := crypto.NewEncryptor(cfg.EncryptionKey)
	now := time.Now()
	token, _ := enc.Encrypt("token-A")
	for _, row := range []any{
		&database.ClaudeAccount{ID: 1, Name: "A", AccessToken: token, RefreshToken: token, RefreshTokenHash: "hash-A", ExpiresAt: now.Add(24 * time.Hour), AccountType: "oauth", Status: "active"},
		&database.AccountPool{AccountID: 1, PoolID: pool.ID},
		&database.AccountQuota{AccountID: 1, SevenDayPct: 80, SevenDayResets: now.Add(72 * time.Hour).Format(time.RFC3339), FiveHourAvailable: true},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}
	// Large enough that the few requests this test sends do not move the shares.
	for user, tokens := range map[uint]int{heavy.ID: 30000, light.ID: 10000, outsider.ID: 60000} {
		if err := db.Create(&database.UsageLog{UserID: user, AccountID: 1, Model: "claude-sonnet-5-5", InputTokens: tokens, CreatedAt: now.Add(-time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
	}

	team := decode[teamJSON](t, postJSON(t, ts, "/api/admin/teams", map[string]interface{}{
		"name": "Crew", "weekly_share_pct": 20, "weekly_share_split": true,
	}, cookies), http.StatusCreated)
	teamPath := "/api/admin/teams/" + itoa(team.ID)
	decode[teamJSON](t, postJSON(t, ts, teamPath+"/members", map[string][]uint{"user_ids": {heavy.ID, light.ID}}, cookies), http.StatusOK)

	send := func(user userJSON) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/proxy/v1/messages", strings.NewReader(`{"model":"claude-sonnet-5-5","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("x-api-key", user.APIToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	expectOK := func(name string, user userJSON) {
		t.Helper()
		if code, body := send(user); code != http.StatusOK {
			t.Errorf("%s: expected 200, got %d: %s", name, code, body)
		}
	}
	expectRefused := func(name string, user userJSON, wantInMessage ...string) {
		t.Helper()
		code, body := send(user)
		if code != http.StatusTooManyRequests || !strings.Contains(body, "weekly share reached") {
			t.Errorf("%s: expected a 429 weekly-share refusal, got %d: %s", name, code, body)
			return
		}
		for _, want := range wantInMessage {
			if !strings.Contains(body, want) {
				t.Errorf("%s: message lacks %q: %s", name, want, body)
			}
		}
	}

	// Split equally: 20% / 2 members = 10 points each.
	expectRefused("heavy (24 pts) over their 10 pt half", heavy, "Crew", "10%", "split equally between 2 members")
	expectOK("light (8 pts) under their half", light)
	expectOK("a user outside the team", outsider)

	// A third member shrinks everyone's half to 6.7 points: light (8) is now over.
	decode[teamJSON](t, postJSON(t, ts, teamPath+"/members", map[string][]uint{"user_ids": {third.ID}}, cookies), http.StatusOK)
	expectRefused("light once the team has 3 members", light, "6.7%", "between 3 members")
	expectOK("third (0 pts) has their half free", third)

	// Leaving gives the share back: 2 members again.
	decode[teamJSON](t, doJSON(t, ts, http.MethodDelete, teamPath+"/members/"+itoa(third.ID), nil, cookies), http.StatusOK)
	expectOK("light with 2 members again", light)

	// One shared pot instead: the team's 32 points (24+8) are over its 20.
	decode[teamJSON](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]interface{}{"weekly_share_split": false}, cookies), http.StatusOK)
	expectRefused("light when the pot is shared and used up", light, "shared by its 2 members", "20%")
	expectRefused("heavy when the pot is shared and used up", heavy)
	expectOK("a user outside the team, shared pot", outsider)
	// Raising the pot to 40% (32 pts used) reopens it for everybody in the team.
	decode[teamJSON](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]interface{}{"weekly_share_pct": 40}, cookies), http.StatusOK)
	expectOK("heavy with a 40% pot", heavy)
	expectOK("light with a 40% pot", light)

	// A personal cap and the team's both apply: the tighter one decides.
	userPath := "/api/admin/users/" + itoa(light.ID)
	decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"weekly_share_pct": 5}, cookies), http.StatusOK)
	expectRefused("light with a personal 5% under a roomy team cap", light, "your limit of 5%")
	decode[userJSON](t, doJSON(t, ts, http.MethodPut, userPath, map[string]interface{}{"weekly_share_pct": 0}, cookies), http.StatusOK)

	// No limit on the team: nobody is held back.
	decode[teamJSON](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]interface{}{"weekly_share_pct": 0}, cookies), http.StatusOK)
	expectOK("heavy once the team has no cap", heavy)

	// Validation and persistence.
	for _, bad := range []int{-1, 101} {
		if resp := doJSON(t, ts, http.MethodPut, teamPath, map[string]interface{}{"weekly_share_pct": bad}, cookies); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("weekly_share_pct=%d on update: expected 400, got %d", bad, resp.StatusCode)
		}
		if resp := postJSON(t, ts, "/api/admin/teams", map[string]interface{}{"name": "bad", "weekly_share_pct": bad}, cookies); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("weekly_share_pct=%d on create: expected 400, got %d", bad, resp.StatusCode)
		}
	}
	decode[teamJSON](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]interface{}{"weekly_share_pct": 20, "weekly_share_split": true}, cookies), http.StatusOK)
	renamed := decode[struct {
		Pct   int  `json:"weekly_share_pct"`
		Split bool `json:"weekly_share_split"`
	}](t, doJSON(t, ts, http.MethodPut, teamPath, map[string]interface{}{"name": "Crew 2"}, cookies), http.StatusOK)
	if renamed.Pct != 20 || !renamed.Split {
		t.Errorf("renaming must not touch the share: got %+v", renamed)
	}

	// The team report: totals, each member's part, the per-member cap.
	report := decode[struct {
		Pct         int     `json:"weekly_share_pct"`
		Split       bool    `json:"weekly_share_split"`
		MemberCount int     `json:"member_count"`
		MemberLimit float64 `json:"member_limit_pct"`
		Accounts    []struct {
			AccountName string  `json:"account_name"`
			Known       bool    `json:"known"`
			UsedPct     float64 `json:"used_pct"`
			Members     []struct {
				Name    string  `json:"name"`
				UsedPct float64 `json:"used_pct"`
			} `json:"members"`
		} `json:"accounts"`
	}](t, getJSON(t, ts, teamPath+"/weekly-share", cookies), http.StatusOK)
	if report.Pct != 20 || !report.Split || report.MemberCount != 2 || report.MemberLimit != 10 || len(report.Accounts) != 1 {
		t.Fatalf("team report: %+v", report)
	}
	acc := report.Accounts[0]
	if !acc.Known || acc.UsedPct < 31.5 || acc.UsedPct > 32.5 || len(acc.Members) != 2 {
		t.Fatalf("team report account: want ~32 points over 2 members, got %+v", acc)
	}
	if acc.Members[0].Name != "heavy" || acc.Members[0].UsedPct < 23.5 || acc.Members[0].UsedPct > 24.5 || acc.Members[1].UsedPct < 7.5 || acc.Members[1].UsedPct > 8.5 {
		t.Errorf("per-member parts: want heavy ~24 and light ~8, got %+v", acc.Members)
	}
	if resp := getJSON(t, ts, "/api/admin/teams/9999/weekly-share", cookies); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown team report: expected 404, got %d", resp.StatusCode)
	}

	// The user's stats list the caps inherited from teams.
	stats := decode[struct {
		TeamShares []struct {
			TeamName string  `json:"team_name"`
			LimitPct float64 `json:"limit_pct"`
			Split    bool    `json:"split"`
			Shares   []struct {
				UsedPct float64 `json:"used_pct"`
			} `json:"shares"`
		} `json:"team_shares"`
	}](t, getJSON(t, ts, "/api/admin/users/"+itoa(heavy.ID)+"/stats", cookies), http.StatusOK)
	if len(stats.TeamShares) != 1 || stats.TeamShares[0].TeamName != "Crew 2" || stats.TeamShares[0].LimitPct != 10 || !stats.TeamShares[0].Split ||
		len(stats.TeamShares[0].Shares) != 1 || stats.TeamShares[0].Shares[0].UsedPct < 23.5 || stats.TeamShares[0].Shares[0].UsedPct > 24.5 {
		t.Errorf("user stats team_shares: %+v", stats.TeamShares)
	}
}

func TestQuotaConsumersEndpoint(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "consumers.db")
	ts, cfg := setupServerWithUpstream(t, dbPath, "http://127.0.0.1:1")
	cookies := login(t, ts)
	db, err := database.New("sqlite", dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	pool := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "Pool"}, cookies), http.StatusCreated)
	team := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/teams", map[string]string{"name": "Crew"}, cookies), http.StatusCreated)
	alice := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "alice", "pool_ids": []uint{pool.ID}, "team_ids": []uint{team.ID}}, cookies), http.StatusCreated)
	bob := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "bob", "pool_ids": []uint{pool.ID}}, cookies), http.StatusCreated)

	enc := crypto.NewEncryptor(cfg.EncryptionKey)
	now := time.Now()
	token, _ := enc.Encrypt("tok")
	for _, row := range []any{
		&database.ClaudeAccount{ID: 1, Name: "A", AccessToken: token, RefreshToken: token, RefreshTokenHash: "h", ExpiresAt: now.Add(24 * time.Hour), AccountType: "oauth", Status: "active"},
		&database.AccountQuota{AccountID: 1, SevenDayPct: 40, SevenDayResets: now.Add(72 * time.Hour).Format(time.RFC3339)},
		&database.UsageLog{UserID: alice.ID, AccountID: 1, Model: "claude-sonnet-5-5", InputTokens: 300, CreatedAt: now.Add(-time.Hour)},
		&database.UsageLog{UserID: bob.ID, AccountID: 1, Model: "claude-sonnet-5-5", InputTokens: 100, CreatedAt: now.Add(-time.Hour)},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	type consumer struct {
		Name    string  `json:"name"`
		UsedPct float64 `json:"used_pct"`
	}
	type out struct {
		AccountID uint `json:"account_id"`
		Known     bool `json:"known"`
		Teams     []struct {
			Name    string     `json:"name"`
			UsedPct float64    `json:"used_pct"`
			Members []consumer `json:"members"`
		} `json:"teams"`
		NoTeam []consumer `json:"no_team"`
	}
	got := decode[[]out](t, getJSON(t, ts, "/api/admin/quotas/consumers", cookies), http.StatusOK)
	if len(got) != 1 || !got[0].Known || len(got[0].Teams) != 1 || got[0].Teams[0].Name != "Crew" {
		t.Fatalf("unexpected payload: %+v", got)
	}
	if p := got[0].Teams[0].UsedPct; p < 29 || p > 31 { // 75% of 40 points
		t.Fatalf("team points = %v, want ~30", p)
	}
	if len(got[0].NoTeam) != 1 || got[0].NoTeam[0].Name != "bob" {
		t.Fatalf("no-team = %+v, want bob", got[0].NoTeam)
	}
	if r := getJSON(t, ts, "/api/admin/quotas/consumers", nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", r.StatusCode)
	}
}

func TestTeamLinkedAccount(t *testing.T) {
	var mu sync.Mutex
	var served []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		served = append(served, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)
	lastServed := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(served) == 0 {
			return ""
		}
		return served[len(served)-1]
	}

	dbPath := filepath.Join(t.TempDir(), "linked.db")
	ts, cfg := setupServerWithUpstream(t, dbPath, upstream.URL)
	cookies := login(t, ts)
	db, err := database.New("sqlite", dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	enc := crypto.NewEncryptor(cfg.EncryptionKey)
	now := time.Now()
	pool := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/pools", map[string]string{"name": "Pool"}, cookies), http.StatusCreated)
	// Account 1 sits in the pool, account 2 is dedicated to the team.
	for _, a := range []struct {
		id   uint
		name string
	}{{1, "pooled"}, {2, "dedicated"}} {
		token, _ := enc.Encrypt("token-" + a.name)
		if err := db.Create(&database.ClaudeAccount{ID: a.id, Name: a.name, AccessToken: token, RefreshToken: token, RefreshTokenHash: "h" + a.name, ExpiresAt: now.Add(24 * time.Hour), AccountType: "oauth", Status: "active"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&database.AccountPool{AccountID: 1, PoolID: pool.ID}).Error; err != nil {
		t.Fatal(err)
	}
	team := decode[struct {
		ID uint `json:"id"`
	}](t, postJSON(t, ts, "/api/admin/teams", map[string]string{"name": "Crew"}, cookies), http.StatusCreated)
	withPool := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "with-pool", "pool_ids": []uint{pool.ID}, "team_ids": []uint{team.ID}}, cookies), http.StatusCreated)
	noPool := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "no-pool", "team_ids": []uint{team.ID}}, cookies), http.StatusCreated)
	outsider := decode[userJSON](t, postJSON(t, ts, "/api/admin/users", map[string]interface{}{"name": "outsider", "pool_ids": []uint{pool.ID}}, cookies), http.StatusCreated)

	send := func(u userJSON) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/proxy/v1/messages", strings.NewReader(`{"model":"claude-sonnet-5-5","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("x-api-key", u.APIToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	// Nothing linked yet: a user without a pool cannot be served.
	if code := send(noPool); code != http.StatusServiceUnavailable {
		t.Fatalf("unlinked pool-less user = %d, want 503", code)
	}

	// Link the dedicated account to the team.
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/admin/teams/"+strconv.Itoa(int(team.ID))+"/accounts", strings.NewReader(`{"account_ids":[2]}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("link accounts: %v %v", err, resp)
	}
	resp.Body.Close()

	detail := decode[struct {
		Accounts []struct {
			ID   uint   `json:"id"`
			Name string `json:"name"`
		} `json:"accounts"`
	}](t, getJSON(t, ts, "/api/admin/teams/"+strconv.Itoa(int(team.ID)), cookies), http.StatusOK)
	if len(detail.Accounts) != 1 || detail.Accounts[0].Name != "dedicated" {
		t.Fatalf("team detail accounts = %+v", detail.Accounts)
	}

	if code := send(noPool); code != http.StatusOK || lastServed() != "token-dedicated" {
		t.Fatalf("pool-less member: status %d served by %q, want 200 via dedicated", code, lastServed())
	}
	if code := send(withPool); code != http.StatusOK || lastServed() != "token-dedicated" {
		t.Fatalf("member with pool: status %d served by %q, want the dedicated account first", code, lastServed())
	}
	if code := send(outsider); code != http.StatusOK || lastServed() != "token-pooled" {
		t.Fatalf("outsider: status %d served by %q, want the pooled account", code, lastServed())
	}

	// Dedicated account exhausted: members fall back to their pools.
	if err := db.Model(&database.ClaudeAccount{}).Where("id = 2").Update("status", "exhausted").Error; err != nil {
		t.Fatal(err)
	}
	if code := send(withPool); code != http.StatusOK || lastServed() != "token-pooled" {
		t.Fatalf("exhausted dedicated: status %d served by %q, want fallback to pool", code, lastServed())
	}
	if err := db.Model(&database.ClaudeAccount{}).Where("id = 2").Update("status", "active").Error; err != nil {
		t.Fatal(err)
	}

	// Unlinking restores the old behaviour.
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/admin/teams/"+strconv.Itoa(int(team.ID))+"/accounts", strings.NewReader(`{"account_ids":[]}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if code := send(noPool); code != http.StatusServiceUnavailable {
		t.Fatalf("after unlink = %d, want 503", code)
	}
	// Unknown account ids are rejected.
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/admin/teams/"+strconv.Itoa(int(team.ID))+"/accounts", strings.NewReader(`{"account_ids":[999]}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown account = %d, want 400", resp.StatusCode)
	}
}
