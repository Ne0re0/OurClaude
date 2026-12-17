package middleware

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"claude-proxy/internal/auth"
	"claude-proxy/internal/config"
	"claude-proxy/internal/database"
)

func TestAuthenticateRenewsOneWeekSessionAndHonorsRevocation(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "session.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	admin := database.Admin{Username: "admin", PasswordHash: "hash", Role: "super_admin"}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{JWTSecret: "test-secret", JWTExpiry: 7 * 24 * time.Hour}
	oldToken, err := auth.GenerateToken(admin.ID, admin.Username, cfg.JWTSecret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	session := database.AdminSession{AdminID: admin.ID, TokenHash: auth.HashToken(oldToken), ExpiresAt: time.Now().Add(time.Hour)}
	if err := db.Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	handler := Authenticate(cfg, db)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	request := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	w := request(oldToken)
	if w.Code != http.StatusNoContent {
		t.Fatalf("first request = %d", w.Code)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].MaxAge != int(cfg.JWTExpiry.Seconds()) {
		t.Fatalf("renewal cookie = %#v", cookies)
	}
	newToken := cookies[0].Value
	claims, err := auth.ValidateToken(newToken, cfg.JWTSecret)
	if err != nil {
		t.Fatal(err)
	}
	if claims.ExpiresAt.Time.Before(time.Now().Add(6 * 24 * time.Hour)) {
		t.Fatal("new token expires too soon")
	}
	if claims.SessionKey != session.TokenHash {
		t.Fatal("renewal changed session key")
	}
	if err := db.First(&session, session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if session.ExpiresAt.Before(time.Now().Add(6 * 24 * time.Hour)) {
		t.Fatal("session row was not extended")
	}
	if got := request(newToken).Code; got != http.StatusNoContent {
		t.Fatalf("renewed token = %d", got)
	}
	if err := db.Delete(&session).Error; err != nil {
		t.Fatal(err)
	}
	if got := request(newToken).Code; got != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d", got)
	}
}

// While the database is unreachable (MySQL restarting) the session may well be
// valid: answer 503 so the web UI retries instead of showing the login page.
func TestAuthenticateDatabaseOutageIsNotUnauthorized(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "outage.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	admin := database.Admin{Username: "admin", PasswordHash: "hash", Role: "super_admin"}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{JWTSecret: "test-secret", JWTExpiry: 7 * 24 * time.Hour}
	token, err := auth.GenerateToken(admin.ID, admin.Username, cfg.JWTSecret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.AdminSession{AdminID: admin.ID, TokenHash: auth.HashToken(token), LastUsedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	handler := Authenticate(cfg, db)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	r := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("database outage = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("a cookie was set although the session could not be checked")
	}
}
