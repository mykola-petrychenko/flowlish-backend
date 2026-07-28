package ports

import (
	"context"
	"flowlishapi/internal/core/domain"
	"sync"
)

type DialogueLineResponse struct {
	Speaker           string `json:"speaker"`
	Text              string `json:"text"`
	Translation       string `json:"translation"`
	EnglishAudioURL   string `json:"english_audio_url"`
	UkrainianAudioURL string `json:"ukrainian_audio_url"`
}

type UserWordResponse struct {
	Level           domain.Level                `json:"level"`
	Word            string                      `json:"word"`
	PartOfSpeech    domain.PartOfSpeech         `json:"part_of_speech"`
	Hash            string                      `json:"hash"`
	SenseDefinition string                      `json:"sense_definition"`
	VoiceConfig     []domain.SpeakerVoiceConfig `json:"voice_config"`
	Dialogue        []DialogueLineResponse      `json:"dialogue"`
}

type MobileBatchResponse struct {
	Words []UserWordResponse `json:"words"`
}

type MobileBatchRequest struct {
	Level      domain.Level   `json:"level"`
	Nouns      []WordWithHash `json:"nouns"`
	Verbs      []WordWithHash `json:"verbs"`
	Adjectives []WordWithHash `json:"adjectives"`
	Adverbs    []WordWithHash `json:"adverbs"`
}

type WordWithHash struct {
	Word string   `json:"word"`
	Hash []string `json:"hash"` // client always sends an array, even for a single hash
}

type ValidCandidate struct {
	Hash  string
	Pos   domain.PartOfSpeech
	Word  *domain.Word
	Sense *domain.Sense
}

type LevelCache struct {
	Mu              sync.RWMutex
	Words           map[domain.PartOfSpeech][]*domain.Word
	ValidCandidates map[domain.PartOfSpeech][]*ValidCandidate
}

type DictionaryService interface {
	LoadData(ctx context.Context) error
	GetLevelCache(level domain.Level) (*LevelCache, bool)
}

type MobileBatchService interface {
	GenerateMobileBatch(req MobileBatchRequest) (MobileBatchResponse, error)
}

type TaskService interface {
	PopulateQueue(ctx context.Context) (int, error)
	FetchAndLockTask(ctx context.Context) (*domain.Task, error)
	CompleteTask(ctx context.Context, taskID string) error
	FailTask(ctx context.Context, taskID string, reason string) error
}

type DictionaryRepository interface {
	GetWordsByLevel(ctx context.Context, level string) ([]*domain.Word, error)
	GetWordByDocID(ctx context.Context, level string, docID string) (*domain.Word, error)
	UpdateSenseDialogues(ctx context.Context, level string, docID string, senseHash string, dialogues []domain.GeneratedContent) error
}

type TaskRepository interface {
	CreateTaskIfNotExists(ctx context.Context, task *domain.Task) (bool, error)
	FetchAndLockTask(ctx context.Context) (*domain.Task, error)
	UpdateTask(ctx context.Context, task *domain.Task) error
	DeleteTask(ctx context.Context, taskID string) error
	FailTaskAndUpdateStatus(ctx context.Context, taskID string, reason string) error
}

type StorageService interface {
	UploadAudio(ctx context.Context, audioData []byte, filename string) (string, error)
	GenerateFilename(word string, dialogueHash string, lineIdx int, langCode string) string
	DeleteAudioByPrefix(ctx context.Context, prefix string) error
}

type DeepSeekClient interface {
	GenerateDialoguesForSense(ctx context.Context, word *domain.Word, sense *domain.Sense, count int) ([]domain.GeneratedContent, error)
	ClassifySenses(ctx context.Context, word string, pos string, senses []string) (string, error)
}

type TTSService interface {
	GenerateAudio(ctx context.Context, text string, ttsPrompt string, langCode string, speakerId string) ([]byte, error)
}

type AudioProcessor interface {
	ProcessAudio(ctx context.Context, raw []byte, langCode string) ([]byte, error)
}
