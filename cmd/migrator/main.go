package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"flowlishapi/internal/config"
	"flowlishapi/internal/core/domain"

	fs "flowlishapi/internal/storage/firestore"
	"flowlishapi/internal/utils"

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

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)

	cfg, err := config.LoadConfig()
	if err != nil {
		logger.Error("FATAL: failed to load configuration", "error", err)
		os.Exit(1)
	}
	migratorCfg := cfg.GetSeederConfig()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	fsClient, err := fs.NewFirestoreClient(ctx, migratorCfg.FirestoreDb, cfg.Environment, migratorCfg.CredentialsFile)
	if err != nil {
		logger.Error("FATAL: failed to init firestore client", "error", err)
		os.Exit(1)
	}

	defer fsClient.Close()

	logger.Info("Starting migration: Add DialogueHash to existing GeneratedContents...")

	totalDocsScanned := 0
	totalDialoguesMigrated := 0
	//lint:ignore SA1019 WriteBatch is sufficient for this one-off migration; not worth migrating to BulkWriter.
	batch := fsClient.Batch()
	opCount := 0

	for _, level := range domain.AllLevels {
		collectionName := level.String()
		logger.Info("Scanning collection...", "collection", collectionName)

		iter := fsClient.Collection(collectionName).Documents(ctx)
		for {
			doc, err := iter.Next()
			if err == iterator.Done {
				break
			}
			if err != nil {
				logger.Error("Failed to iterate documents", "collection", collectionName, "error", err)
				break
			}

			totalDocsScanned++
			var fsWord firestoreWord
			if err := doc.DataTo(&fsWord); err != nil {
				logger.Warn("Failed to map firestore document", "doc_id", doc.Ref.ID, "error", err)
				continue
			}

			needsUpdate := false
			for i, sense := range fsWord.Senses {
				if len(sense.GeneratedContents) == 0 {
					continue
				}
				senseHash := utils.GenerateHash(sense.Definition)

				for j, dialogue := range sense.GeneratedContents {
					if dialogue.DialogueHash != "" {
						continue
					}
					dialogueHash := utils.GenerateHash(fmt.Sprintf("%s_%d", senseHash, j))
					fsWord.Senses[i].GeneratedContents[j].DialogueHash = dialogueHash
					needsUpdate = true
					totalDialoguesMigrated++
				}
			}

			if needsUpdate {
				logger.Info("Marking document for update", "doc_id", doc.Ref.ID, "level", collectionName)
				batch.Set(doc.Ref, fsWord)
				opCount++

				if opCount >= 499 {
					logger.Info("Committing batch (limit reached)...")
					if _, err := batch.Commit(ctx); err != nil {
						logger.Error("FATAL: failed to commit firestore batch", "error", err)
						os.Exit(1)
					}
					logger.Info("Batch committed successfully.")
					//lint:ignore SA1019 WriteBatch is sufficient for this one-off migration; not worth migrating to BulkWriter.
					batch = fsClient.Batch()
					opCount = 0
				}
			}
		}
	}

	if opCount > 0 {
		logger.Info("Committing final batch...", "op_count", opCount)
		if _, err := batch.Commit(ctx); err != nil {
			logger.Error("FATAL: failed to commit final firestore batch", "error", err)
			os.Exit(1)
		}
	}

	logger.Info("Migration complete!",
		"total_docs_scanned", totalDocsScanned,
		"total_dialogues_migrated", totalDialoguesMigrated)
}
