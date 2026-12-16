package database

import (
	"path/filepath"
	"testing"
)

func TestMigrateLegacyUserTeams(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := New("sqlite", path, "")
	if err != nil {
		t.Fatal(err)
	}
	// Fresh databases never had the column: the migration is a no-op.
	if db.Migrator().HasColumn(&User{}, "team_id") {
		t.Fatal("a fresh schema should not have users.team_id")
	}

	// Rebuild what an older version left behind: users.team_id filled in.
	if err := db.Exec("ALTER TABLE users ADD COLUMN team_id integer").Error; err != nil {
		t.Fatal(err)
	}
	for _, team := range []Team{{ID: 1, Name: "one"}, {ID: 2, Name: "two"}} {
		if err := db.Create(&team).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []User{{ID: 1, Name: "in-one", APIToken: "t1"}, {ID: 2, Name: "in-two", APIToken: "t2"}, {ID: 3, Name: "none", APIToken: "t3"}, {ID: 4, Name: "dangling", APIToken: "t4"}} {
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
	}
	for userID, teamID := range map[int]int{1: 1, 2: 2, 4: 99} {
		if err := db.Exec("UPDATE users SET team_id = ? WHERE id = ?", teamID, userID).Error; err != nil {
			t.Fatal(err)
		}
	}
	// User 1 was already added to its team by hand: no duplicate must appear.
	if err := db.Create(&UserTeam{UserID: 1, TeamID: 1}).Error; err != nil {
		t.Fatal(err)
	}

	check := func(step string) {
		t.Helper()
		var rows []UserTeam
		if err := db.Order("user_id, team_id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].UserID != 1 || rows[0].TeamID != 1 || rows[1].UserID != 2 || rows[1].TeamID != 2 {
			t.Fatalf("%s: unexpected memberships: %+v", step, rows)
		}
		var left int64
		if err := db.Raw("SELECT COUNT(*) FROM users WHERE team_id IS NOT NULL").Scan(&left).Error; err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Fatalf("%s: %d user(s) still carry the legacy team_id", step, left)
		}
	}

	if err := migrateLegacyUserTeams(db); err != nil {
		t.Fatal(err)
	}
	check("first run")

	// A member removed afterwards must not come back on the next start.
	if err := db.Where("user_id = ? AND team_id = ?", 2, 2).Delete(&UserTeam{}).Error; err != nil {
		t.Fatal(err)
	}
	reopened, err := New("sqlite", path, "")
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	reopened.Model(&UserTeam{}).Count(&n)
	if n != 1 {
		t.Fatalf("after restart: got %d membership(s), want 1 (removed member came back?)", n)
	}

	var user User
	if err := reopened.Preload("Teams").First(&user, 1).Error; err != nil {
		t.Fatal(err)
	}
	if len(user.Teams) != 1 || user.Teams[0].Name != "one" {
		t.Fatalf("user 1 teams: %+v", user.Teams)
	}
}
