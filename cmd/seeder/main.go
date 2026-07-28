package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"flowlishapi/internal/config"
	"flowlishapi/internal/core/domain"

	fs "flowlishapi/internal/storage/firestore"
	"flowlishapi/internal/storage/gcs"

	"cloud.google.com/go/firestore"

	"google.golang.org/api/iterator"
)

type firestoreSense struct {
	Definition        string                    `firestore:"definition"`
	GeneratedContents []domain.GeneratedContent `firestore:"generated_contents"`
}

type firestoreWord struct {
	Word         string           `firestore:"word"`
	PartOfSpeech string           `firestore:"part_of_speech"`
	Level        string           `firestore:"level"`
	Senses       []firestoreSense `firestore:"senses"`
}

type jsonWord struct {
	Level        string      `json:"level"`
	Word         string      `json:"word"`
	PartOfSpeech string      `json:"part_of_speech"`
	Senses       []jsonSense `json:"senses"`
}

type jsonSense struct {
	Definition string `json:"definition"`
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)

	cfg, err := config.LoadConfig()
	if err != nil {
		logger.Error("FATAL: failed to load configuration", "error", err)
		os.Exit(1)
	}
	seederCfg := cfg.GetSeederConfig()
	workerCfg := cfg.GetWorkerConfig()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	fsClient, err := fs.NewFirestoreClient(ctx, seederCfg.FirestoreDb, cfg.Environment, seederCfg.CredentialsFile)
	if err != nil {
		logger.Error("FATAL: failed to init firestore client", "error", err)
		os.Exit(1)
	}
	defer fsClient.Close()

	storageService, err := gcs.NewStorageService(ctx, workerCfg)
	if err != nil {
		logger.Error("FATAL: failed to init GCS client", "error", err)
		os.Exit(1)
	}

	logger.Info("Loading seed file (source of truth)...", "path", seederCfg.SeederJSONFile)
	jsonFile, err := os.Open(seederCfg.SeederJSONFile)
	if err != nil {
		logger.Error("FATAL: failed to open seed file", "path", seederCfg.SeederJSONFile, "error", err)
		os.Exit(1)
	}
	defer jsonFile.Close()

	byteValue, _ := io.ReadAll(jsonFile)
	var wordsToSeed []jsonWord
	if err := json.Unmarshal(byteValue, &wordsToSeed); err != nil {
		logger.Error("FATAL: failed to unmarshal seed JSON", "error", err)
		os.Exit(1)
	}

	sourceOfTruth := make(map[string]map[string]jsonWord)
	for _, jWord := range wordsToSeed {
		docID := fmt.Sprintf("%s_%s", strings.ToLower(jWord.Word), jWord.PartOfSpeech)
		if _, ok := sourceOfTruth[jWord.Level]; !ok {
			sourceOfTruth[jWord.Level] = make(map[string]jsonWord)
		}
		sourceOfTruth[jWord.Level][docID] = jWord
	}
	logger.Info("Source of truth map built", "words", len(wordsToSeed))

	logger.Info("Loading current state from Firestore...")
	currentState := make(map[string]map[string]firestoreWord)
	docRefs := make(map[string]map[string]*firestore.DocumentRef)

	for _, level := range domain.AllLevels {
		levelStr := level.String()
		currentState[levelStr] = make(map[string]firestoreWord)
		docRefs[levelStr] = make(map[string]*firestore.DocumentRef)

		iter := fsClient.Collection(levelStr).Documents(ctx)
		for {
			doc, err := iter.Next()
			if err == iterator.Done {
				break
			}
			if err != nil {
				logger.Error("Failed to iterate documents", "collection", levelStr, "error", err)
				break
			}

			var fsWord firestoreWord
			if err := doc.DataTo(&fsWord); err != nil {
				slog.Warn("Failed to map firestore document, skipping", "doc_id", doc.Ref.ID, "error", err)
				continue
			}
			currentState[levelStr][doc.Ref.ID] = fsWord
			docRefs[levelStr][doc.Ref.ID] = doc.Ref
		}
	}
	logger.Info("Current state loaded from Firestore.")

	logger.Info("Starting sync (Phase 1: Upsert/Add)...")
	//lint:ignore SA1019 WriteBatch is sufficient for this one-off sync job; not worth migrating to BulkWriter.
	batch := fsClient.Batch()
	totalAdded := 0
	totalUpdated := 0

	for levelStr, docMap := range sourceOfTruth {
		for docID, jWord := range docMap {

			if currentWord, ok := currentState[levelStr][docID]; ok {
				needsUpdate := false
				existingSenseDefs := make(map[string]bool)
				for _, s := range currentWord.Senses {
					existingSenseDefs[s.Definition] = true
				}

				for _, jSense := range jWord.Senses {
					if _, exists := existingSenseDefs[jSense.Definition]; !exists {
						newSense := firestoreSense{
							Definition:        jSense.Definition,
							GeneratedContents: make([]domain.GeneratedContent, 0),
						}
						currentWord.Senses = append(currentWord.Senses, newSense)
						needsUpdate = true
					}
				}

				if needsUpdate {
					logger.Info("Found new senses for existing word", "doc_id", docID)
					docRef := fsClient.Collection(levelStr).Doc(docID)
					batch.Set(docRef, currentWord)
					totalUpdated++
				}

			} else {
				fsSenses := make([]firestoreSense, len(jWord.Senses))
				for i, jSense := range jWord.Senses {
					fsSenses[i] = firestoreSense{
						Definition:        jSense.Definition,
						GeneratedContents: make([]domain.GeneratedContent, 0),
					}
				}
				fsWord := firestoreWord{
					Word:         jWord.Word,
					PartOfSpeech: jWord.PartOfSpeech,
					Level:        jWord.Level,
					Senses:       fsSenses,
				}
				docRef := fsClient.Collection(levelStr).Doc(docID)
				batch.Set(docRef, fsWord)
				totalAdded++
			}
		}
	}
	logger.Info("Sync Phase 1 complete", "new_words", totalAdded, "updated_words", totalUpdated)

	logger.Info("Starting sync (Phase 2: Delete orphans)...")
	totalDeleted := 0

	for levelStr, docMap := range currentState {
		for docID := range docMap {
			if _, ok := sourceOfTruth[levelStr][docID]; !ok {
				logger.Warn("Found orphaned document, scheduling for deletion", "level", levelStr, "doc_id", docID)

				gcsPrefix := fmt.Sprintf("audio/%s", docID)
				if err := storageService.DeleteAudioByPrefix(ctx, gcsPrefix); err != nil {
					// Stop immediately: a partial delete here would leave GCS and Firestore out of sync.
					logger.Error("FATAL: Failed to delete GCS files for orphan. Stopping sync.", "prefix", gcsPrefix, "error", err)
					os.Exit(1)
				}
				logger.Warn("GCS files for orphan deleted successfully", "prefix", gcsPrefix)

				docRef := docRefs[levelStr][docID]
				batch.Delete(docRef)
				totalDeleted++
			}
		}
	}
	logger.Info("Sync Phase 2 complete", "deleted_words", totalDeleted)

	if totalAdded == 0 && totalUpdated == 0 && totalDeleted == 0 {
		logger.Info("No changes detected. Database is already in sync.")
		return
	}

	logger.Info("Committing all sync operations to Firestore...",
		"added", totalAdded,
		"updated", totalUpdated,
		"deleted", totalDeleted)

	if _, err := batch.Commit(ctx); err != nil {
		logger.Error("FATAL: failed to commit final firestore batch", "error", err)
		os.Exit(1)
	}

	logger.Info("Database synchronization complete!")
}
