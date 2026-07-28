package generator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"
	"flowlishapi/internal/utils"
)

// Worker pulls tasks off the queue and turns them into generated dialogues with synthesized audio.
type Worker struct {
	dictRepo    ports.DictionaryRepository
	taskService ports.TaskService
	aiClient    ports.DeepSeekClient
	ttsClient   ports.TTSService
	audioProc   ports.AudioProcessor
	storage     ports.StorageService
}

// NewWorker wires up a Worker from its dependencies.
func NewWorker(
	dictRepo ports.DictionaryRepository,
	taskService ports.TaskService,
	aiClient ports.DeepSeekClient,
	ttsClient ports.TTSService,
	audioProc ports.AudioProcessor,
	storage ports.StorageService,
) *Worker {
	return &Worker{
		dictRepo:    dictRepo,
		taskService: taskService,
		aiClient:    aiClient,
		ttsClient:   ttsClient,
		audioProc:   audioProc,
		storage:     storage,
	}
}

// RunOnce fetches and processes a single task, reporting whether one was found.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	task, err := w.taskService.FetchAndLockTask(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to fetch/lock task: %w", err)
	}
	if task == nil {
		slog.Info("No pending tasks found. Queue is empty.")
		return false, nil
	}

	slog.Info("Picked up task", "task_id", task.ID, "word", task.Word, "hash", task.SenseHash)

	var taskErr error
	processCancelCtx, cancelProcess := context.WithCancel(context.Background())
	defer cancelProcess()

	go func() {
		select {
		case <-ctx.Done():
			slog.Warn("Context cancelled (e.g. SIGINT). Cancelling processing context.", "task_id", task.ID)
			cancelProcess()
		case <-processCancelCtx.Done():
		}
	}()

	taskErr = w.processTask(processCancelCtx, task)

	if taskErr != nil {
		slog.Error("Task processing failed", "task_id", task.ID, "error", taskErr)
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		if failErr := w.taskService.FailTask(cleanupCtx, task.ID, taskErr.Error()); failErr != nil {
			slog.Error("CRITICAL: Failed to mark task as 'failed'", "task_id", task.ID, "error", failErr)
			return true, failErr
		}
		return true, taskErr
	}

	cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := w.taskService.CompleteTask(cleanupCtx, task.ID); err != nil {
		slog.Error("CRITICAL: Failed to complete (delete) task", "task_id", task.ID, "error", err)
		return true, err
	}

	slog.Info("Task completed successfully", "task_id", task.ID, "word", task.Word)
	return true, nil
}

func (w *Worker) processTask(ctx context.Context, task *domain.Task) error {
	slog.Info("Step 1/5: Fetching word data from Firestore...", "doc_id", task.DocID)
	word, err := w.dictRepo.GetWordByDocID(ctx, task.Level, task.DocID)
	if err != nil {
		return fmt.Errorf("failed to get word data (DocID: %s): %w", task.DocID, err)
	}

	var targetSense *domain.Sense
	var existingDialogues []domain.GeneratedContent
	for i := range word.Senses {
		if word.Senses[i].Hash == task.SenseHash {
			targetSense = &word.Senses[i]
			existingDialogues = targetSense.GeneratedContents
			break
		}
	}

	if targetSense == nil {
		return fmt.Errorf("CRITICAL: task %s refers to a SenseHash %s that no longer exists in DocID %s", task.ID, task.SenseHash, task.DocID)
	}
	slog.Info("Step 1/5: Word data fetched successfully", "sense_definition", targetSense.Definition)

	slog.Info("Step 2/5: Generating dialogues with AI...", "word", word.Text)
	newDialogues, err := w.aiClient.GenerateDialoguesForSense(ctx, word, targetSense, 4)
	if err != nil {
		return fmt.Errorf("AI generation failed for sense_hash %s: %w", task.SenseHash, err)
	}
	if len(newDialogues) == 0 {
		return errors.New("AI returned 0 dialogues")
	}
	slog.Info("Step 2/5: AI generated dialogues successfully", "count", len(newDialogues))

	nextDialogueIndex := len(existingDialogues)
	for i := range newDialogues {
		newDialogues[i].DialogueHash = utils.GenerateHash(
			fmt.Sprintf("%s_%d", task.SenseHash, nextDialogueIndex+i),
		)
		newDialogues[i].GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	}

	slog.Info("Step 3/5: Starting audio generation loop...", "dialogue_count", len(newDialogues))

	currentDialogueList := existingDialogues
	totalSucceeded := 0

	for dialogueIdx, content := range newDialogues {
		taskLogID := fmt.Sprintf("%s/%d", task.ID, dialogueIdx)
		slog.Info(fmt.Sprintf("--- Processing Dialogue %d/%d ---", dialogueIdx+1, len(newDialogues)), "task_scope", taskLogID)

		processedContent, err := w.processAudioForDialogue(ctx, content, taskLogID, word.Text)
		if err != nil {
			slog.Warn("Failed to process audio for one dialogue, skipping", "task_scope", taskLogID, "error", err)
			continue
		}

		slog.Info("Successfully processed dialogue, saving state...", "task_scope", taskLogID)
		currentDialogueList = append(currentDialogueList, processedContent)
		totalSucceeded++

		err = w.dictRepo.UpdateSenseDialogues(ctx, task.Level, task.DocID, task.SenseHash, currentDialogueList)
		if err != nil {
			return fmt.Errorf("failed to write partial dialogues to Firestore: %w", err)
		}
	}
	slog.Info("Step 3/5: Audio generation loop finished.")

	if totalSucceeded == 0 && len(newDialogues) > 0 {
		return errors.New("all generated dialogues failed audio synthesis")
	}

	slog.Info("Step 4/5: Firestore update successful.", "new_dialogues_saved", totalSucceeded)
	slog.Info("Step 5/5: Task finalization...")

	return nil
}

func (w *Worker) processAudioForDialogue(
	ctx context.Context,
	content domain.GeneratedContent,
	taskLogID string,
	wordText string,
) (domain.GeneratedContent, error) {

	voiceMap := make(map[string]string)
	for _, vc := range content.VoiceConfig {
		voiceMap[vc.SpeakerAlias] = vc.SpeakerID
	}

	// Audio filenames are derived from DialogueHash, so it must be set.
	if content.DialogueHash == "" {
		return content, fmt.Errorf("dialogue hash is empty, cannot generate audio filename")
	}

	for lineIdx := range content.Dialogue {
		line := &content.Dialogue[lineIdx]
		slog.Info(fmt.Sprintf("--- Processing Line %d/%d (Dialogue %s) ---", lineIdx+1, len(content.Dialogue), taskLogID),
			"speaker", line.Speaker)

		baseSpeakerID, ok := voiceMap[line.Speaker]
		if !ok {
			slog.Warn("Speaker alias not found in voice_config, falling back to 'Achernar'", "alias", line.Speaker)
			baseSpeakerID = "Achernar"
		}

		enSpeakerID := getSpeakerIDForLang(baseSpeakerID, "en-US")
		ukSpeakerID := getSpeakerIDForLang(baseSpeakerID, "uk-UA")

		// Keying filenames by DialogueHash (rather than sense hash + index) keeps them
		// idempotent and independent of dialogue ordering.
		enFilename := w.storage.GenerateFilename(wordText, content.DialogueHash, lineIdx, "en-US")
		ukFilename := w.storage.GenerateFilename(wordText, content.DialogueHash, lineIdx, "uk-UA")

		slog.Info("Step 3a: Generating EN audio...", "line_idx", lineIdx, "prompt", line.TtsPrompt)
		enAudio, err := w.generateAndProcessAudio(ctx, line.Text, line.TtsPrompt, "en-US", enSpeakerID)
		if err != nil {
			return content, fmt.Errorf("failed (EN audio) for %s line %d: %w", taskLogID, lineIdx, err)
		}

		slog.Info("Step 3b: Uploading EN audio...", "line_idx", lineIdx, "filename", enFilename)
		enURL, err := w.storage.UploadAudio(ctx, enAudio, enFilename)
		if err != nil {
			return content, fmt.Errorf("failed (EN upload) for %s line %d: %w", taskLogID, lineIdx, err)
		}
		line.EnglishAudioURL = enURL

		slog.Info("Step 3c: Generating UK audio...", "line_idx", lineIdx, "prompt", line.TtsPrompt)
		ukAudio, err := w.generateAndProcessAudio(ctx, line.Translation, line.TtsPrompt, "uk-UA", ukSpeakerID)
		if err != nil {
			slog.Warn("TTS synthesis failed, skipping this dialogue", "lang", "uk-UA", "error", err)
			return content, fmt.Errorf("failed (UK audio) for %s line %d: %w", taskLogID, lineIdx, err)
		}

		slog.Info("Step 3d: Uploading UK audio...", "line_idx", lineIdx, "filename", ukFilename)
		ukURL, err := w.storage.UploadAudio(ctx, ukAudio, ukFilename)
		if err != nil {
			return content, fmt.Errorf("failed (UK upload) for %s line %d: %w", taskLogID, lineIdx, err)
		}
		line.UkrainianAudioURL = ukURL

		slog.Info(fmt.Sprintf("--- Line %d/%d Complete ---", lineIdx+1, len(content.Dialogue)))
	}

	return content, nil
}

func getSpeakerIDForLang(baseSpeakerID string, langCode string) string {
	if langCode == "en-US" {
		return baseSpeakerID
	}
	if langCode == "uk-UA" {
		switch baseSpeakerID {
		case "Achernar":
			return "Achernar"
		case "Zubenelgenubi":
			return "Achird"
		default:
			return "Kore"
		}
	}
	return baseSpeakerID
}

func (w *Worker) generateAndProcessAudio(ctx context.Context, text, ttsPrompt, lang, speakerID string) ([]byte, error) {
	slog.Info("Starting TTS generation sub-step...", "lang", lang, "speaker", speakerID)

	slog.Debug("Calling TTS client", "text_len", len(text), "prompt", ttsPrompt, "lang", lang)
	rawAudio, err := w.ttsClient.GenerateAudio(ctx, text, ttsPrompt, lang, speakerID)
	if err != nil {
		return nil, err
	}
	slog.Info("TTS generation sub-step successful.", "lang", lang, "bytes", len(rawAudio))

	slog.Info("Starting audio processing sub-step (Auphonic)...", "lang", lang)
	processedAudio, err := w.audioProc.ProcessAudio(ctx, rawAudio, lang)
	if err != nil {
		slog.Warn("Audio post-processing failed, falling back to raw audio", "lang", lang, "error", err)
		return rawAudio, nil
	}
	slog.Info("Audio processing sub-step successful.", "lang", lang, "bytes", len(processedAudio))

	return processedAudio, nil
}
