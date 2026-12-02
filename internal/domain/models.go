// Package domain defines the core entities, error codes, and port interfaces shared
// across storage, deployment pipeline, runtime drivers, and HTTP/CLI transports.
//
// Design Rationale (Why):
// Separating Site (routing, ownership, type) from Deployment (immutable versioned release,
// checksum, rollback target) avoids the single-table limitation of the original prototype
// and enables deterministic rollbacks without mutating live site metadata.
// Defining RuntimeDriver and Notifier as minimal interfaces here guarantees that Docker
// and external notification protocols (e.g. ntfy) remain strictly optional plugins.
//
// Invariants:
//   - Site.Type must be one of the supported types (or reserved future framework types).
//   - Deployment.Version is strictly monotonically increasing per Site.
//   - Domain errors carry stable machine-readable Codes for JSON CLI & API contracts.
package domain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

type SiteType string

const (
	SiteTypeStatic     SiteType = "static"
	SiteTypeSinglePage SiteType = "single_page"
	SiteTypeDockerApp  SiteType = "docker_app"

	// Reserved extension slots for future build-integrated deployments (not implemented in Phase 1).
	SiteTypeNextJS SiteType = "nextjs"
	SiteTypeVite   SiteType = "vite"
	SiteTypeVue    SiteType = "vue"
)

type DeploymentStatus string

const (
	DeployPending    DeploymentStatus = "pending"
	DeployBuilding   DeploymentStatus = "building"
	DeployReady      DeploymentStatus = "ready"
	DeployFailed     DeploymentStatus = "failed"
	DeployRolledBack DeploymentStatus = "rolled_back"
)

type Site struct {
	ID                 int64     `json:"id"`
	Slug               string    `json:"slug"`
	Title              string    `json:"title"`
	Type               SiteType  `json:"type"`
	Description        string    `json:"description,omitempty"`
	Owner              string    `json:"owner,omitempty"`
	AccessPolicy       string    `json:"access_policy"`
	ActiveDeploymentID int64     `json:"active_deployment_id,omitempty"`
	RuntimeConfig      string    `json:"runtime_config,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type Deployment struct {
	ID           int64            `json:"id"`
	SiteID       int64            `json:"site_id"`
	SiteSlug     string           `json:"site_slug,omitempty"`
	Version      int              `json:"version"`
	Status       DeploymentStatus `json:"status"`
	SourceType   string           `json:"source_type"`
	ArtifactPath string           `json:"artifact_path,omitempty"`
	Checksum     string           `json:"checksum,omitempty"`
	LogPath      string           `json:"log_path,omitempty"`
	TriggeredBy  string           `json:"triggered_by"`
	ErrorMessage string           `json:"error_message,omitempty"`
	CreatedAt    time.Time        `json:"created_at"`
	FinishedAt   *time.Time       `json:"finished_at,omitempty"`
}

type APIToken struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	TokenHash  string     `json:"-"`
	Role       string     `json:"role"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

type WebhookConfig struct {
	ID          int64     `json:"id"`
	SiteID      int64     `json:"site_id,omitempty"`
	Direction   string    `json:"direction"`
	Provider    string    `json:"provider"`
	SecretOrURL string    `json:"secret_or_url"`
	Events      string    `json:"events"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
}

type Capabilities struct {
	Version       string   `json:"version"`
	DockerEnabled bool     `json:"docker_enabled"`
	SupportedType []string `json:"supported_types"`
	ReservedTypes []string `json:"reserved_types"`
	ListenAddr    string   `json:"listen_addr"`
}

type RuntimeStatus struct {
	Running bool   `json:"running"`
	State   string `json:"state"`
	Detail  string `json:"detail,omitempty"`
}

// RuntimeDriver abstracts container orchestration so the Go server operates
// with zero external dependencies when Docker is disabled.
type RuntimeDriver interface {
	Enabled() bool
	Name() string
	Deploy(ctx context.Context, site Site, dep Deployment) error
	Rollback(ctx context.Context, site Site, target Deployment) error
	Status(ctx context.Context, site Site) (RuntimeStatus, error)
	Logs(ctx context.Context, site Site, tail int) (io.ReadCloser, error)
}

type Event struct {
	Type      string         `json:"type"`
	SiteSlug  string         `json:"site_slug,omitempty"`
	DeployID  int64          `json:"deployment_id,omitempty"`
	Timestamp time.Time      `json:"timestamp"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// Notification represents a standard outbound alert message.
type Notification struct {
	Title    string            `json:"title"`
	Message  string            `json:"message"`
	Priority string            `json:"priority,omitempty"`
	Tags     []string          `json:"tags,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// Notifier defines the standard outbound notification protocol interface
// (e.g. ntfy HTTP or generic JSON webhook) without binding to a concrete server.
type Notifier interface {
	Provider() string
	Send(ctx context.Context, n Notification) error
}

// CodedError carries a stable machine-readable code for structured JSON CLI/API output.
type CodedError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Err     error  `json:"-"`
}

func (e *CodedError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s (%v)", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *CodedError) Unwrap() error { return e.Err }

func NewError(code, msg string, err error) *CodedError {
	return &CodedError{Code: code, Message: msg, Err: err}
}

func ErrorCode(err error) string {
	var ce *CodedError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return "INTERNAL_ERROR"
}
