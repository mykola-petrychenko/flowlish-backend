package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"flowlishapi/internal/clients/deepseek"
	"flowlishapi/internal/config"
	"flowlishapi/internal/core/ports"
)

// ClassificationResult holds the outcome of classifying a single word.
type ClassificationResult struct {
	Entries []FinalWordEntry
	Word    string
	Error   error
}

const concurrencyLimit = 50

// RawWordData is a word entry read from data/raw_senses.json.
type RawWordData struct {
	Word         string   `json:"word"`
	PartOfSpeech string   `json:"part_of_speech"`
	Senses       []string `json:"senses"`
}

// FinalSense is a single definition attached to a FinalWordEntry.
type FinalSense struct {
	Definition string `json:"definition"`
}

// FinalWordEntry is a classified word entry written to data/generated_seed_words.json.
type FinalWordEntry struct {
	Level        string       `json:"level"`
	Word         string       `json:"word"`
	PartOfSpeech string       `json:"part_of_speech"`
	Senses       []FinalSense `json:"senses"`
}

func processWordAsync(
	ctx context.Context,
	client ports.DeepSeekClient,
	rawWord RawWordData,
	resultChan chan ClassificationResult,
	semaphore chan struct{},
) {
	semaphore <- struct{}{}
	defer func() { <-semaphore }()

	slog.Info(fmt.Sprintf("--- Processing word: %s (%s) ---", rawWord.Word, rawWord.PartOfSpeech))

	aiJSONResponse, err := client.ClassifySenses(ctx, rawWord.Word, rawWord.PartOfSpeech, rawWord.Senses)
	if err != nil {
		resultChan <- ClassificationResult{Word: rawWord.Word, Error: fmt.Errorf("failed to classify senses: %w", err)}
		return
	}

	var classifiedEntries []FinalWordEntry
	if err := json.Unmarshal([]byte(aiJSONResponse), &classifiedEntries); err != nil {
		resultChan <- ClassificationResult{Word: rawWord.Word, Error: fmt.Errorf("failed to unmarshal AI JSON response: %w (JSON: %s)", err, aiJSONResponse)}
		return
	}

	slog.Info("Successfully classified senses", "word", rawWord.Word, "entries_created", len(classifiedEntries))
	resultChan <- ClassificationResult{Entries: classifiedEntries, Word: rawWord.Word, Error: nil}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)

	cfg, err := config.LoadConfig()
	if err != nil {
		logger.Error("FATAL: failed to load configuration", "error", err)
		os.Exit(1)
	}
	workerCfg := cfg.GetWorkerConfig()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()

	aiClient, err := deepseek.NewClient(workerCfg)
	if err != nil {
		logger.Error("FATAL: failed to init DeepSeek client", "error", err)
		os.Exit(1)
	}
	logger.Info("DeepSeek client initialized.")

	rawFile := "data/raw_senses.json"
	fileBytes, err := os.ReadFile(rawFile)
	if err != nil {
		logger.Error("FATAL: failed to read raw_senses.json", "file", rawFile, "error", err)
		os.Exit(1)
	}

	var rawWords []RawWordData
	if err := json.Unmarshal(fileBytes, &rawWords); err != nil {
		logger.Error("FATAL: failed to unmarshal raw_senses.json", "error", err)
		os.Exit(1)
	}
	logger.Info("Successfully read and parsed raw_senses.json", "words_found", len(rawWords))

	resultChan := make(chan ClassificationResult, len(rawWords))
	semaphore := make(chan struct{}, concurrencyLimit)

	var wg sync.WaitGroup

	for _, rawWord := range rawWords {
		wg.Add(1)
		go func(word RawWordData) {
			defer wg.Done()
			processWordAsync(ctx, aiClient, word, resultChan, semaphore)
		}(rawWord)
	}

	go func() {
		wg.Wait()
		close(resultChan)
	}()

	allFinalEntries := make([]FinalWordEntry, 0)
	failedWords := 0

	for res := range resultChan {
		if res.Error != nil {
			logger.Error("Word classification failed", "word", res.Word, "error", res.Error)
			failedWords++
			continue
		}
		allFinalEntries = append(allFinalEntries, res.Entries...)
	}

	if failedWords > 0 {
		// Partial success is acceptable: keep the entries collected from words that succeeded.
		logger.Error("Processing completed with failures", "total_failures", failedWords)
	}

	outputFile := "data/generated_seed_words.json"
	finalBytes, err := json.MarshalIndent(allFinalEntries, "", "  ")
	if err != nil {
		logger.Error("FATAL: failed to marshal final JSON", "error", err)
		os.Exit(1)
	}

	if err := os.WriteFile(outputFile, finalBytes, 0644); err != nil {
		logger.Error("FATAL: failed to write final JSON file", "file", outputFile, "error", err)
		os.Exit(1)
	}

	logger.Info("--- Успіх! ---", "output_file", outputFile, "total_entries", len(allFinalEntries))
}
