package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"

	"claude-proxy/internal/database"

	"github.com/go-chi/chi/v5"

	"gorm.io/gorm"
)

type TeamsHandler struct {
	db *gorm.DB
}

func NewTeamsHandler(db *gorm.DB) *TeamsHandler {
	return &TeamsHandler{db: db}
}

func (h *TeamsHandler) List(w http.ResponseWriter, r *http.Request) {
	var teams []database.Team
	h.db.Find(&teams)
	var counts []struct {
		TeamID uint
		N      int64
	}
	h.db.Model(&database.UserTeam{}).Select("team_id, COUNT(*) AS n").Group("team_id").Scan(&counts)
	byTeam := make(map[uint]int64, len(counts))
	for _, c := range counts {
		byTeam[c.TeamID] = c.N
	}
	for i := range teams {
		teams[i].MemberCount = byTeam[teams[i].ID]
	}
	writeJSON(w, http.StatusOK, teams)
}

func (h *TeamsHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}
	var team database.Team
	if err := h.db.First(&team, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("team not found"))
		return
	}
	h.db.Model(&database.UserTeam{}).Where("team_id = ?", team.ID).Count(&team.MemberCount)
	writeJSON(w, http.StatusOK, team)
}

func (h *TeamsHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name              string  `json:"name"`
		MonthlyBudgetUSD  float64 `json:"monthly_budget_usd"`
		MonthlyTokenQuota int     `json:"monthly_token_quota"`
		AllowedModels     string  `json:"allowed_models"`
		BlockedModels     string  `json:"blocked_models"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid request body"))
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, errResp("name is required"))
		return
	}
	team := database.Team{
		Name: req.Name, MonthlyBudgetUSD: req.MonthlyBudgetUSD, MonthlyTokenQuota: req.MonthlyTokenQuota,
		AllowedModels: normalizeModelList(req.AllowedModels), BlockedModels: normalizeModelList(req.BlockedModels),
	}
	if err := h.db.Create(&team).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to create team"))
		return
	}
	logAudit(h.db, r, "create_team", "team:"+req.Name, "")
	writeJSON(w, http.StatusCreated, team)
}

func (h *TeamsHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}
	var req struct {
		Name              string   `json:"name"`
		MonthlyBudgetUSD  *float64 `json:"monthly_budget_usd"`
		MonthlyTokenQuota *int     `json:"monthly_token_quota"`
		AllowedModels     *string  `json:"allowed_models"`
		BlockedModels     *string  `json:"blocked_models"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid request body"))
		return
	}
	updates := map[string]interface{}{}
	if req.Name != "" {
		updates["name"] = req.Name
	}
	if req.MonthlyBudgetUSD != nil {
		updates["monthly_budget_usd"] = *req.MonthlyBudgetUSD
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
	if len(updates) > 0 {
		if err := h.db.Model(&database.Team{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			writeJSON(w, http.StatusInternalServerError, errResp("failed to update team"))
			return
		}
	}
	var team database.Team
	if err := h.db.First(&team, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("team not found"))
		return
	}
	h.db.Model(&database.UserTeam{}).Where("team_id = ?", team.ID).Count(&team.MemberCount)
	logAudit(h.db, r, "update_team", "team:"+team.Name, "")
	writeJSON(w, http.StatusOK, team)
}

func (h *TeamsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}
	var team database.Team
	if err := h.db.First(&team, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("team not found"))
		return
	}
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("team_id = ?", id).Delete(&database.UserTeam{}).Error; err != nil {
			return err
		}
		return tx.Delete(&database.Team{}, id).Error
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to delete team"))
		return
	}
	logAudit(h.db, r, "delete_team", "team:"+team.Name, "")
	writeJSON(w, http.StatusOK, map[string]string{"message": "team deleted"})
}

// AddMembers adds the given users to the team; their other teams are kept.
func (h *TeamsHandler) AddMembers(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}
	var req struct {
		UserIDs []uint `json:"user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid request body"))
		return
	}
	if len(req.UserIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, errResp("user_ids is required"))
		return
	}
	var team database.Team
	if err := h.db.First(&team, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("team not found"))
		return
	}
	var found int64
	h.db.Model(&database.User{}).Where("id IN ?", req.UserIDs).Count(&found)
	if int(found) != len(uniqueIDs(req.UserIDs)) {
		writeJSON(w, http.StatusBadRequest, errResp("unknown user in user_ids"))
		return
	}
	err = h.db.Transaction(func(tx *gorm.DB) error {
		var existing []uint
		if err := tx.Model(&database.UserTeam{}).Where("team_id = ?", team.ID).Pluck("user_id", &existing).Error; err != nil {
			return err
		}
		already := uniqueIDs(existing)
		for userID := range uniqueIDs(req.UserIDs) {
			if _, ok := already[userID]; ok {
				continue
			}
			if err := tx.Create(&database.UserTeam{UserID: userID, TeamID: team.ID}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to add members"))
		return
	}
	h.db.Model(&database.UserTeam{}).Where("team_id = ?", team.ID).Count(&team.MemberCount)
	logAudit(h.db, r, "add_team_members", "team:"+team.Name, strconv.Itoa(len(req.UserIDs))+" user(s)")
	writeJSON(w, http.StatusOK, team)
}

// RemoveMember takes one user out of the team.
func (h *TeamsHandler) RemoveMember(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid id"))
		return
	}
	userID, err := strconv.ParseUint(chi.URLParam(r, "userId"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid user id"))
		return
	}
	var team database.Team
	if err := h.db.First(&team, id).Error; err != nil {
		writeJSON(w, http.StatusNotFound, errResp("team not found"))
		return
	}
	res := h.db.Where("user_id = ? AND team_id = ?", userID, id).Delete(&database.UserTeam{})
	if res.Error != nil {
		writeJSON(w, http.StatusInternalServerError, errResp("failed to remove member"))
		return
	}
	if res.RowsAffected == 0 {
		writeJSON(w, http.StatusNotFound, errResp("user is not a member of this team"))
		return
	}
	var user database.User
	h.db.Select("id", "name").First(&user, userID)
	h.db.Model(&database.UserTeam{}).Where("team_id = ?", team.ID).Count(&team.MemberCount)
	logAudit(h.db, r, "remove_team_member", "team:"+team.Name, "user:"+user.Name)
	writeJSON(w, http.StatusOK, team)
}

func uniqueIDs(ids []uint) map[uint]struct{} {
	set := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}
