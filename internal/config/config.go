// Package config centralizes runtime configuration for the unified SiteHub server.
//
// Design Rationale (Why):
// Keeping all environment lookups in one immutable struct prevents scattered os.Getenv
// calls across packages and makes optional capabilities (such as DOCKER_ENABLED) explicit
// at startup rather than failing mid-request.
//
// Invariants:
//   - Port always defaults to "9010" (matching the retired display service) or PORT env.
//   - SitesDir and DBPath are resolved relative to the working directory if not absolute.
//   - DockerEnabled accepts "auto", "true", or "false" (default "auto").
package config

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	Host          string
	Port          string
	GinMode       string
	SiteName      string
	AuthorName    string
	DBPath        string
	SitesDir      string
	ArtifactsDir  string
	DockerEnabled string
	DockerSocket  string
	AdminToken    string
}

func Load() *Config {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file found, using environment variables and defaults")
	}

	dataDir := getEnv("DATA_DIR", "./data")
	cfg := &Config{
		Host:          getEnv("HOST", "0.0.0.0"),
		Port:          getEnv("PORT", "9010"),
		GinMode:       getEnv("GIN_MODE", "release"),
		SiteName:      getEnv("SITE_NAME", "SiteHub · 内网静态与服务控制面"),
		AuthorName:    getEnv("AUTHOR_NAME", "intranet"),
		DBPath:        getEnv("DB_PATH", filepath.Join(dataDir, "sitehub.db")),
		SitesDir:      getEnv("SITES_DIR", filepath.Join(dataDir, "sites")),
		ArtifactsDir:  getEnv("ARTIFACTS_DIR", filepath.Join(dataDir, "artifacts")),
		DockerEnabled: strings.ToLower(getEnv("DOCKER_ENABLED", "auto")),
		DockerSocket:  getEnv("DOCKER_SOCKET", "/var/run/docker.sock"),
		AdminToken:    os.Getenv("ADMIN_TOKEN"),
	}
	return cfg
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
