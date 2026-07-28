package utils

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// RespondWithJSON writes data as a JSON response body with the given status code.
func RespondWithJSON(w http.ResponseWriter, statusCode int, data interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(statusCode)
	if data != nil {
		if err := json.NewEncoder(w).Encode(data); err != nil {
			slog.Error("failed to encode response to json", "error", err)
		}
	}
}
