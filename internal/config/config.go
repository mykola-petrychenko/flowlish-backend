package config

import (
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

// Config holds every environment variable used across the app's binaries.
type Config struct {
	Environment        string
	GCPProjectID       string
	StorageBucket      string
	CredentialsFile    string
	FirestoreDb        string
	APIPort            string
	DeepSeekAPIKey     string
	SeederJSONFile     string
	AuphonicUsername   string
	AuphonicPassword   string
	AuphonicPresetUUID string
}

// APIConfig is the subset of Config needed by the API server.
type APIConfig struct {
	Port            string
	GCPProjectID    string
	CredentialsFile string
	FirestoreDb     string
}

// WorkerConfig is the subset of Config needed by the worker.
type WorkerConfig struct {
	Environment        string
	GCPProjectID       string
	StorageBucket      string
	CredentialsFile    string
	FirestoreDb        string
	DeepSeekAPIKey     string
	AuphonicUsername   string
	AuphonicPassword   string
	AuphonicPresetUUID string
}

// SeederConfig is the subset of Config needed by the seeder and migrator.
type SeederConfig struct {
	GCPProjectID    string
	CredentialsFile string
	FirestoreDb     string
	SeederJSONFile  string
	StorageBucket   string
	Environment     string
}

// LoadConfig loads configuration from environment variables (and .env in local dev).
func LoadConfig() (*Config, error) {
	_ = godotenv.Load()

	env := getEnv("ENV", "local")
	if kService, ok := os.LookupEnv("K_SERVICE"); ok {
		slog.Info("Detected GCP Cloud Run environment", "k_service", kService)
		env = "production"
	}

	cfg := &Config{
		Environment:        env,
		GCPProjectID:       getEnv("GCP_PROJECT_ID", ""),
		StorageBucket:      getEnv("GCP_STORAGE_BUCKET", ""),
		CredentialsFile:    getEnv("GCP_CREDENTIALS_FILE", ""),
		APIPort:            getEnv("PORT", "8080"),
		DeepSeekAPIKey:     getEnv("DEEPSEEK_API_KEY", ""),
		SeederJSONFile:     getEnv("SEEDER_JSON_FILE", "data/generated_seed_words.json"),
		AuphonicUsername:   getEnv("AUPHONIC_USERNAME", ""),
		AuphonicPassword:   getEnv("AUPHONIC_PASSWORD", ""),
		AuphonicPresetUUID: getEnv("AUPHONIC_PRESET_UUID", ""),
	}

	if cfg.Environment == "local" {
		cfg.FirestoreDb = getEnv("GCP_FIRESTORE_DB_LOCAL", "develop")
	} else {
		// Production runs on GCP's ambient credentials, not a local key file.
		cfg.CredentialsFile = ""
		cfg.FirestoreDb = getEnv("GCP_FIRESTORE_DB_PROD", "production")
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func (c *Config) GetAPIConfig() APIConfig {
	return APIConfig{
		Port:            c.APIPort,
		GCPProjectID:    c.GCPProjectID,
		CredentialsFile: c.CredentialsFile,
		FirestoreDb:     c.FirestoreDb,
	}
}

func (c *Config) GetWorkerConfig() WorkerConfig {
	return WorkerConfig{
		Environment:        c.Environment,
		GCPProjectID:       c.GCPProjectID,
		StorageBucket:      c.StorageBucket,
		CredentialsFile:    c.CredentialsFile,
		FirestoreDb:        c.FirestoreDb,
		DeepSeekAPIKey:     c.DeepSeekAPIKey,
		AuphonicUsername:   c.AuphonicUsername,
		AuphonicPassword:   c.AuphonicPassword,
		AuphonicPresetUUID: c.AuphonicPresetUUID,
	}
}

func (c *Config) GetSeederConfig() SeederConfig {
	return SeederConfig{
		GCPProjectID:    c.GCPProjectID,
		CredentialsFile: c.CredentialsFile,
		FirestoreDb:     c.FirestoreDb,
		SeederJSONFile:  c.SeederJSONFile,
		StorageBucket:   c.StorageBucket,
		Environment:     c.Environment,
	}
}

func (c *APIConfig) Validate() error {
	var missing []string
	if c.GCPProjectID == "" {
		missing = append(missing, "GCP_PROJECT_ID")
	}
	// Port and FirestoreDb always have defaults, so they're not checked here.
	if len(missing) > 0 {
		return fmt.Errorf("missing required API env variables: %s", strings.Join(missing, ", "))
	}
	return nil
}

// Validate checks that all required Worker env variables are set.
func (c *WorkerConfig) Validate() error {
	var missing []string
	if c.GCPProjectID == "" {
		missing = append(missing, "GCP_PROJECT_ID")
	}
	if c.StorageBucket == "" {
		missing = append(missing, "GCP_STORAGE_BUCKET")
	}
	if c.DeepSeekAPIKey == "" {
		missing = append(missing, "DEEPSEEK_API_KEY")
	}

	if len(missing) > 0 {
		return fmt.Errorf("missing required Worker env variables: %s", strings.Join(missing, ", "))
	}
	return nil
}
