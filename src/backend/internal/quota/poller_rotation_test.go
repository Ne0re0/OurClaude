package quota

import (
	"reflect"
	"testing"

	"claude-proxy/internal/database"
)

func TestNextAccountBatchRotatesPastGlobalLimit(t *testing.T) {
	poller := &Poller{}
	accounts := make([]database.ClaudeAccount, 8)
	for i := range accounts {
		accounts[i].ID = uint(i + 1)
	}

	first := accountIDs(poller.nextAccountBatch(accounts, globalPollLimit))
	second := accountIDs(poller.nextAccountBatch(accounts, globalPollLimit))

	if want := []uint{1, 2, 3, 4, 5, 6}; !reflect.DeepEqual(first, want) {
		t.Fatalf("first batch = %v, want %v", first, want)
	}
	if want := []uint{7, 8, 1, 2, 3, 4}; !reflect.DeepEqual(second, want) {
		t.Fatalf("second batch = %v, want %v", second, want)
	}
}

func accountIDs(accounts []database.ClaudeAccount) []uint {
	ids := make([]uint, len(accounts))
	for i, account := range accounts {
		ids[i] = account.ID
	}
	return ids
}
