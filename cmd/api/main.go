package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"flowlishapi/internal/api"
	"flowlishapi/internal/app"
	"flowlishapi/internal/config"
	"flowlishapi/internal/storage/firestore"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)

	cfg, err := config.LoadConfig()
	if err != nil {
		logger.Error("FATAL: failed to load configuration", "error", err)
		os.Exit(1)
	}
	apiCfg := cfg.GetAPIConfig()

	if err := apiCfg.Validate(); err != nil {
		logger.Error("FATAL: failed API config validation", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	fsClient, err := firestore.NewFirestoreClient(ctx, apiCfg.FirestoreDb, cfg.Environment, apiCfg.CredentialsFile)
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

	dictService := app.NewDictionaryService(dictRepo)

	logger.Info("Starting to load dictionary cache...")
	if err := dictService.LoadData(ctx); err != nil {
		logger.Error("FATAL: failed to load dictionary cache", "error", err)
		os.Exit(1)
	}
	logger.Info("Dictionary cache loaded successfully.")

	batchService := app.NewMobileBatchService(dictService)

	router := api.SetupRoutes(dictService, batchService)

	httpServer := &http.Server{
		Addr:         ":" + apiCfg.Port,
		Handler:      router,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("HTTP API server starting", "address", httpServer.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP server failed", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("Shutdown signal received, gracefully shutting down server...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("HTTP server shutdown failed", "error", err)
	}

	logger.Info("Server stopped gracefully")
}
