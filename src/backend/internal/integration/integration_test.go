package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"claude-proxy/internal/config"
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

	cfg := &config.Config{
		WebPort:       "0",
		JWTSecret:     "test-secret-1234567890",
		JWTExpiry:     1 * time.Hour,
		DBType:        "sqlite",
		DBPath:        dbPath,
		AnthropicURL:  "http://localhost:9999",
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
