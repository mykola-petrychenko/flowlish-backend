package gcs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"flowlishapi/internal/config"
	"flowlishapi/internal/core/ports"
)

type storageServiceImpl struct {
	client     *storage.Client
	bucketName string
}

func NewStorageService(ctx context.Context, cfg config.WorkerConfig) (ports.StorageService, error) {
	var opts []option.ClientOption
	if cfg.Environment == "local" && cfg.CredentialsFile != "" {
		opts = append(opts, option.WithCredentialsFile(cfg.CredentialsFile))
	}

	client, err := storage.NewClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create storage client: %w", err)
	}
	slog.Info("GCS Storage Service connected", "bucket", cfg.StorageBucket)
	return &storageServiceImpl{
		client:     client,
		bucketName: cfg.StorageBucket,
	}, nil
}

// UploadAudio uploads audio data to GCS as WAV and returns its public URL.
func (s *storageServiceImpl) UploadAudio(ctx context.Context, audioData []byte, filename string) (string, error) {
	slog.Info("Uploading to GCS...",
		"filename", filename,
		"bucket", s.bucketName,
		"size_bytes", len(audioData))

	obj := s.client.Bucket(s.bucketName).Object(filename)
	writer := obj.NewWriter(ctx)
	writer.ContentType = "audio/wav"

	if _, err := writer.Write(audioData); err != nil {
		_ = writer.Close()
		return "", fmt.Errorf("failed to write audio data to bucket: %w", err)
	}

	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("failed to close storage writer: %w", err)
	}

	url := fmt.Sprintf("https://storage.googleapis.com/%s/%s", s.bucketName, filename)
	slog.Info("Upload to GCS successful", "url", url)
	return url, nil
}

// GenerateFilename builds a GCS object path keyed by the dialogue hash, so the audio stays tied to that specific dialogue text.
func (s *storageServiceImpl) GenerateFilename(word string, dialogueHash string, lineIdx int, langCode string) string {
	cleanWord := strings.ReplaceAll(word, " ", "_")
	cleanWord = strings.ReplaceAll(cleanWord, "/", "-")

	shortHash := dialogueHash
	if len(dialogueHash) > 12 {
		shortHash = dialogueHash[:12]
	}

	return fmt.Sprintf("audio/%s_%s_%d_%s.wav", cleanWord, shortHash, lineIdx, langCode)
}

// DeleteAudioByPrefix removes every object under prefix, continuing past individual failures.
func (s *storageServiceImpl) DeleteAudioByPrefix(ctx context.Context, prefix string) error {
	slog.Warn("Starting GCS deletion...", "prefix", prefix)
	b := s.client.Bucket(s.bucketName)
	it := b.Objects(ctx, &storage.Query{Prefix: prefix})
	deletedCount := 0

	for {
		objAttrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return fmt.Errorf("failed to iterate objects for deletion (prefix: %s): %w", prefix, err)
		}

		if err := b.Object(objAttrs.Name).Delete(ctx); err != nil {
			slog.Error("Failed to delete specific GCS object, continuing...", "object", objAttrs.Name, "error", err)
		} else {
			deletedCount++
		}
	}
	slog.Warn("GCS deletion complete", "prefix", prefix, "files_deleted", deletedCount)
	return nil
}
