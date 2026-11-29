package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"claude-proxy/internal/database"

	"claude-proxy/internal/settings"

	"gorm.io/gorm"
)

type SettingsHandler struct {
	db  *gorm.DB
	svc *settings.Service
}

func NewSettingsHandler(db *gorm.DB, svc *settings.Service) *SettingsHandler {
	return &SettingsHandler{db: db, svc: svc}
}

// GET /api/admin/settings — returns all editable runtime settings
func (h *SettingsHandler) List(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.svc.All())
}

// PUT /api/admin/settings — updates one or more settings
func (h *SettingsHandler) Update(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errResp("invalid request body"))
		return
	}

	// Only allow known keys
	allowed := map[string]bool{
		"system_prompt_inject":   true,
		"prompt_cache_inject":    true,
		"response_cache_ttl":     true,
		"user_max_rpm":           true,
		"quota_poll_interval":    true,
		"prompt_logging_enabled": true,
		"prompt_log_max_mb":      true,
	}

	for k, v := range req {
		if !allowed[k] {
			continue
		}
		if k == "prompt_logging_enabled" && v != "true" && v != "false" {
			writeJSON(w, http.StatusBadRequest, errResp("prompt_logging_enabled must be true or false"))
			return
		}
		if k == "prompt_log_max_mb" {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || n < 0 || n > 1000000 {
				writeJSON(w, http.StatusBadRequest, errResp("prompt_log_max_mb must be between 0 and 1000000"))
				return
			}
			v = strconv.Itoa(n)
		}
		if err := h.svc.Set(k, v); err != nil {
			writeJSON(w, http.StatusInternalServerError, errResp("failed to update setting: "+k))
			return
		}
	}
	if _, changed := req["prompt_log_max_mb"]; changed {
		if err := database.TrimConversationLogs(h.db, h.svc.GetInt("prompt_log_max_mb")); err != nil {
			writeJSON(w, http.StatusInternalServerError, errResp("failed to trim conversation logs"))
			return
		}
	}

	logAudit(h.db, r, "update_settings", "settings", "")
	writeJSON(w, http.StatusOK, h.svc.All())
}
