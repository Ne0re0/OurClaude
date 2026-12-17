package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"claude-proxy/internal/auth"
	"claude-proxy/internal/config"
	"claude-proxy/internal/database"

	"gorm.io/gorm"
)

type contextKey string

const (
	adminKey contextKey = "admin"
	roleKey  contextKey = "admin_role"
)

// Authenticate accepts a session cookie only while its admin_sessions row exists,
// so logout, revocation, password changes and admin deletion take effect immediately.
func Authenticate(cfg *config.Config, db *gorm.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cookie, err := r.Cookie(auth.CookieName)
			if err != nil {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}

			claims, err := auth.ValidateToken(cookie.Value, cfg.JWTSecret)
			if err != nil {
				http.Error(w, `{"error":"invalid session"}`, http.StatusUnauthorized)
				return
			}

			now := time.Now()
			key := auth.SessionKey(claims, cookie.Value)
			var session database.AdminSession
			if err := db.Where("token_hash = ? AND admin_id = ? AND expires_at > ?", key, claims.AdminID, now).
				First(&session).Error; err != nil {
				sessionCheckFailed(w, err)
				return
			}
			var admin database.Admin
			if err := db.Select("id", "role").First(&admin, claims.AdminID).Error; err != nil {
				sessionCheckFailed(w, err)
				return
			}
			// Renew the same revocable session on each authenticated web request.
			newToken, err := auth.GenerateTokenForSession(claims.AdminID, claims.Username, cfg.JWTSecret, cfg.JWTExpiry, key)
			if err != nil {
				http.Error(w, `{"error":"session renewal failed"}`, http.StatusInternalServerError)
				return
			}
			result := db.Model(&database.AdminSession{}).Where("id = ? AND expires_at > ?", session.ID, now).
				Updates(map[string]interface{}{"last_used_at": now, "expires_at": now.Add(cfg.JWTExpiry)})
			if result.Error != nil {
				sessionCheckFailed(w, result.Error)
				return
			}
			if result.RowsAffected == 0 {
				http.Error(w, `{"error":"invalid session"}`, http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name: auth.CookieName, Value: newToken, Path: "/", HttpOnly: true,
				Secure: RequestIsHTTPS(r), SameSite: http.SameSiteLaxMode,
				MaxAge: int(cfg.JWTExpiry.Seconds()),
			})

			ctx := context.WithValue(r.Context(), adminKey, claims)
			ctx = context.WithValue(ctx, roleKey, admin.Role)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// sessionCheckFailed answers 401 only when the session or its admin is gone.
// A database error (MySQL restarting) says nothing about the session, and a
// 401 would send the web UI back to the login page: answer 503 instead.
func sessionCheckFailed(w http.ResponseWriter, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, `{"error":"invalid session"}`, http.StatusUnauthorized)
		return
	}
	http.Error(w, `{"error":"session store unavailable"}`, http.StatusServiceUnavailable)
}

// IsViewer reports whether the authenticated admin has the read-only "viewer" role.
func IsViewer(ctx context.Context) bool {
	role, _ := ctx.Value(roleKey).(string)
	return role == "viewer"
}

// viewerBlockedReads are GET endpoints that hand out secrets (decrypted OAuth
// credentials, invite links, pre-auth download links).
var viewerBlockedReads = []string{"/api/admin/invites", "/api/admin/download-links"}

// ReadOnlyForViewers keeps "viewer" admins to reading: no changes and no secrets.
// They can still manage their own login (password, 2FA) under /api/auth/.
func ReadOnlyForViewers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if IsViewer(r.Context()) && !viewerMayAccess(r.Method, r.URL.Path) {
			http.Error(w, `{"error":"viewers have read-only access"}`, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func viewerMayAccess(method, path string) bool {
	if strings.HasPrefix(path, "/api/auth/") {
		return true
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	if strings.HasPrefix(path, "/api/admin/accounts/") && strings.HasSuffix(path, "/credentials") {
		return false
	}
	for _, p := range viewerBlockedReads {
		if path == p || strings.HasPrefix(path, p+"/") {
			return false
		}
	}
	return true
}

func GetAdmin(ctx context.Context) *auth.Claims {
	v := ctx.Value(adminKey)
	if v == nil {
		return nil
	}
	claims, _ := v.(*auth.Claims)
	return claims
}
