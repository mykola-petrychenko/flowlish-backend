package handlers

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"flowlishapi/internal/core/ports"
	"flowlishapi/internal/utils"
)

type MobileHandler struct {
	batchService ports.MobileBatchService
}

func NewMobileHandler(batchService ports.MobileBatchService) *MobileHandler {
	return &MobileHandler{batchService: batchService}
}

func (h *MobileHandler) GenerateBatch(w http.ResponseWriter, r *http.Request) {
	slog.Info("Received request to generate mobile batch")

	if r.Method != http.MethodPost {
		utils.RespondWithJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}

	var req ports.MobileBatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		slog.Warn("Failed to decode request body for mobile batch", "error", err, "remote_addr", r.RemoteAddr)
		utils.RespondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON body"})
		return
	}
	slog.Info("Request body decoded successfully", "level", req.Level)
	slog.Info("Nouns", "count", len(req.Nouns))
	slog.Info("Verbs", "count", len(req.Verbs))
	slog.Info("Adjectives", "count", len(req.Adjectives))
	slog.Info("Adverbs", "count", len(req.Adverbs))

	respBatch, err := h.batchService.GenerateMobileBatch(req)
	if err != nil {
		slog.Error("Service failed to generate mobile batch", "error", err, "level", req.Level)
		utils.RespondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal server error"})
		return
	}

	slog.Info("Successfully generated mobile batch", "level", req.Level, "word_count", len(respBatch.Words))
	utils.RespondWithJSON(w, http.StatusOK, respBatch)
}
