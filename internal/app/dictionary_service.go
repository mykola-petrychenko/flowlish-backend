package app

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"
)

// DictionaryServiceImpl caches the dictionary in memory, grouped by level and part of speech.
type DictionaryServiceImpl struct {
	repo  ports.DictionaryRepository
	cache map[domain.Level]*ports.LevelCache
	mu    sync.RWMutex
}

func NewDictionaryService(repo ports.DictionaryRepository) ports.DictionaryService {
	return &DictionaryServiceImpl{
		repo:  repo,
		cache: make(map[domain.Level]*ports.LevelCache),
	}
}

func (s *DictionaryServiceImpl) LoadData(ctx context.Context) error {
	slog.Info("Starting to load all dictionary data from repository into memory cache...")
	totalWordsLoaded := 0
	totalSenses := 0
	totalValidCandidates := 0

	newCache := make(map[domain.Level]*ports.LevelCache)

	for _, lvl := range domain.AllLevels {
		slog.Info("Loading data for level...", "level", lvl)

		words, err := s.repo.GetWordsByLevel(ctx, lvl.String())
		if err != nil {
			return fmt.Errorf("could not load data for level %s: %w", lvl, err)
		}

		posMap := make(map[domain.PartOfSpeech][]*domain.Word)
		validCandidatesMap := make(map[domain.PartOfSpeech][]*ports.ValidCandidate)

		for _, word := range words {
			posMap[word.PartOfSpeech] = append(posMap[word.PartOfSpeech], word)
			totalSenses += len(word.Senses)

			for i := range word.Senses {
				sense := &word.Senses[i]

				if len(sense.GeneratedContents) > 0 {
					candidate := &ports.ValidCandidate{
						Hash:  sense.Hash,
						Pos:   word.PartOfSpeech,
						Word:  word,
						Sense: sense,
					}
					validCandidatesMap[word.PartOfSpeech] = append(validCandidatesMap[word.PartOfSpeech], candidate)
					totalValidCandidates++
				}
			}
		}

		newCache[lvl] = &ports.LevelCache{Words: posMap, ValidCandidates: validCandidatesMap}
		totalWordsLoaded += len(words)

		slog.Info("Data loaded for level", "level", lvl, "word_count", len(words))
	}

	s.mu.Lock()
	s.cache = newCache
	s.mu.Unlock()

	slog.Info("All dictionary data loaded and cached successfully",
		"total_words_loaded", totalWordsLoaded,
		"total_senses", totalSenses,
		"levels_count", len(domain.AllLevels))
	return nil
}

func (s *DictionaryServiceImpl) GetLevelCache(level domain.Level) (*ports.LevelCache, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	levelCache, ok := s.cache[level]
	return levelCache, ok
}
