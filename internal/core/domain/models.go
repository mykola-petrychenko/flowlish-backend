package domain

import (
	"time"
)

type SpeakerVoiceConfig struct {
	SpeakerAlias string `json:"speaker_alias" firestore:"speaker_alias"`
	SpeakerID    string `json:"speaker_id" firestore:"speaker_id"`
}

type DialogueLine struct {
	Speaker     string `json:"speaker" firestore:"speaker"`
	Text        string `json:"text" firestore:"text"`
	Translation string `json:"translation" firestore:"translation"`
	// TtsPrompt is a voice direction for Gemini TTS, e.g. "Speak in a surprised and happy tone".
	TtsPrompt         string `json:"tts_prompt" firestore:"tts_prompt"`
	EnglishAudioURL   string `json:"english_audio_url" firestore:"english_audio_url"`
	UkrainianAudioURL string `json:"ukrainian_audio_url" firestore:"ukrainian_audio_url"`
}

// GeneratedContent is one AI-generated dialogue attached to a word sense.
type GeneratedContent struct {
	Dialogue     []DialogueLine       `json:"dialogue" firestore:"dialogue"`
	VoiceConfig  []SpeakerVoiceConfig `json:"voice_config" firestore:"voice_config"`
	GeneratedAt  string               `json:"generated_at" firestore:"generated_at"`
	DialogueHash string               `json:"dialogue_hash" firestore:"dialogue_hash"`
}

// Sense is a single definition of a word, along with any generated dialogues for it.
type Sense struct {
	Definition        string             `json:"definition" firestore:"definition"`
	Hash              string             `json:"hash" firestore:"-"`
	GeneratedContents []GeneratedContent `json:"generated_contents,omitempty" firestore:"generated_contents,omitempty"`
}

type Word struct {
	DocID        string       `json:"doc_id" firestore:"-"`
	Text         string       `json:"word" firestore:"word"`
	PartOfSpeech PartOfSpeech `json:"part_of_speech" firestore:"part_of_speech"`
	Level        Level        `json:"level" firestore:"-"`
	Senses       []Sense      `json:"senses" firestore:"senses"`
}

type TaskStatus string

const (
	TaskStatusPending    TaskStatus = "pending"
	TaskStatusInProgress TaskStatus = "in_progress"
	TaskStatusFailed     TaskStatus = "failed"
	TaskStatusComplete   TaskStatus = "complete"
)

// Task is a queued unit of work: generate dialogues/audio for one word sense.
type Task struct {
	ID            string     `firestore:"-"`
	Level         string     `firestore:"level"`
	DocID         string     `firestore:"doc_id"`
	Word          string     `firestore:"word"`
	SenseHash     string     `firestore:"sense_hash"`
	Status        TaskStatus `firestore:"status"`
	Attempts      int        `firestore:"attempts"`
	LastAttemptAt *time.Time `firestore:"last_attempt_at,omitempty"`
	Error         string     `firestore:"error,omitempty"`
}
