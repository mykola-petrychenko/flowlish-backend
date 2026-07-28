package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"flowlishapi/internal/app"
	"flowlishapi/internal/clients/auphonic"
	"flowlishapi/internal/clients/deepseek"
	"flowlishapi/internal/clients/gcptts"
	"flowlishapi/internal/config"
	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/storage/firestore"
	"flowlishapi/internal/storage/gcs"
	"flowlishapi/internal/utils"
	"flowlishapi/internal/workers/generator"
)

var (
	mode = flag.String("mode", "run-full", "Worker mode: 'run-full', 'run-once', 'populate-queue', 'test-generation', 'test-single-task'")
)

func main() {
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)

	cfg, err := config.LoadConfig()
	if err != nil {
		logger.Error("FATAL: failed to load configuration", "error", err)
		os.Exit(1)
	}
	workerCfg := cfg.GetWorkerConfig()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	fsClient, err := firestore.NewFirestoreClient(ctx, workerCfg.FirestoreDb, workerCfg.Environment, workerCfg.CredentialsFile)
	if err != nil {
		logger.Error("FATAL: failed to init firestore client", "error", err)
		os.Exit(1)
	}
	defer fsClient.Close()

	dictRepo, err := firestore.NewDictionaryRepository(ctx, fsClient)
	if err != nil {
		logger.Error("FATAL: failed to init dictionary repository", "error", err)
		os.Exit(1)
	}
	taskRepo, err := firestore.NewTaskRepository(fsClient)
	if err != nil {
		logger.Error("FATAL: failed to init task repository", "error", err)
		os.Exit(1)
	}

	aiClient, err := deepseek.NewClient(workerCfg)
	if err != nil {
		logger.Error("FATAL: failed to init DeepSeek client", "error", err)
		os.Exit(1)
	}
	ttsClient, err := gcptts.NewTTSService(ctx, workerCfg)
	if err != nil {
		logger.Error("FATAL: failed to init GCP TTS client", "error", err)
		os.Exit(1)
	}
	audioProc, err := auphonic.NewAuphonicAudioProcessor(workerCfg)
	if err != nil {
		logger.Error("FATAL: failed to init Auphonic client", "error", err)
		os.Exit(1)
	}
	storageClient, err := gcs.NewStorageService(ctx, workerCfg)
	if err != nil {
		logger.Error("FATAL: failed to init GCS client", "error", err)
		os.Exit(1)
	}

	taskService := app.NewTaskService(dictRepo, taskRepo)

	worker := generator.NewWorker(
		dictRepo,
		taskService,
		aiClient,
		ttsClient,
		audioProc,
		storageClient,
	)

	logger.Info("Starting worker", "mode", *mode)

	switch *mode {
	case "test-generation":
		slog.Info(">>> STARTING TEXT-ONLY GENERATION TEST (IN-MEMORY / NO DB) <<<")

		const (
			TestLevel        = "B1"
			TestWord         = "understand"
			TestPartOfSpeech = "verb"
			TestDefinition   = "know and comprehend the nature or meaning of"
			DialoguesCount   = 2
		)

		fakeSense := domain.Sense{
			Definition: TestDefinition,
			Hash:       utils.GenerateHash(TestDefinition),
		}

		fakeWord := &domain.Word{
			DocID:        fmt.Sprintf("%s_%s", TestWord, TestPartOfSpeech),
			Text:         TestWord,
			PartOfSpeech: domain.Noun,
			Level:        domain.A1,
			Senses:       []domain.Sense{fakeSense},
		}

		if lvl, err := domain.ParseLevel(TestLevel); err == nil {
			fakeWord.Level = lvl
		}
		if pos, err := domain.ParsePartOfSpeech(TestPartOfSpeech); err == nil {
			fakeWord.PartOfSpeech = pos
		}

		slog.Info("Generated IN-MEMORY word object for testing",
			"word", fakeWord.Text,
			"pos", fakeWord.PartOfSpeech,
			"level", fakeWord.Level,
			"definition", fakeSense.Definition)

		slog.Info("Calling AI Client...", "count", DialoguesCount)
		dialogues, err := aiClient.GenerateDialoguesForSense(ctx, fakeWord, &fakeSense, DialoguesCount)
		if err != nil {
			slog.Error("AI Generation Failed", "error", err)
			os.Exit(1)
		}

		fmt.Println("\n==================================================")
		fmt.Printf("WORD: %s (%s) - %s\n", fakeWord.Text, fakeWord.Level, fakeWord.PartOfSpeech)
		fmt.Printf("DEFINITION: %s\n", fakeSense.Definition)
		fmt.Println("==================================================")

		for dIdx, content := range dialogues {
			fmt.Printf("\n--- DIALOGUE #%d ---\n", dIdx+1)

			fmt.Println("Voices:")
			for _, vc := range content.VoiceConfig {
				fmt.Printf("  - %s: %s\n", vc.SpeakerAlias, vc.SpeakerID)
			}
			fmt.Println("")

			for i, line := range content.Dialogue {
				fmt.Printf("[%d] %s: %s\n", i+1, line.Speaker, line.Text)
				fmt.Printf("    (UK): %s\n", line.Translation)
				fmt.Printf("    [PROMPT]: %s\n", line.TtsPrompt)
			}
		}
		fmt.Println("\n==================================================")
		slog.Info("Manual Test Complete.")

	case "populate-queue":
		count, err := taskService.PopulateQueue(ctx)
		if err != nil {
			logger.Error("Failed to populate queue", "error", err)
			os.Exit(1)
		}
		logger.Info("Queue population complete", "tasks_actually_created", count)

	case "run-once":
		_, err := worker.RunOnce(ctx)
		if err != nil {
			logger.Error("RunOnce failed", "error", err)
			os.Exit(1)
		}
		logger.Info("RunOnce complete")

	case "run-full":
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				logger.Info("Shutdown signal received. Worker stopping.")
				return
			case <-ticker.C:
				processed, err := worker.RunOnce(ctx)
				if err != nil {
					logger.Error("Worker iteration failed", "error", err)
				}
				if !processed {
					slog.Info("Queue is empty, sleeping for 60s...")
					time.Sleep(60 * time.Second)
				}
			}
		}

	case "test-single-task":
		const OverrideTTSModel = "gemini-2.5-flash-tts"

		slog.Info(">>> STARTING TEST: SINGLE REAL TASK PROCESSING (EN + UK) <<<")
		slog.Info("Configuration", "override_model", OverrideTTSModel)

		slog.Info("Fetching task from Firestore queue...")
		task, err := taskService.FetchAndLockTask(ctx)
		if err != nil {
			slog.Error("Failed to fetch task", "error", err)
			os.Exit(1)
		}
		if task == nil {
			slog.Info("Queue is empty. Cannot run test.")
			os.Exit(0)
		}
		slog.Info("Task acquired", "id", task.ID, "word", task.Word, "level", task.Level)

		word, err := dictRepo.GetWordByDocID(ctx, task.Level, task.DocID)
		if err != nil {
			slog.Error("Failed to fetch word data", "error", err)
			os.Exit(1)
		}

		var targetSense *domain.Sense
		for i := range word.Senses {
			if word.Senses[i].Hash == task.SenseHash {
				targetSense = &word.Senses[i]
				break
			}
		}
		if targetSense == nil {
			slog.Error("Sense not found in word doc", "hash", task.SenseHash)
			os.Exit(1)
		}

		slog.Info("Generating 1 dialogue (Natural Flow, Min 3 turns)...")
		dialogues, err := aiClient.GenerateDialoguesForSense(ctx, word, targetSense, 1)
		if err != nil {
			slog.Error("AI Generation Failed", "error", err)
			os.Exit(1)
		}

		content := dialogues[0]
		fmt.Println("\n--- AI DIALOGUE PREVIEW ---")
		for i, line := range content.Dialogue {
			fmt.Printf("[%d] Speaker: %s\n    EN: %s\n    UK: %s\n    PROMPT: %s\n",
				i+1, line.Speaker, line.Text, line.Translation, line.TtsPrompt)
		}
		fmt.Println("---------------------------")

		ctxWithModel := gcptts.WithOverrideTTSModel(ctx, OverrideTTSModel)
		voiceMap := make(map[string]string)
		for _, vc := range content.VoiceConfig {
			voiceMap[vc.SpeakerAlias] = vc.SpeakerID
		}

		for i, line := range content.Dialogue {
			baseSpeakerID := "Achernar"
			if id, ok := voiceMap[line.Speaker]; ok {
				baseSpeakerID = id
			}
			enSpeakerID := baseSpeakerID
			ukSpeakerID := "Achernar"
			if baseSpeakerID == "Zubenelgenubi" || baseSpeakerID == "Charon" || baseSpeakerID == "Fenrir" {
				ukSpeakerID = "Achird"
			}

			slog.Info(fmt.Sprintf("Synthesizing Line %d (EN)...", i+1), "speaker", enSpeakerID)
			enAudio, err := ttsClient.GenerateAudio(ctxWithModel, line.Text, line.TtsPrompt, "en-US", enSpeakerID)
			if err == nil {
				enFilename := fmt.Sprintf("test_%s_%d_en.wav", task.Word, i)
				_ = os.WriteFile(enFilename, enAudio, 0644)
				slog.Info("Saved EN file", "filename", enFilename)
			} else {
				slog.Error("TTS EN Failed", "error", err)
			}

			slog.Info(fmt.Sprintf("Synthesizing Line %d (UK)...", i+1), "speaker", ukSpeakerID, "prompt", line.TtsPrompt)
			ukAudio, err := ttsClient.GenerateAudio(ctxWithModel, line.Translation, line.TtsPrompt, "uk-UA", ukSpeakerID)
			if err == nil {
				ukFilename := fmt.Sprintf("test_%s_%d_uk.wav", task.Word, i)
				_ = os.WriteFile(ukFilename, ukAudio, 0644)
				slog.Info("Saved UK file", "filename", ukFilename)
			} else {
				slog.Error("TTS UK Failed", "error", err)
			}
		}
		slog.Info(">>> TEST COMPLETED <<<", "check_files_pattern", "test_*.wav")

	default:
		logger.Error("FATAL: unknown mode", "mode", *mode)
		os.Exit(1)
	}
}
