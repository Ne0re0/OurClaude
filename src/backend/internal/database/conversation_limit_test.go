package database

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestConversationLimitRemovesOldestContent(t *testing.T) {
	db, err := New("sqlite", filepath.Join(t.TempDir(), "logs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		entry := &ConversationLog{UserID: 1, MessagesJSON: strings.Repeat("x", 600*1024), ResponseText: "ok"}
		if err := SaveConversation(db, entry, 1); err != nil {
			t.Fatal(err)
		}
	}
	var count int64
	db.Model(&ConversationLog{}).Count(&count)
	if count != 1 {
		t.Fatalf("got %d logs, want 1", count)
	}
	if err := TrimConversationLogs(db, 0); err != nil {
		t.Fatal(err)
	}
}
