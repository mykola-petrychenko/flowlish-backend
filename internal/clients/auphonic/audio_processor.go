package auphonic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"flowlishapi/internal/config"
	"flowlishapi/internal/core/ports"
)

const (
	apiBaseURL       = "https://auphonic.com"
	pollInterval     = 5 * time.Second
	pollTimeout      = 10 * time.Minute
	requestTimeout   = 60 * time.Second
	inputFileName    = "input.wav"
	outputFileFormat = "wav"
)

type auphonicAudioProcessor struct {
	username   string
	password   string
	presetUUID string
	httpClient *http.Client
}

type createProdRequest struct {
	Preset      string       `json:"preset"`
	OutputFiles []outputFile `json:"output_files"`
}
type outputFile struct {
	Format string `json:"format"`
}

type createProdResponse struct {
	Data struct {
		UUID string `json:"uuid"`
	} `json:"data"`
}

type statusResponse struct {
	Data struct {
		StatusString string    `json:"status_string"` // one of: Done, Error, Processing, AudioAnalysis, New, FileUploaded, WaitingForStart
		OutputFiles  []outFile `json:"output_files"`
		ErrorMessage string    `json:"error_message"`
	} `json:"data"`
}
type outFile struct {
	DownloadURL string `json:"download_url"`
}

func NewAuphonicAudioProcessor(cfg config.WorkerConfig) (ports.AudioProcessor, error) {
	if cfg.AuphonicUsername == "" || cfg.AuphonicPassword == "" {
		slog.Warn("AUPHONIC_USERNAME or AUPHONIC_PASSWORD is not set. Audio processing will be DISABLED.")
		return &nullAudioProcessor{}, nil
	}
	if cfg.AuphonicPresetUUID == "" {
		return nil, fmt.Errorf("AUPHONIC_PRESET_UUID is required")
	}

	slog.Info("Auphonic audio processor ENABLED.", "preset_uuid", cfg.AuphonicPresetUUID)
	return &auphonicAudioProcessor{
		username:   cfg.AuphonicUsername,
		password:   cfg.AuphonicPassword,
		presetUUID: cfg.AuphonicPresetUUID,
		httpClient: &http.Client{
			Timeout: requestTimeout,
		},
	}, nil
}

// ProcessAudio runs raw audio through the Auphonic enhancement pipeline and returns the processed result.
func (p *auphonicAudioProcessor) ProcessAudio(ctx context.Context, raw []byte, langCode string) ([]byte, error) {
	slog.Info("Starting audio processing (Auphonic)...", "lang", langCode, "input_bytes", len(raw))

	prodUUID, err := p.createProduction(ctx)
	if err != nil {
		return nil, fmt.Errorf("auphonic step 1 (create) failed: %w", err)
	}
	slog.Info("Auphonic Step 1/5: Production created", "uuid", prodUUID)

	if err := p.uploadAudio(ctx, prodUUID, raw); err != nil {
		return nil, fmt.Errorf("auphonic step 2 (upload) for %s failed: %w", prodUUID, err)
	}
	slog.Info("Auphonic Step 2/5: Audio uploaded", "uuid", prodUUID)

	if err := p.startProduction(ctx, prodUUID); err != nil {
		return nil, fmt.Errorf("auphonic step 3 (start) for %s failed: %w", prodUUID, err)
	}
	slog.Info("Auphonic Step 3/5: Processing started, polling...", "uuid", prodUUID)

	downloadURL, err := p.pollForCompletion(ctx, prodUUID)
	if err != nil {
		return nil, fmt.Errorf("auphonic step 4 (poll) for %s failed: %w", prodUUID, err)
	}
	slog.Info("Auphonic Step 4/5: Processing done", "uuid", prodUUID, "download_url", downloadURL)

	processedAudio, err := p.downloadResult(ctx, downloadURL)
	if err != nil {
		return nil, fmt.Errorf("auphonic step 5 (download) for %s failed: %w", prodUUID, err)
	}
	slog.Info("Auphonic Step 5/5: Audio downloaded", "uuid", prodUUID, "output_bytes", len(processedAudio))

	return processedAudio, nil
}

func (p *auphonicAudioProcessor) createProduction(ctx context.Context) (string, error) {
	apiURL := fmt.Sprintf("%s/api/productions.json", apiBaseURL)
	payload := createProdRequest{
		Preset: p.presetUUID,
		OutputFiles: []outputFile{
			{Format: outputFileFormat},
		},
	}
	reqBody, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(ctx, "POST", apiURL, bytes.NewBuffer(reqBody))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(p.username, p.password)
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		// Keep only the status plus a short preview, not the full body (often an HTML error page).
		errorMsg := fmt.Sprintf("http %d", resp.StatusCode)
		if len(body) > 0 {
			preview := string(body)
			if len(preview) > 100 {
				preview = preview[:100] + "..."
			}
			// Strip newlines so the preview doesn't break the JSON log line.
			preview = strings.ReplaceAll(preview, "\n", " ")
			preview = strings.ReplaceAll(preview, "\r", "")
			errorMsg = fmt.Sprintf("http %d: %s", resp.StatusCode, preview)
		}
		return "", errors.New(errorMsg)
	}

	var parsed createProdResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("failed to parse create response: %w (body: %s)", err, string(body))
	}
	if parsed.Data.UUID == "" {
		return "", fmt.Errorf("no UUID in create response: %s", string(body))
	}

	return parsed.Data.UUID, nil
}

func (p *auphonicAudioProcessor) uploadAudio(ctx context.Context, uuid string, data []byte) error {
	apiURL := fmt.Sprintf("%s/api/production/%s/upload.json", apiBaseURL, uuid)

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("input_file", filepath.Base(inputFileName))
	if err != nil {
		return err
	}
	if _, err := part.Write(data); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", apiURL, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(p.username, p.password)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("http %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

func (p *auphonicAudioProcessor) startProduction(ctx context.Context, uuid string) error {
	apiURL := fmt.Sprintf("%s/api/production/%s/start.json", apiBaseURL, uuid)
	req, err := http.NewRequestWithContext(ctx, "POST", apiURL, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(p.username, p.password)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("http %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

func (p *auphonicAudioProcessor) pollForCompletion(ctx context.Context, uuid string) (string, error) {
	apiURL := fmt.Sprintf("%s/api/production/%s.json", apiBaseURL, uuid)
	pollCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-pollCtx.Done():
			return "", fmt.Errorf("polling timed out after %v", pollTimeout)
		case <-ticker.C:
			req, err := http.NewRequestWithContext(pollCtx, "GET", apiURL, nil)
			if err != nil {
				return "", fmt.Errorf("failed to create poll request: %w", err)
			}
			req.SetBasicAuth(p.username, p.password)

			resp, err := p.httpClient.Do(req)
			if err != nil {
				slog.Warn("Polling check failed, retrying...", "uuid", uuid, "error", err)
				continue
			}

			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				slog.Warn("Failed to read poll body, retrying...", "uuid", uuid, "error", err)
				continue
			}

			if resp.StatusCode >= 400 {
				slog.Warn("Poll status check returned error, retrying...", "uuid", uuid, "status", resp.StatusCode, "body", string(body))
				continue
			}

			var parsed statusResponse
			if err := json.Unmarshal(body, &parsed); err != nil {
				slog.Warn("Failed to parse poll JSON, retrying...", "uuid", uuid, "error", err, "body", string(body))
				continue
			}

			slog.Debug("Polling status...", "uuid", uuid, "status", parsed.Data.StatusString)
			switch parsed.Data.StatusString {
			case "Done":
				if len(parsed.Data.OutputFiles) == 0 {
					return "", fmt.Errorf("production is 'Done' but has no output files")
				}
				return parsed.Data.OutputFiles[0].DownloadURL, nil
			case "Error":
				return "", fmt.Errorf("auphonic processing failed: %s", parsed.Data.ErrorMessage)
			case "Processing", "AudioAnalysis", "New":
			default:
			}
		}
	}
}

func (p *auphonicAudioProcessor) downloadResult(ctx context.Context, url string) ([]byte, error) {
	// Separate client with a longer timeout: downloads can take longer than the default request timeout.
	dlClient := &http.Client{Timeout: 5 * time.Minute}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(p.username, p.password)

	resp, err := dlClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to download file: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("download failed http %d: %s", resp.StatusCode, string(body))
	}

	return io.ReadAll(resp.Body)
}

// nullAudioProcessor is a no-op stand-in used when Auphonic credentials aren't configured.
type nullAudioProcessor struct{}

func (p *nullAudioProcessor) ProcessAudio(ctx context.Context, raw []byte, langCode string) ([]byte, error) {
	slog.Info("Skipping audio processing (Auphonic credentials not provided).")
	return raw, nil
}
