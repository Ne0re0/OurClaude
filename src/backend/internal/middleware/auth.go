package middleware

import (
	"context"
	"net/http"
	"time"

	"codex-proxy/internal/auth"
	"codex-proxy/internal/config"
	"codex-proxy/internal/database"

	"gorm.io/gorm"
)

type contextKey string

const adminKey contextKey = "admin"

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
				http.Error(w, `{"error":"invalid session"}`, http.StatusUnauthorized)
				return
			}
			var admin database.Admin
			if err := db.Select("id").First(&admin, claims.AdminID).Error; err != nil {
				http.Error(w, `{"error":"invalid session"}`, http.StatusUnauthorized)
				return
			}
			newToken, err := auth.GenerateTokenForSession(claims.AdminID, claims.Username, cfg.JWTSecret, cfg.JWTExpiry, key)
			if err != nil {
				http.Error(w, `{"error":"session renewal failed"}`, http.StatusInternalServerError)
				return
			}
			result := db.Model(&database.AdminSession{}).Where("id = ? AND expires_at > ?", session.ID, now).
				Updates(map[string]interface{}{"last_used_at": now, "expires_at": now.Add(cfg.JWTExpiry)})
			if result.Error != nil || result.RowsAffected == 0 {
				http.Error(w, `{"error":"invalid session"}`, http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name: auth.CookieName, Value: newToken, Path: "/", HttpOnly: true,
				Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
				SameSite: http.SameSiteLaxMode, MaxAge: int(cfg.JWTExpiry.Seconds()),
			})

			ctx := context.WithValue(r.Context(), adminKey, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func GetAdmin(ctx context.Context) *auth.Claims {
	v := ctx.Value(adminKey)
	if v == nil {
		return nil
	}
	claims, _ := v.(*auth.Claims)
	return claims
}
