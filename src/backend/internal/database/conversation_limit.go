package database

import (
	"fmt"
	"sync"

	"gorm.io/gorm"
)

var conversationLimitMu sync.Mutex
var conversationSizes = make(map[*gorm.DB]int64)

// SaveConversation stores a conversation and removes the oldest entries when a
// positive size limit is configured. The limit applies to prompt and response
// content, not usage records or SQLite file allocation.
func SaveConversation(db *gorm.DB, entry *ConversationLog, maxMB int) error {
	conversationLimitMu.Lock()
	defer conversationLimitMu.Unlock()
	if err := db.Create(entry).Error; err != nil {
		return err
	}
	if maxMB <= 0 {
		delete(conversationSizes, db)
		return nil
	}
	if size, known := conversationSizes[db]; known {
		conversationSizes[db] = size + int64(len(entry.MessagesJSON)+len(entry.ResponseText))
	}
	return trimConversationLogs(db, maxMB, false)
}

// TrimConversationLogs applies a changed limit to existing entries immediately.
func TrimConversationLogs(db *gorm.DB, maxMB int) error {
	conversationLimitMu.Lock()
	defer conversationLimitMu.Unlock()
	return trimConversationLogs(db, maxMB, true)
}

func trimConversationLogs(db *gorm.DB, maxMB int, recount bool) error {
	if maxMB <= 0 {
		delete(conversationSizes, db)
		return nil
	}
	length := "length(CAST(messages_json AS BLOB)) + length(CAST(response_text AS BLOB))"
	if db.Dialector.Name() == "postgres" || db.Dialector.Name() == "mysql" {
		length = "octet_length(messages_json) + octet_length(response_text)"
	}
	total, known := conversationSizes[db]
	if recount || !known {
		if err := db.Model(&ConversationLog{}).Select("COALESCE(SUM(" + length + "), 0)").Scan(&total).Error; err != nil {
			return fmt.Errorf("measure conversation logs: %w", err)
		}
		conversationSizes[db] = total
	}
	limit := int64(maxMB) * 1024 * 1024
	for total > limit {
		var oldest []struct {
			ID   uint
			Size int64
		}
		if err := db.Model(&ConversationLog{}).Select("id, " + length + " AS size").Order("created_at ASC, id ASC").Limit(500).Scan(&oldest).Error; err != nil {
			return fmt.Errorf("find oldest conversation log: %w", err)
		}
		if len(oldest) == 0 {
			break
		}
		ids := make([]uint, 0, len(oldest))
		for _, row := range oldest {
			if total <= limit {
				break
			}
			ids = append(ids, row.ID)
			total -= row.Size
		}
		if err := db.Where("id IN ?", ids).Delete(&ConversationLog{}).Error; err != nil {
			return fmt.Errorf("delete oldest conversation log: %w", err)
		}
		conversationSizes[db] = total
	}
	return nil
}
