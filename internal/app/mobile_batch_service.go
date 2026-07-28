package app

import (
	"fmt"
	"log/slog"
	"math/rand"
	"time"

	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"
)

const (
	totalWordsInBatch = 5
	dialoguesPerWord  = 2
)

type MobileBatchServiceImpl struct {
	dictService ports.DictionaryService
}

func NewMobileBatchService(dictService ports.DictionaryService) ports.MobileBatchService {
	return &MobileBatchServiceImpl{dictService: dictService}
}

// GenerateMobileBatch picks totalWordsInBatch words the client hasn't seen, each with dialoguesPerWord fresh dialogues.
func (s *MobileBatchServiceImpl) GenerateMobileBatch(req ports.MobileBatchRequest) (ports.MobileBatchResponse, error) {
	levelCache, ok := s.dictService.GetLevelCache(req.Level)
	if !ok {
		return ports.MobileBatchResponse{}, fmt.Errorf("invalid level %s", req.Level)
	}

	levelCache.Mu.RLock()
	defer levelCache.Mu.RUnlock()

	blockedDialogues := makeTagSet(req.Nouns, req.Verbs, req.Adjectives, req.Adverbs)
	candidatesInLevel := levelCache.ValidCandidates
	rnd := rand.New(rand.NewSource(time.Now().UnixNano()))

	finalDialogues := make([]ports.UserWordResponse, 0, totalWordsInBatch*dialoguesPerWord)
	usedWords := make(map[string]struct{})

	allCandidates := make([]*ports.ValidCandidate, 0)
	for _, candidatesInPos := range candidatesInLevel {
		allCandidates = append(allCandidates, candidatesInPos...)
	}

	rnd.Shuffle(len(allCandidates), func(i, j int) {
		allCandidates[i], allCandidates[j] = allCandidates[j], allCandidates[i]
	})

	for _, candidate := range allCandidates {
		wordText := candidate.Word.Text

		// Only one sense per word is allowed in a batch.
		if _, isUsed := usedWords[wordText]; isUsed {
			continue
		}

		availableDialoguesForSense := make([]*domain.GeneratedContent, 0)
		for i := range candidate.Sense.GeneratedContents {
			dialogue := &candidate.Sense.GeneratedContents[i]
			if dialogue.DialogueHash == "" {
				continue
			}
			if _, isBlocked := blockedDialogues[dialogue.DialogueHash]; !isBlocked {
				availableDialoguesForSense = append(availableDialoguesForSense, dialogue)
			}
		}

		if len(availableDialoguesForSense) < dialoguesPerWord {
			continue
		}

		rnd.Shuffle(len(availableDialoguesForSense), func(i, j int) {
			availableDialoguesForSense[i], availableDialoguesForSense[j] = availableDialoguesForSense[j], availableDialoguesForSense[i]
		})

		for i := 0; i < dialoguesPerWord; i++ {
			dialogueToAdd := availableDialoguesForSense[i]

			allDialogueLines := make([]ports.DialogueLineResponse, len(dialogueToAdd.Dialogue))
			for j, line := range dialogueToAdd.Dialogue {
				allDialogueLines[j] = ports.DialogueLineResponse{
					Speaker:           line.Speaker,
					Text:              line.Text,
					Translation:       line.Translation,
					EnglishAudioURL:   line.EnglishAudioURL,
					UkrainianAudioURL: line.UkrainianAudioURL,
				}
			}

			resp := ports.UserWordResponse{
				Level:           candidate.Word.Level,
				Word:            candidate.Word.Text,
				PartOfSpeech:    candidate.Pos,
				SenseDefinition: candidate.Sense.Definition,
				Hash:            dialogueToAdd.DialogueHash,
				VoiceConfig:     dialogueToAdd.VoiceConfig,
				Dialogue:        allDialogueLines,
			}
			finalDialogues = append(finalDialogues, resp)
		}

		usedWords[wordText] = struct{}{}
		if len(usedWords) >= totalWordsInBatch {
			break
		}
	}

	slog.Info("Mobile batch generated successfully (5 words * 2 dialogues logic)",
		"level", req.Level,
		"words_found", len(usedWords),
		"dialogues_returned", len(finalDialogues))

	return ports.MobileBatchResponse{Words: finalDialogues}, nil
}

func makeTagSet(slices ...[]ports.WordWithHash) map[string]struct{} {
	blocked := make(map[string]struct{})
	for _, arr := range slices {
		for _, w := range arr {
			for _, h := range w.Hash {
				blocked[h] = struct{}{}
			}
		}
	}
	return blocked
}
