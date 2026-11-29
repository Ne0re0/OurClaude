package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const CookieName = "claude_proxy_session"

type Claims struct {
	AdminID    uint   `json:"admin_id"`
	Username   string `json:"username"`
	SessionKey string `json:"session_key,omitempty"`
	jwt.RegisteredClaims
}

func GenerateToken(adminID uint, username, secret string, expiry time.Duration) (string, error) {
	return GenerateTokenForSession(adminID, username, secret, expiry, "")
}

// GenerateTokenForSession keeps a stable database key while renewing the JWT.
func GenerateTokenForSession(adminID uint, username, secret string, expiry time.Duration, sessionKey string) (string, error) {
	// A random ID keeps tokens issued in the same second distinct, so each maps to its own session row.
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	claims := Claims{
		AdminID:    adminID,
		Username:   username,
		SessionKey: sessionKey,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        hex.EncodeToString(jti),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(expiry)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

// SessionKey maps both an original token and its renewals to one session row.
func SessionKey(claims *Claims, token string) string {
	if claims.SessionKey != "" {
		return claims.SessionKey
	}
	return HashToken(token)
}

func ValidateToken(tokenStr, secret string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(secret), nil
	})
	if err != nil {
		return nil, err
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, errors.New("invalid token")
	}

	return claims, nil
}

// HashToken is how session tokens are stored and looked up in admin_sessions.
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
