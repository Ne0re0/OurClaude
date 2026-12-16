package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"claude-proxy/internal/database"
	"claude-proxy/internal/middleware"
	"claude-proxy/internal/proxy"
	"claude-proxy/internal/weeklyshare"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type UsersHandler struct {
	db *gorm.DB
}

func NewUsersHandler(db *gorm.DB) *UsersHandler {
	return &UsersHandler{db: db}
}

func (h *UsersHandler) List(w http.ResponseWriter, r *http.Request) {
	var users []database.User
	if err := h.db.Preload("Pools").Preload("Teams").Find(&users).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to fetch users"))
		return
	}
	if middleware.IsViewer(r.Context()) {
		for i := range users {
			users[i].APIToken = ""
		}
	}
	writeJSON(w, http.StatusOK, users)
}

func (h *UsersHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name              string     `json:"name"`
		PoolIDs           []uint     `json:"pool_ids"`
		TeamIDs           []uint     `json:"team_ids"`
		TokenExpiresAt    *time.Time `json:"token_expires_at"`
		DailyTokenQuota   int        `json:"daily_token_quota"`
		MonthlyTokenQuota int        `json:"monthly_token_quota"`
		AllowedModels     string     `json:"allowed_models"`
		BlockedModels     string     `json:"blocked_models"`
		IPWhitelist       string     `json:"ip_whitelist"`
		MonthlyBudgetUSD  float64    `json:"monthly_budget_usd"`
		WeeklySharePct    int        `json:"weekly_share_pct"`
		ExtraHeaders      string     `json:"extra_headers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid request body"))
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, errResp("name is required"))
		return
	}

	if !teamsExist(h.db, req.TeamIDs) {
		writeJSON(w, http.StatusBadRequest, errResp("unknown team in team_ids"))
		return
	}
	if req.WeeklySharePct < 0 || req.WeeklySharePct > 100 {
		writeJSON(w, http.StatusBadRequest, errResp("weekly_share_pct must be between 0 and 100"))
		return
	}

	token := "sk-proxy-" + strings.ReplaceAll(uuid.New().String(), "-", "")

	user := database.User{
		Name:              req.Name,
		APIToken:          token,
		Active:            true,
		TokenExpiresAt:    req.TokenExpiresAt,
		DailyTokenQuota:   req.DailyTokenQuota,
		MonthlyTokenQuota: req.MonthlyTokenQuota,
		AllowedModels:     normalizeModelList(req.AllowedModels),
		BlockedModels:     normalizeModelList(req.BlockedModels),
		IPWhitelist:       req.IPWhitelist,
		MonthlyBudgetUSD:  req.MonthlyBudgetUSD,
		WeeklySharePct:    req.WeeklySharePct,
		ExtraHeaders:      req.ExtraHeaders,
	}

	if err := h.db.Create(&user).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to create user"))
		return
	}

	// Sync user_pools and user_teams join tables
	syncUserPools(h.db, user.ID, req.PoolIDs)
	if err := syncUserTeams(h.db, user.ID, req.TeamIDs); err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to set teams"))
		return
	}

	h.db.Preload("Pools").Preload("Teams").First(&user, user.ID)
	logAudit(h.db, r, "create_user", "user:"+req.Name, "")
	writeJSON(w, http.StatusCreated, user)
}

func (h *UsersHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}

	var user database.User
	if err := h.db.Preload("Pools").Preload("Teams").First(&user, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("user not found"))
		return
	}
	if middleware.IsViewer(r.Context()) {
		user.APIToken = ""
	}
	writeJSON(w, http.StatusOK, user)
}

func (h *UsersHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}

	var req struct {
		Name              string   `json:"name"`
		PoolIDs           *[]uint  `json:"pool_ids"`
		TeamIDs           *[]uint  `json:"team_ids"` // absent = unchanged, [] = leave every team
		Active            *bool    `json:"active"`
		TokenExpiresAt    *string  `json:"token_expires_at"` // ISO string or null
		DailyTokenQuota   *int     `json:"daily_token_quota"`
		MonthlyTokenQuota *int     `json:"monthly_token_quota"`
		AllowedModels     *string  `json:"allowed_models"`
		BlockedModels     *string  `json:"blocked_models"`
		IPWhitelist       *string  `json:"ip_whitelist"`
		MonthlyBudgetUSD  *float64 `json:"monthly_budget_usd"`
		WeeklySharePct    *int     `json:"weekly_share_pct"`
		ExtraHeaders      *string  `json:"extra_headers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid request body"))
		return
	}

	var user database.User
	if err := h.db.First(&user, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("user not found"))
		return
	}

	updates := map[string]interface{}{}
	if req.Name != "" {
		updates["name"] = req.Name
	}
	if req.Active != nil {
		updates["active"] = *req.Active
	}
	if req.TokenExpiresAt != nil {
		if *req.TokenExpiresAt == "" {
			updates["token_expires_at"] = nil
		} else {
			t, err := time.Parse(time.RFC3339, *req.TokenExpiresAt)
			if err == nil {
				updates["token_expires_at"] = t
			}
		}
	}
	if req.DailyTokenQuota != nil {
		updates["daily_token_quota"] = *req.DailyTokenQuota
	}
	if req.MonthlyTokenQuota != nil {
		updates["monthly_token_quota"] = *req.MonthlyTokenQuota
	}
	if req.AllowedModels != nil {
		updates["allowed_models"] = normalizeModelList(*req.AllowedModels)
	}
	if req.BlockedModels != nil {
		updates["blocked_models"] = normalizeModelList(*req.BlockedModels)
	}
	if req.IPWhitelist != nil {
		updates["ip_whitelist"] = *req.IPWhitelist
	}
	if req.MonthlyBudgetUSD != nil {
		updates["monthly_budget_usd"] = *req.MonthlyBudgetUSD
	}
	if req.WeeklySharePct != nil {
		if *req.WeeklySharePct < 0 || *req.WeeklySharePct > 100 {
			writeJSON(w, http.StatusBadRequest, errResp("weekly_share_pct must be between 0 and 100"))
			return
		}
		updates["weekly_share_pct"] = *req.WeeklySharePct
	}
	if req.ExtraHeaders != nil {
		updates["extra_headers"] = *req.ExtraHeaders
	}
	if req.TeamIDs != nil && !teamsExist(h.db, *req.TeamIDs) {
		writeJSON(w, http.StatusBadRequest, errResp("unknown team in team_ids"))
		return
	}

	if len(updates) > 0 {
		if err := h.db.Model(&user).Updates(updates).Error; err != nil {
			writeJSON(w, http.StatusInternalServerError, errResp("failed to update user"))
			return
		}
	}

	// Sync user_pools if pool_ids was provided
	if req.PoolIDs != nil {
		syncUserPools(h.db, id, *req.PoolIDs)
	}
	if req.TeamIDs != nil {
		if err := syncUserTeams(h.db, id, *req.TeamIDs); err != nil {
			writeJSON(w, http.StatusInternalServerError, errResp("failed to set teams"))
			return
		}
	}

	h.db.Preload("Pools").Preload("Teams").First(&user, id)
	logAudit(h.db, r, "update_user", "user:"+user.Name, "")
	writeJSON(w, http.StatusOK, user)
}

func (h *UsersHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}

	var user database.User
	if err := h.db.First(&user, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("user not found"))
		return
	}

	if err := deleteUser(h.db, id); err != nil {
		log.Printf("admin: failed to delete user %d: %v", id, err)
		writeJSON(w, http.StatusInternalServerError, errResp("failed to delete user"))
		return
	}

	logAudit(h.db, r, "delete_user", "user:"+user.Name, "")
	writeJSON(w, http.StatusOK, map[string]string{"message": "user deleted"})
}

func (h *UsersHandler) RotateToken(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}

	token := "sk-proxy-" + strings.ReplaceAll(uuid.New().String(), "-", "")

	if err := h.db.Model(&database.User{}).Where("id = ?", id).
		Update("api_token", token).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to rotate token"))
		return
	}
	// Setup links hand out the current token, so they must die with the old one.
	h.db.Where("user_id = ?", id).Delete(&database.SetupToken{})

	logAudit(h.db, r, "rotate_token", "user:"+strconv.Itoa(int(id)), "")
	writeJSON(w, http.StatusOK, map[string]string{"api_token": token})
}

// GenerateSetupLink creates a 48h setup link for an existing user.
// POST /api/admin/users/{id}/setup-link
func (h *UsersHandler) GenerateSetupLink(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}
	var user database.User
	if err := h.db.First(&user, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("user not found"))
		return
	}
	url, err := createSetupLink(h.db, user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to create setup link"))
		return
	}
	logAudit(h.db, r, "generate_setup_link", "user:"+user.Name, "")
	writeJSON(w, http.StatusCreated, map[string]string{"url": url})
}

// createSetupLink creates a 48h setup token for userID and returns its /setup/{token} page path.
func createSetupLink(db *gorm.DB, userID uint) (string, error) {
	token := strings.ReplaceAll(uuid.New().String(), "-", "") +
		strings.ReplaceAll(uuid.New().String(), "-", "")
	setup := database.SetupToken{
		Token:     token,
		UserID:    userID,
		ExpiresAt: time.Now().Add(48 * time.Hour),
	}
	if err := db.Create(&setup).Error; err != nil {
		return "", err
	}
	return "/setup/" + token, nil
}

// SetupLinkFetch returns user info and pre-auth download links for a valid setup token.
// GET /api/setup/{token} — public
func (h *UsersHandler) SetupLinkFetch(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	var setup database.SetupToken
	if err := h.db.Where("token = ? AND expires_at > ?", token, time.Now()).
		First(&setup).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("setup link not found or expired"))
		return
	}
	var user database.User
	if err := h.db.Preload("Pools").First(&user, setup.UserID).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("user not found"))
		return
	}
	// Unlimited downloads for setup links so user can install on multiple machines
	downloadLinks := CreateLinksForUser(h.db, user.ID, 0)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"name":           user.Name,
		"api_token":      user.APIToken,
		"pools":          user.Pools,
		"download_links": downloadLinks,
	})
}

// deleteUser removes a user together with everything that references it. Rows
// in these tables carry a foreign key to users, so on MySQL/Postgres the user
// row cannot go while they exist; accounts and download links the user merely
// owned are kept and detached.
func deleteUser(db *gorm.DB, id uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, owned := range []any{
			&database.UserPool{},
			&database.UserTeam{},
			&database.SetupToken{},
			&database.UserBinaryDownload{},
			&database.ConversationLog{},
			&database.UsageLog{},
		} {
			if err := tx.Where("user_id = ?", id).Delete(owned).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&database.DownloadLink{}).Where("user_id = ?", id).Update("user_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Model(&database.ClaudeAccount{}).Where("owner_user_id = ?", id).Update("owner_user_id", nil).Error; err != nil {
			return err
		}
		return tx.Delete(&database.User{}, id).Error
	})
}

// normalizeModelList tidies a comma-separated model list: trimmed, lower-cased,
// without blanks or duplicates.
func normalizeModelList(list string) string {
	seen := make(map[string]bool)
	var models []string
	for _, m := range strings.Split(list, ",") {
		if m = strings.ToLower(strings.TrimSpace(m)); m != "" && !seen[m] {
			seen[m] = true
			models = append(models, m)
		}
	}
	return strings.Join(models, ",")
}

// teamsExist reports whether every given team ID exists.
func teamsExist(db *gorm.DB, teamIDs []uint) bool {
	if len(teamIDs) == 0 {
		return true
	}
	var found int64
	db.Model(&database.Team{}).Where("id IN ?", teamIDs).Count(&found)
	return int(found) == len(uniqueIDs(teamIDs))
}

// syncUserTeams replaces the user's team memberships with the given teams.
func syncUserTeams(db *gorm.DB, userID uint, teamIDs []uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&database.UserTeam{}).Error; err != nil {
			return err
		}
		for teamID := range uniqueIDs(teamIDs) {
			if err := tx.Create(&database.UserTeam{UserID: userID, TeamID: teamID}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// syncUserPools replaces all user_pools entries for userID with the given poolIDs.
func syncUserPools(db *gorm.DB, userID uint, poolIDs []uint) {
	db.Where("user_id = ?", userID).Delete(&database.UserPool{})
	for _, pid := range poolIDs {
		db.Create(&database.UserPool{UserID: userID, PoolID: pid})
	}
}

func parseID(r *http.Request) (uint, error) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		return 0, err
	}
	return uint(id), nil
}

// GetStats returns today/week/total usage stats + owned Claude accounts for a user.
func (h *UsersHandler) GetStats(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}

	var user database.User
	if err := h.db.First(&user, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("user not found"))
		return
	}

	now := time.Now().UTC()
	todayStart := now.Truncate(24 * time.Hour)
	weekStart := now.AddDate(0, 0, -6).Truncate(24 * time.Hour)

	type period struct {
		Requests     int64 `json:"requests"`
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	}

	queryPeriod := func(since time.Time) period {
		var p period
		h.db.Model(&database.UsageLog{}).
			Where("user_id = ? AND created_at >= ?", id, since).
			Select("COUNT(*) as requests, COALESCE(SUM(input_tokens),0) as input_tokens, COALESCE(SUM(output_tokens),0) as output_tokens").
			Row().Scan(&p.Requests, &p.InputTokens, &p.OutputTokens)
		return p
	}

	var accounts []database.ClaudeAccount
	h.db.Where("owner_user_id = ?", id).Find(&accounts)

	// Standing against the weekly share on each account the user can reach;
	// computed even without a limit so the admin can see it before setting one.
	var poolIDs []uint
	h.db.Table("user_pools").Where("user_id = ?", id).Pluck("pool_id", &poolIDs)
	shares := []weeklyshare.AccountShare{}
	if accountIDs, err := weeklyshare.AccountIDsInPools(h.db, poolIDs); err == nil {
		if computed, err := weeklyshare.ForUser(h.db, id, accountIDs, proxy.EstimateCostRow, time.Now()); err == nil {
			shares = computed
		}
	}

	// The caps this user inherits from their teams, with the standing that
	// counts against each (their own usage when split, the whole team's otherwise).
	type teamShare struct {
		weeklyshare.Rule
		Shares []weeklyshare.AccountShare `json:"shares"`
	}
	teamShares := []teamShare{}
	if rules, err := weeklyshare.RulesFor(h.db, &user); err == nil {
		accountIDs, _ := weeklyshare.AccountIDsInPools(h.db, poolIDs)
		for _, rule := range rules {
			if rule.TeamID == 0 {
				continue
			}
			if computed, err := weeklyshare.ForUsers(h.db, rule.Group, accountIDs, proxy.EstimateCostRow, time.Now()); err == nil {
				teamShares = append(teamShares, teamShare{Rule: rule, Shares: computed})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"today":            queryPeriod(todayStart),
		"week":             queryPeriod(weekStart),
		"accounts":         accounts,
		"weekly_share_pct": user.WeeklySharePct,
		"weekly_share":     shares,
		"team_shares":      teamShares,
	})
}
