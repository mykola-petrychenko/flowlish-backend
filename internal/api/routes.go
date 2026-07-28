package api

import (
	"net/http"

	"flowlishapi/internal/api/handlers"
	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"
	"flowlishapi/internal/utils"
)

// SetupRoutes builds the HTTP mux for the API server.
func SetupRoutes(dictSvc ports.DictionaryService, batchSvc ports.MobileBatchService) *http.ServeMux {
	mux := http.NewServeMux()

	mobileHandler := handlers.NewMobileHandler(batchSvc)
	mux.HandleFunc("/api/mobile/batch", mobileHandler.GenerateBatch)

	mux.HandleFunc("/debug/cache", func(w http.ResponseWriter, r *http.Request) {
		fullCacheDump := make(map[string]map[string]interface{})

		for _, level := range domain.AllLevels {
			levelCache, ok := dictSvc.GetLevelCache(level)
			if !ok {
				continue
			}

			levelCache.Mu.RLock()

			levelData := make(map[string]interface{})

			if levelCache.Words != nil {
				wordCounts := make(map[string]int)
				for pos, words := range levelCache.Words {
					wordCounts[pos.String()] = len(words)
				}
				levelData["wordCounts"] = wordCounts
			}

			if levelCache.ValidCandidates != nil {
				candidateCounts := make(map[string]int)
				for pos, candidates := range levelCache.ValidCandidates {
					candidateCounts[pos.String()] = len(candidates)
				}
				levelData["validCandidateCounts"] = candidateCounts
			}

			levelCache.Mu.RUnlock()

			fullCacheDump[level.String()] = levelData
		}

		utils.RespondWithJSON(w, http.StatusOK, fullCacheDump)
	})

	return mux
}
