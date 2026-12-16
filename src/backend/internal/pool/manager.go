package pool

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"claude-proxy/internal/crypto"
	"claude-proxy/internal/database"
	"claude-proxy/internal/oauth"
	"claude-proxy/internal/webhook"

	"gorm.io/gorm"
)

var ErrNoActiveAccounts = errors.New("no active accounts available in pool")

// WebhookDispatcher is a subset of webhook.Dispatcher to avoid tight coupling.
type WebhookDispatcher interface {
	Dispatch(event string, payload interface{})
}

type Manager struct {
	db         *gorm.DB
	oauth      *oauth.Refresher
	enc        *crypto.Encryptor
	webhooks   WebhookDispatcher // may be nil
	mu         sync.Mutex
	roundRobin map[uint]int
}

func New(db *gorm.DB, oauthRefresher *oauth.Refresher, enc *crypto.Encryptor, webhooks *webhook.Dispatcher) *Manager {
	return &Manager{
		db:         db,
		oauth:      oauthRefresher,
		enc:        enc,
		webhooks:   webhooks,
		roundRobin: make(map[uint]int),
	}
}

// StartHealthCheck periodically tests every account and marks unhealthy ones.
// It performs a lightweight HEAD/GET to the upstream to verify token validity.
func (m *Manager) StartHealthCheck(ctx context.Context, interval time.Duration, upstreamURL string) {
	if interval <= 0 {
		return
	}
	go func() {
		log.Printf("pool: health-check enabled (interval: %s)", interval)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var accounts []database.ClaudeAccount
				if err := m.db.Where("status = ?", "active").Find(&accounts).Error; err != nil {
					log.Printf("pool health-check: failed to list accounts: %v", err)
					continue
				}
				for _, acc := range accounts {
					if err := m.decryptAccount(&acc); err != nil {
						continue
					}
					// Test by calling the models list endpoint — cheap, no tokens consumed.
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstreamURL+"/v1/models", nil)
					if err != nil {
						continue
					}
					req.Header.Set("Authorization", "Bearer "+acc.AccessToken)
					client := &http.Client{Timeout: 10 * time.Second}
					resp, err := client.Do(req)
					if err != nil {
						m.MarkError(acc.ID, "health-check: "+err.Error())
						log.Printf("pool health-check: account %d error: %v", acc.ID, err)
						continue
					}
					resp.Body.Close()
					if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
						m.MarkError(acc.ID, "health-check: token invalid ("+http.StatusText(resp.StatusCode)+")")
						log.Printf("pool health-check: account %d invalid token (%d)", acc.ID, resp.StatusCode)
					} else if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
						log.Printf("pool health-check: account %d temporary error (%d)", acc.ID, resp.StatusCode)
					}
				}
			}
		}
	}()
}

// StartAutoReset launches a background goroutine that resets exhausted accounts
// in all pools every `interval`. Stops when ctx is cancelled.
func (m *Manager) StartAutoReset(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		return
	}
	go func() {
		log.Printf("pool: auto-reset enabled (interval: %s)", interval)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var pools []database.Pool
				if err := m.db.Find(&pools).Error; err != nil {
					log.Printf("pool auto-reset: failed to list pools: %v", err)
					continue
				}
				for _, p := range pools {
					if err := m.ResetPool(p.ID); err != nil {
						log.Printf("pool auto-reset: failed to reset pool %d: %v", p.ID, err)
					}
				}
				log.Printf("pool: auto-reset complete (%d pools)", len(pools))
			}
		}
	}()
}

// StartScheduledResets checks persisted one-time pool resets. A restart does not
// lose a schedule; overdue resets are executed on the next check.
func (m *Manager) StartScheduledResets(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		m.processScheduledResets(time.Now())
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.processScheduledResets(now)
			}
		}
	}()
}

func (m *Manager) processScheduledResets(now time.Time) {
	var pools []database.Pool
	if err := m.db.Where("scheduled_reset_at IS NOT NULL").Find(&pools).Error; err != nil {
		log.Printf("pool scheduled reset: failed to list pools: %v", err)
		return
	}
	for _, p := range pools {
		if p.ScheduledResetAt == nil {
			continue
		}
		if !now.Before(*p.ScheduledResetAt) {
			// Reset and clear the schedule atomically. A failed reset remains due
			// and will be retried on the next tick.
			err := m.db.Transaction(func(tx *gorm.DB) error {
				result := tx.Model(&database.Pool{}).
					Where("id = ? AND scheduled_reset_at = ?", p.ID, p.ScheduledResetAt).
					Updates(map[string]interface{}{"scheduled_reset_at": nil, "reset_reminder_sent": false})
				if result.Error != nil || result.RowsAffected == 0 {
					return result.Error
				}
				return tx.Model(&database.ClaudeAccount{}).
					Where("id IN (SELECT account_id FROM account_pools WHERE pool_id = ?) AND status = ?", p.ID, "exhausted").
					Updates(map[string]interface{}{"status": "active", "last_error": ""}).Error
			})
			if err != nil {
				log.Printf("pool scheduled reset: failed for pool %d: %v", p.ID, err)
			}
			continue
		}
		if p.ResetReminderSent || now.Before(p.ScheduledResetAt.Add(-5*time.Hour)) {
			continue
		}
		result := m.db.Model(&database.Pool{}).
			Where("id = ? AND scheduled_reset_at = ? AND reset_reminder_sent = ?", p.ID, p.ScheduledResetAt, false).
			Update("reset_reminder_sent", true)
		if result.Error != nil {
			log.Printf("pool scheduled reset: failed to mark reminder for pool %d: %v", p.ID, result.Error)
			continue
		}
		if result.RowsAffected > 0 && m.webhooks != nil {
			m.webhooks.Dispatch("pool.reset.reminder", map[string]interface{}{
				"pool_id": p.ID, "pool_name": p.Name,
				"reset_at": p.ScheduledResetAt.UTC().Format(time.RFC3339),
				"message":  "Pool reset is scheduled in less than 5 hours",
			})
		}
	}
}

// GetAccountForUser selects the best account across multiple pools.
// It picks the pool with the lowest total token usage today, then applies
// round-robin within that pool. Falls back to single-pool behaviour if only
// one pool is provided.
func (m *Manager) GetAccountForUser(poolIDs []uint) (*database.ClaudeAccount, error) {
	return m.GetAccountForUserExcluding(poolIDs, nil)
}

// GetAccountForUserExcluding selects the best account while skipping accounts
// already attempted for the current proxy request.
func (m *Manager) GetAccountForUserExcluding(poolIDs []uint, excluded map[uint]struct{}) (*database.ClaudeAccount, error) {
	return m.GetAccountForUserExcludingModel(poolIDs, excluded, "")
}

// GetAccountForUserExcludingModel restricts Mythos requests to accounts explicitly assigned that model.
func (m *Manager) GetAccountForUserExcludingModel(poolIDs []uint, excluded map[uint]struct{}, model string) (*database.ClaudeAccount, error) {
	if len(poolIDs) == 0 {
		return nil, ErrNoActiveAccounts
	}
	if len(poolIDs) == 1 {
		return m.GetAccountForPoolExcludingModel(poolIDs[0], excluded, model)
	}

	today := time.Now().UTC().Truncate(24 * time.Hour)
	type poolUsage struct {
		id    uint
		usage int64
	}
	pools := make([]poolUsage, 0, len(poolIDs))

	for _, pid := range poolIDs {
		var usage int64
		m.db.Model(&database.UsageLog{}).
			Joins("JOIN claude_accounts ON usage_logs.account_id = claude_accounts.id").
			Joins("JOIN account_pools ON account_pools.account_id = claude_accounts.id").
			Where("account_pools.pool_id = ? AND usage_logs.created_at >= ?", pid, today).
			Select("COALESCE(SUM(usage_logs.input_tokens + usage_logs.output_tokens), 0)").
			Row().Scan(&usage)
		pools = append(pools, poolUsage{id: pid, usage: usage})
	}

	sort.Slice(pools, func(i, j int) bool { return pools[i].usage < pools[j].usage })
	for _, candidate := range pools {
		account, err := m.GetAccountForPoolExcludingModel(candidate.id, excluded, model)
		if err == nil {
			return account, nil
		}
		if !errors.Is(err, ErrNoActiveAccounts) {
			return nil, err
		}
	}

	return nil, ErrNoActiveAccounts
}

// GetAccountForUserWithLinked prefers the accounts linked to the user's teams
// (active ones only, so an exhausted dedicated account hands over to the pools)
// and falls back to the user's pools.
func (m *Manager) GetAccountForUserWithLinked(poolIDs, linkedIDs []uint, excluded map[uint]struct{}, model string) (*database.ClaudeAccount, error) {
	if len(linkedIDs) > 0 {
		account, err := m.getLinkedAccount(linkedIDs, excluded, model)
		if err == nil {
			return account, nil
		}
		if !errors.Is(err, ErrNoActiveAccounts) {
			return nil, err
		}
	}
	return m.GetAccountForUserExcludingModel(poolIDs, excluded, model)
}

func (m *Manager) getLinkedAccount(ids []uint, excluded map[uint]struct{}, model string) (*database.ClaudeAccount, error) {
	var accounts []database.ClaudeAccount
	if err := m.db.Where("id IN ? AND status = ?", ids, "active").Find(&accounts).Error; err != nil {
		return nil, err
	}
	accounts = filterForModel(filterExcluded(accounts, excluded), model)
	if oauth := filterByTypeAndStatus(accounts, "oauth", "active"); len(oauth) > 0 {
		return m.scoredPick(oauth)
	}
	if keys := filterByTypeAndStatus(accounts, "apikey", "active"); len(keys) > 0 {
		return m.pickAndValidate(0, keys)
	}
	return nil, ErrNoActiveAccounts
}

// GetAccountForPool returns the next active account for the given pool.
// Priority: active OAuth → active API keys (fallback) → exhausted OAuth (last resort).
func (m *Manager) GetAccountForPool(poolID uint) (*database.ClaudeAccount, error) {
	return m.GetAccountForPoolExcluding(poolID, nil)
}

// GetAccountForPoolExcluding is GetAccountForPool with a per-request exclusion
// set, used to ensure a retry actually moves to another account.
func (m *Manager) GetAccountForPoolExcluding(poolID uint, excluded map[uint]struct{}) (*database.ClaudeAccount, error) {
	return m.GetAccountForPoolExcludingModel(poolID, excluded, "")
}

func (m *Manager) GetAccountForPoolExcludingModel(poolID uint, excluded map[uint]struct{}, model string) (*database.ClaudeAccount, error) {
	var accounts []database.ClaudeAccount
	if err := m.db.Joins("JOIN account_pools ON account_pools.account_id = claude_accounts.id").
		Where("account_pools.pool_id = ? AND claude_accounts.status != ?", poolID, "error").
		Find(&accounts).Error; err != nil {
		return nil, err
	}
	accounts = filterExcluded(accounts, excluded)
	accounts = filterForModel(accounts, model)

	// 1. Try active OAuth accounts first (scored pick: drain mode / reset-aware)
	oauthActive := filterByTypeAndStatus(accounts, "oauth", "active")
	if len(oauthActive) > 0 {
		return m.scoredPick(oauthActive)
	}

	// 2. Fallback: try enabled API keys
	apikeys := filterByTypeAndStatus(accounts, "apikey", "active")
	if len(apikeys) > 0 {
		return m.pickAndValidate(poolID, apikeys)
	}

	// 3. Last resort: exhausted OAuth accounts (don't mark error on failure)
	oauthExhausted := filterByTypeAndStatus(accounts, "oauth", "exhausted")
	if len(oauthExhausted) > 0 {
		return m.pickAndValidateSoft(poolID, oauthExhausted)
	}

	// 4. Final fallback: error OAuth accounts (try to recover)
	var errorAccounts []database.ClaudeAccount
	m.db.Joins("JOIN account_pools ON account_pools.account_id = claude_accounts.id").
		Where("account_pools.pool_id = ? AND claude_accounts.status = ? AND claude_accounts.account_type = ?", poolID, "error", "oauth").
		Find(&errorAccounts)
	errorAccounts = filterExcluded(errorAccounts, excluded)
	errorAccounts = filterForModel(errorAccounts, model)
	if len(errorAccounts) > 0 {
		return m.pickAndValidateSoft(poolID, errorAccounts)
	}

	return nil, ErrNoActiveAccounts
}

func (m *Manager) pickAndValidate(poolID uint, candidates []database.ClaudeAccount) (*database.ClaudeAccount, error) {
	m.mu.Lock()
	idx := m.roundRobin[poolID] % len(candidates)
	m.roundRobin[poolID] = (idx + 1) % len(candidates)
	account := candidates[idx]
	m.mu.Unlock()

	if err := m.decryptAccount(&account); err != nil {
		return nil, err
	}

	// Skip token refresh for API keys
	if account.AccountType != "apikey" {
		if err := m.oauth.EnsureValid(m.db, &account); err != nil {
			m.MarkError(account.ID, err.Error())
			return nil, err
		}
	}

	return &account, nil
}

// pickAndValidateSoft is like pickAndValidate but doesn't mark accounts as error on failure.
// Used for last-resort exhausted accounts to avoid permanently locking out the only account.
func (m *Manager) pickAndValidateSoft(poolID uint, candidates []database.ClaudeAccount) (*database.ClaudeAccount, error) {
	m.mu.Lock()
	idx := m.roundRobin[poolID] % len(candidates)
	m.roundRobin[poolID] = (idx + 1) % len(candidates)
	account := candidates[idx]
	m.mu.Unlock()

	if err := m.decryptAccount(&account); err != nil {
		return nil, err
	}

	if account.AccountType != "apikey" {
		if err := m.oauth.EnsureValid(m.db, &account); err != nil {
			// Don't mark error — just log and return the account as-is
			// It might still work with an expired token for some endpoints
			log.Printf("pool: soft validation failed for account %d, using anyway: %v", account.ID, err)
		}
	}

	return &account, nil
}

// scoredPick selects the best OAuth account based on quota data.
// Accounts closer to their 5-hour reset window with usage below 95% are
// prioritised so their remaining capacity is drained before the reset.
func (m *Manager) scoredPick(candidates []database.ClaudeAccount) (*database.ClaudeAccount, error) {
	type scored struct {
		account database.ClaudeAccount
		score   float64
	}

	var items []scored
	for _, acc := range candidates {
		var q database.AccountQuota
		score := 50.0 // default if no quota data
		if m.db.Where("account_id = ?", acc.ID).First(&q).Error == nil {
			if q.FiveHourAvailable {
				score = float64(q.FiveHourPct)
			} else if acc.SubscriptionLevel == "ultra" {
				score = float64(q.SevenDayPct)
			}
			// Drain mode: if reset is imminent and usage below 95%, prioritize it
			if q.FiveHourAvailable && q.FiveHourResets != "" {
				if t, err := time.Parse(time.RFC3339, q.FiveHourResets); err == nil {
					minutesUntilReset := time.Until(t).Minutes()
					if minutesUntilReset > 0 && minutesUntilReset < 30 && q.FiveHourPct < 95 {
						score *= 0.2 // Heavy bonus — drain this account first
					} else if minutesUntilReset > 0 && minutesUntilReset < 60 && q.FiveHourPct < 95 {
						score *= 0.5 // Moderate bonus
					}
				}
			}
		}
		items = append(items, scored{account: acc, score: score})
	}

	// Sort by score ascending (lowest = best candidate)
	sort.Slice(items, func(i, j int) bool { return items[i].score < items[j].score })

	// Try candidates in order until one validates successfully
	for _, item := range items {
		account := item.account
		if err := m.decryptAccount(&account); err != nil {
			continue
		}
		if err := m.oauth.EnsureValid(m.db, &account); err != nil {
			m.MarkError(account.ID, err.Error())
			continue
		}
		return &account, nil
	}

	return nil, ErrNoActiveAccounts
}

func (m *Manager) MarkExhausted(accountID uint) {
	m.db.Model(&database.ClaudeAccount{}).
		Where("id = ?", accountID).
		Updates(map[string]interface{}{"status": "exhausted"})

	if m.webhooks != nil {
		m.webhooks.Dispatch("account.exhausted", map[string]interface{}{
			"account_id": accountID,
		})
	}
}

func (m *Manager) MarkError(accountID uint, errMsg string) {
	m.db.Model(&database.ClaudeAccount{}).
		Where("id = ?", accountID).
		Updates(map[string]interface{}{
			"status":     "error",
			"last_error": errMsg,
		})

	if m.webhooks != nil {
		m.webhooks.Dispatch("account.error", map[string]interface{}{
			"account_id": accountID,
			"error":      errMsg,
		})
	}
}

func (m *Manager) ResetPool(poolID uint) error {
	return m.db.Model(&database.ClaudeAccount{}).
		Where("id IN (SELECT account_id FROM account_pools WHERE pool_id = ?) AND status = ?", poolID, "exhausted").
		Updates(map[string]interface{}{
			"status":     "active",
			"last_error": "",
		}).Error
}

func (m *Manager) ResetAccount(accountID uint) error {
	return m.db.Model(&database.ClaudeAccount{}).
		Where("id = ?", accountID).
		Updates(map[string]interface{}{
			"status":     "active",
			"last_error": "",
		}).Error
}

func (m *Manager) UpdateLastUsed(accountID uint) {
	now := time.Now()
	m.db.Model(&database.ClaudeAccount{}).
		Where("id = ?", accountID).
		Update("last_used_at", now)
}

func (m *Manager) decryptAccount(account *database.ClaudeAccount) error {
	access, err := m.enc.Decrypt(account.AccessToken)
	if err != nil {
		return err
	}
	refresh, err := m.enc.Decrypt(account.RefreshToken)
	if err != nil {
		return err
	}
	account.AccessToken = access
	account.RefreshToken = refresh
	return nil
}

func filterByStatus(accounts []database.ClaudeAccount, status string) []database.ClaudeAccount {
	var result []database.ClaudeAccount
	for _, a := range accounts {
		if a.Status == status {
			result = append(result, a)
		}
	}
	return result
}

func filterByTypeAndStatus(accounts []database.ClaudeAccount, accountType, status string) []database.ClaudeAccount {
	var result []database.ClaudeAccount
	for _, a := range accounts {
		t := a.AccountType
		if t == "" {
			t = "oauth"
		}
		if t == accountType && a.Status == status {
			result = append(result, a)
		}
	}
	return result
}

func filterExcluded(accounts []database.ClaudeAccount, excluded map[uint]struct{}) []database.ClaudeAccount {
	if len(excluded) == 0 {
		return accounts
	}
	result := make([]database.ClaudeAccount, 0, len(accounts))
	for _, account := range accounts {
		if _, skip := excluded[account.ID]; !skip {
			result = append(result, account)
		}
	}
	return result
}

func filterForModel(accounts []database.ClaudeAccount, model string) []database.ClaudeAccount {
	model = strings.ToLower(strings.TrimSpace(model))
	if idx := strings.IndexByte(model, '['); idx >= 0 {
		model = model[:idx]
	}
	if model != "claude-mythos-5-1" && model != "claude-mythos-5-2" {
		return accounts
	}
	result := make([]database.ClaudeAccount, 0, len(accounts))
	for _, account := range accounts {
		for _, enabled := range strings.Split(account.MythosModels, ",") {
			if strings.EqualFold(strings.TrimSpace(enabled), model) {
				result = append(result, account)
				break
			}
		}
	}
	return result
}
