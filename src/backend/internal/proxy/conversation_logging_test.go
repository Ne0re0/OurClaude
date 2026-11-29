package proxy

import (
	"path/filepath"
	"testing"

	"claude-proxy/internal/database"
)

func TestParseAndLogUsageCapturesImageOnlyPrompt(t *testing.T) {
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "log.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	messages := `[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}}]}]`
	response := []byte(`{"model":"claude-test","usage":{"input_tokens":0,"output_tokens":0},"content":[]}`)
	parseAndLogUsage(response, "", false, 1, 2, "/messages", 200, 1, 0, messages, db, nil, nil, nil)
	var conversation database.ConversationLog
	if err := db.First(&conversation).Error; err != nil {
		t.Fatal(err)
	}
	if conversation.MessagesJSON != messages {
		t.Fatal("image prompt was not retained")
	}
	if conversation.UsageLogID == nil {
		t.Fatal("conversation is not linked to usage")
	}
}
