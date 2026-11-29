package handlers

import (
	"path/filepath"
	"testing"

	"claude-proxy/internal/database"
)

func TestAttachConversationIDsOnlyWhenStored(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "stats.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	id := uint(12)
	if err := db.Create(&database.ConversationLog{UserID: 1, UsageLogID: &id, MessagesJSON: `[]`}).Error; err != nil {
		t.Fatal(err)
	}
	logs := []database.UsageLog{{ID: 11}, {ID: 12}}
	attachConversationIDs(db, logs)
	if logs[0].ConversationID != nil || logs[1].ConversationID == nil {
		t.Fatalf("unexpected IDs: %#v", logs)
	}
}
