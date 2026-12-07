package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"claude-proxy/internal/crypto"
	"claude-proxy/internal/database"
	"claude-proxy/internal/oauth"
)

func newReauthenticateTestHandler(t *testing.T) (*AccountsHandler, *crypto.Encryptor) {
	t.Helper()
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "accounts.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	enc := crypto.NewEncryptor("test-key")
	return &AccountsHandler{db: db, enc: enc, oauth: oauth.New("", enc)}, enc
}

func createOAuthTestAccount(t *testing.T, h *AccountsHandler, enc *crypto.Encryptor, name, refresh string) database.ClaudeAccount {
	t.Helper()
	accessEncrypted, err := enc.Encrypt("old-access")
	if err != nil {
		t.Fatal(err)
	}
	refreshEncrypted, err := enc.Encrypt(refresh)
	if err != nil {
		t.Fatal(err)
	}
	account := database.ClaudeAccount{
		Name: name, AccountType: "oauth", AccessToken: accessEncrypted,
		RefreshToken: refreshEncrypted, RefreshTokenHash: refreshTokenHash(refresh),
		ExpiresAt: time.Now().Add(-time.Hour), Status: "error", LastError: "Refresh token expired",
	}
	if err := h.db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	return account
}

func performReauthenticate(t *testing.T, h *AccountsHandler, id uint, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Post("/accounts/{id}/reauthenticate", h.Reauthenticate)
	req := httptest.NewRequest(http.MethodPost, "/accounts/"+strconv.FormatUint(uint64(id), 10)+"/reauthenticate", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestReauthenticateReplacesCredentialsAndPreservesAccount(t *testing.T) {
	h, enc := newReauthenticateTestHandler(t)
	account := createOAuthTestAccount(t, h, enc, "expired", "old-refresh")
	pool := database.Pool{Name: "pool"}
	if err := h.db.Create(&pool).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Create(&database.AccountPool{AccountID: account.ID, PoolID: pool.ID}).Error; err != nil {
		t.Fatal(err)
	}

	expiresAt := time.Now().Add(8 * time.Hour).Truncate(time.Millisecond)
	credentials, _ := json.Marshal(map[string]interface{}{
		"claudeAiOauth": map[string]interface{}{
			"accessToken": "new-access", "refreshToken": "new-refresh",
			"expiresAt": expiresAt.UnixMilli(), "subscriptionType": "Max",
		},
	})
	rec := performReauthenticate(t, h, account.ID, map[string]string{"credentials_json": string(credentials)})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var saved database.ClaudeAccount
	if err := h.db.Preload("Pools").First(&saved, account.ID).Error; err != nil {
		t.Fatal(err)
	}
	access, _ := enc.Decrypt(saved.AccessToken)
	refresh, _ := enc.Decrypt(saved.RefreshToken)
	if access != "new-access" || refresh != "new-refresh" {
		t.Fatalf("stored credentials = %q / %q", access, refresh)
	}
	if saved.RefreshTokenHash != refreshTokenHash("new-refresh") {
		t.Fatal("refresh token hash was not updated")
	}
	if saved.Status != "active" || saved.LastError != "" {
		t.Fatalf("status = %q, last error = %q", saved.Status, saved.LastError)
	}
	if saved.SubscriptionLevel != "max" || !saved.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("tier/expiry = %q / %s", saved.SubscriptionLevel, saved.ExpiresAt)
	}
	if len(saved.Pools) != 1 || saved.Pools[0].ID != pool.ID {
		t.Fatal("pool assignment was not preserved")
	}
}

func TestReauthenticateRejectsCredentialsUsedByAnotherAccount(t *testing.T) {
	h, enc := newReauthenticateTestHandler(t)
	target := createOAuthTestAccount(t, h, enc, "target", "target-refresh")
	createOAuthTestAccount(t, h, enc, "other", "already-used")
	credentials, _ := json.Marshal(map[string]interface{}{
		"claudeAiOauth": map[string]interface{}{
			"accessToken": "new-access", "refreshToken": "already-used",
		},
	})
	rec := performReauthenticate(t, h, target.ID, map[string]string{"credentials_json": string(credentials)})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var saved database.ClaudeAccount
	h.db.First(&saved, target.ID)
	refresh, _ := enc.Decrypt(saved.RefreshToken)
	if refresh != "target-refresh" || saved.Status != "error" {
		t.Fatal("target account changed after rejected re-authentication")
	}
}
