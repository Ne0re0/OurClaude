package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	internalcrypto "claude-proxy/internal/crypto"
	"claude-proxy/internal/database"
	"claude-proxy/internal/oauth"
	"claude-proxy/internal/pool"
	"claude-proxy/internal/settings"
	"claude-proxy/internal/webhook"
)

func TestUpstreamOAuthAccountUnavailable(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		encoding string
		want     bool
	}{
		{
			name: "upstream organization code",
			body: `{"type":"error","error":{"type":"permission_error","message":"OAuth authentication is currently not allowed for this organization.","details":{"error_code":"oauth_not_allowed_for_organization"}}}`,
			want: true,
		},
		{
			name: "Claude Code organization code",
			body: `{"type":"error","error":{"type":"permission_error","details":{"error_code":"oauth_org_not_allowed"}}}`,
			want: true,
		},
		{
			name:     "gzip",
			body:     string(gz(t, `{"error":{"details":{"error_code":"oauth_not_allowed_for_organization"}}}`)),
			encoding: "gzip",
			want:     true,
		},
		{
			name: "legacy message",
			body: `{"error":{"type":"permission_error","message":"OAuth authentication is currently not allowed for this organization."}}`,
			want: true,
		},
		{
			name: "unrelated permission error",
			body: `{"error":{"type":"permission_error","message":"model access denied","details":{"error_code":"model_not_allowed"}}}`,
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{
				Body:   io.NopCloser(strings.NewReader(tc.body)),
				Header: make(http.Header),
			}
			resp.Header.Set("Content-Encoding", tc.encoding)
			got, _ := upstreamOAuthAccountUnavailable(resp)
			if got != tc.want {
				t.Fatalf("unavailable = %v, want %v", got, tc.want)
			}
			restored, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(restored, []byte(tc.body)) {
				t.Fatal("response body was not restored")
			}
		})
	}
}

func TestSubscriptionDisabledAccountRotatesToAnotherAccount(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "proxy.db"), "")
	if err != nil {
		t.Fatal(err)
	}

	encryptor := internalcrypto.NewEncryptor("test-secret")
	newAccount := func(name, token string) database.ClaudeAccount {
		accessToken, err := encryptor.Encrypt(token)
		if err != nil {
			t.Fatal(err)
		}
		refreshToken, err := encryptor.Encrypt("refresh-" + token)
		if err != nil {
			t.Fatal(err)
		}
		return database.ClaudeAccount{
			Name:             name,
			AccessToken:      accessToken,
			RefreshToken:     refreshToken,
			RefreshTokenHash: "hash-" + token,
			ExpiresAt:        time.Now().Add(time.Hour),
			AccountType:      "oauth",
			Status:           "active",
		}
	}

	unpaid := newAccount("unpaid", "unpaid-token")
	healthy := newAccount("healthy", "healthy-token")
	for _, account := range []*database.ClaudeAccount{&unpaid, &healthy} {
		if err := db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
	}
	proxyPool := database.Pool{Name: "test-pool"}
	user := database.User{Name: "test-user", APIToken: "sk-proxy-test", Active: true}
	if err := db.Create(&proxyPool).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []interface{}{
		&database.AccountPool{AccountID: unpaid.ID, PoolID: proxyPool.ID},
		&database.AccountPool{AccountID: healthy.ID, PoolID: proxyPool.ID},
		&database.UserPool{UserID: user.ID, PoolID: proxyPool.ID},
		&database.AccountQuota{AccountID: unpaid.ID, FiveHourAvailable: true, FiveHourPct: 0},
		&database.AccountQuota{AccountID: healthy.ID, FiveHourAvailable: true, FiveHourPct: 50},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	var attempts []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		attempts = append(attempts, token)
		w.Header().Set("Content-Type", "application/json")
		if token == "unpaid-token" {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"type":"error","error":{"type":"permission_error","message":"OAuth authentication is currently not allowed for this organization.","details":{"error_code":"oauth_not_allowed_for_organization"}}}`)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"type":  "message",
			"model": "claude-opus-5-5",
			"content": []map[string]string{{
				"type": "text",
				"text": "ok",
			}},
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	defer upstream.Close()

	refresher := oauth.New(upstream.URL+"/oauth/token", encryptor)
	poolManager := pool.New(db, refresher, encryptor, webhook.New(db))
	handler := New(db, poolManager, upstream.URL, "", settings.New(db), nil, nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/proxy/v1/messages", strings.NewReader(`{
		"model":"claude-opus-5-5",
		"max_tokens":16,
		"messages":[{"role":"user","content":"hello"}]
	}`))
	req.Header.Set("Authorization", "Bearer "+user.APIToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if len(attempts) != 2 || attempts[0] != "unpaid-token" || attempts[1] != "healthy-token" {
		t.Fatalf("attempts = %v, want [unpaid-token healthy-token]", attempts)
	}

	var got database.ClaudeAccount
	if err := db.First(&got, unpaid.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != "error" || !strings.Contains(got.LastError, "oauth_not_allowed_for_organization") {
		t.Fatalf("unpaid account status = %q, last_error = %q", got.Status, got.LastError)
	}
}
