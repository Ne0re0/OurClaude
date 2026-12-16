package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"claude-proxy/internal/database"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
)

// fkEnforcedDB returns a SQLite database that enforces foreign keys the way the
// production MySQL/Postgres servers do (SQLite ignores them by default).
func fkEnforcedDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "fk.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1) // the pragma is per connection
	if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func deleteUserRequest(h *UsersHandler, id string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/admin/users/"+id, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	h.Delete(rec, req)
	return rec
}

func TestDeleteUserWithActivity(t *testing.T) {
	db := fkEnforcedDB(t)

	pool := database.Pool{Name: "pool"}
	team := database.Team{Name: "team"}
	if err := db.Create(&pool).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&team).Error; err != nil {
		t.Fatal(err)
	}
	user := database.User{Name: "leaver", APIToken: "sk-proxy-leaver"}
	other := database.User{Name: "stayer", APIToken: "sk-proxy-stayer"}
	for _, u := range []*database.User{&user, &other} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	account := database.ClaudeAccount{Name: "owned", AccessToken: "x", RefreshToken: "x", RefreshTokenHash: "h", Status: "active", OwnerUserID: &user.ID}
	link := database.DownloadLink{Token: "dl-token", Platform: "linux-amd64", UserID: &user.ID}
	for _, row := range []any{
		&account,
		&link,
		&database.UserPool{UserID: user.ID, PoolID: pool.ID},
		&database.UserTeam{UserID: user.ID, TeamID: team.ID},
		&database.UserTeam{UserID: other.ID, TeamID: team.ID},
		&database.UsageLog{UserID: user.ID, Model: "claude-opus-5-5"},
		&database.UsageLog{UserID: other.ID, Model: "claude-opus-5-5"},
		&database.ConversationLog{UserID: user.ID, MessagesJSON: `[]`},
		&database.SetupToken{Token: "setup-token", UserID: user.ID, ExpiresAt: time.Now().Add(time.Hour)},
		&database.UserBinaryDownload{UserID: user.ID, Platform: "linux-amd64", BinaryKey: "bin-key"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	// Guard: the plain delete the handler used to do must fail here, otherwise
	// this test would not be exercising the foreign keys at all.
	if err := db.Delete(&database.User{}, user.ID).Error; err == nil {
		t.Fatal("expected the foreign keys to reject a bare user delete")
	}

	h := NewUsersHandler(db)
	if rec := deleteUserRequest(h, strconv.FormatUint(uint64(user.ID), 10)); rec.Code != http.StatusOK {
		t.Fatalf("delete: expected 200, got %d: %s", rec.Code, rec.Body)
	}

	var n int64
	db.Model(&database.User{}).Where("id = ?", user.ID).Count(&n)
	if n != 0 {
		t.Fatal("user still exists")
	}
	for _, table := range []any{&database.UserPool{}, &database.UserTeam{}, &database.UsageLog{}, &database.ConversationLog{}, &database.SetupToken{}, &database.UserBinaryDownload{}} {
		db.Model(table).Where("user_id = ?", user.ID).Count(&n)
		if n != 0 {
			t.Errorf("%T: %d row(s) left for the deleted user", table, n)
		}
	}
	// Everybody else's data and merely-owned objects survive.
	db.Model(&database.UsageLog{}).Where("user_id = ?", other.ID).Count(&n)
	if n != 1 {
		t.Errorf("other user's usage logs: got %d, want 1", n)
	}
	if err := db.First(&account, account.ID).Error; err != nil || account.OwnerUserID != nil {
		t.Errorf("owned account should be kept and detached: err=%v owner=%v", err, account.OwnerUserID)
	}
	if err := db.First(&link, link.ID).Error; err != nil || link.UserID != nil {
		t.Errorf("download link should be kept and detached: err=%v user=%v", err, link.UserID)
	}
	db.Model(&database.Team{}).Count(&n)
	if n != 1 {
		t.Errorf("team must survive its member's deletion, got %d", n)
	}
	db.Model(&database.UserTeam{}).Where("team_id = ?", team.ID).Count(&n)
	if n != 1 {
		t.Errorf("the other member must stay in the team, got %d membership(s)", n)
	}

	if rec := deleteUserRequest(h, strconv.FormatUint(uint64(user.ID), 10)); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete: expected 404, got %d", rec.Code)
	}
}

func TestNormalizeModelList(t *testing.T) {
	if got := normalizeModelList(" Claude-Mythos-* ,, claude-fable-*,claude-mythos-*  "); got != "claude-mythos-*,claude-fable-*" {
		t.Fatalf("got %q", got)
	}
	if got := normalizeModelList(" , "); got != "" {
		t.Fatalf("got %q", got)
	}
}
