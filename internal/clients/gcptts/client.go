package gcptts

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"flowlishapi/internal/config"
	"flowlishapi/internal/core/ports"

	"google.golang.org/api/option"
	htransport "google.golang.org/api/transport/http"

	// v1beta1 is required for fields not yet available in the stable API.
	tts "google.golang.org/api/texttospeech/v1beta1"
)

type geminiTTSService struct {
	client      *tts.Service
	httpClient  *http.Client
	projectID   string
	rateLimiter <-chan time.Time
}

const ttsRateLimit = 12 * time.Second

type contextKey int

const overrideTTSModelKey contextKey = iota

// WithOverrideTTSModel returns a context that makes GenerateAudio use model instead of the default TTS model.
func WithOverrideTTSModel(ctx context.Context, model string) context.Context {
	return context.WithValue(ctx, overrideTTSModelKey, model)
}

func NewTTSService(ctx context.Context, cfg config.WorkerConfig) (ports.TTSService, error) {
	var opts []option.ClientOption
	if cfg.Environment == "local" && cfg.CredentialsFile != "" {
		opts = append(opts, option.WithCredentialsFile(cfg.CredentialsFile))
	}
	opts = append(opts, option.WithScopes(tts.CloudPlatformScope))

	httpClient, _, err := htransport.NewClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create http client: %w", err)
	}

	ttsService, err := tts.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create text-to-speech client: %w", err)
	}

	rateLimiter := time.NewTicker(ttsRateLimit).C
	slog.Info("GCP TTS Rate Limiter initialized", "interval", ttsRateLimit)

	return &geminiTTSService{
		client:      ttsService,
		httpClient:  httpClient,
		projectID:   cfg.GCPProjectID,
		rateLimiter: rateLimiter,
	}, nil
}

func (s *geminiTTSService) GenerateAudio(ctx context.Context, text string, ttsPrompt string, langCode string, speakerId string) ([]byte, error) {
	slog.Debug("Waiting for TTS rate limit ticker...")
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.rateLimiter:
		slog.Debug("TTS rate limit cleared, proceeding with request.")
	}

	defaultModel := "gemini-2.5-flash-tts"
	modelToUse := defaultModel

	if override, ok := ctx.Value(overrideTTSModelKey).(string); ok && override != "" {
		modelToUse = override
		slog.Info("Using OVERRIDE TTS Model from context", "model", modelToUse)
	}

	slog.Info("Requesting audio from GCP TTS",
		"lang", langCode,
		"speaker", speakerId,
		"model", modelToUse,
		"tts_prompt", ttsPrompt)

	voiceParams := &tts.VoiceSelectionParams{
		LanguageCode: langCode,
		Name:         speakerId,
		ModelName:    modelToUse,
	}

	// Construct raw JSON body to include "prompt" field which is missing in current library
	reqBody := map[string]interface{}{
		"input": map[string]interface{}{
			"text":   text,
			"prompt": ttsPrompt,
		},
		"voice": voiceParams,
		"audioConfig": &tts.AudioConfig{
			AudioEncoding:   "LINEAR16",
			SampleRateHertz: 44100,
		},
		"advancedVoiceOptions": &tts.AdvancedVoiceOptions{},
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	slog.Info("TTS Request Payload", "body", string(jsonData))

	url := "https://texttospeech.googleapis.com/v1beta1/text:synthesize"
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-user-project", s.projectID)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		slog.Error("TTS API raw request failed", "error", err, "lang", langCode, "speaker", speakerId, "model", modelToUse)
		return nil, fmt.Errorf("failed to perform raw tts request: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	// Restore body for decoder
	resp.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
	slog.Info("TTS Response Payload", "status", resp.Status, "body_length", len(bodyBytes))

	if resp.StatusCode != http.StatusOK {
		slog.Error("TTS API returned non-200 status", "status", resp.Status, "body", string(bodyBytes))
		return nil, fmt.Errorf("tts api failed with status: %s", resp.Status)
	}

	var respData struct {
		AudioContent string `json:"audioContent"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&respData); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	audioContent, err := base64.StdEncoding.DecodeString(respData.AudioContent)
	if err != nil {
		return nil, fmt.Errorf("failed to decode audio content: %w", err)
	}

	slog.Info("Successfully received audio from TTS",
		"lang", langCode,
		"speaker", speakerId,
		"bytes_length", len(audioContent),
		"model_used", modelToUse,
		"tts_prompt", ttsPrompt)

	return audioContent, nil
}
