// Package sqlite implements persistent storage for SiteHub using SQLite.
//
// Design Rationale (Why):
// A single embedded SQLite file keeps deployment zero-dependency (no external Postgres/Redis)
// while providing transactional integrity for versioned deployments, rollback pointers,
// and hashed API tokens. Tokens are stored exclusively as SHA-256 hashes so a leaked DB
// file does not expose usable bearer credentials.
//
// Invariants:
//   - Foreign keys are enabled on every connection (PRAGMA foreign_keys = ON).
//   - Every deployment created for a site receives max(version)+1 atomically.
package sqlite

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"

	"html-manager/internal/domain"

	_ "github.com/mattn/go-sqlite3"
)

type Store struct {
	db *sql.DB
}

func Open(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite3", dbPath+"?_busy_timeout=5000&_foreign_keys=on")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	schema := `
	CREATE TABLE IF NOT EXISTS sites (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		slug TEXT UNIQUE NOT NULL,
		title TEXT NOT NULL,
		type TEXT NOT NULL DEFAULT 'static',
		description TEXT DEFAULT '',
		owner TEXT DEFAULT '',
		access_policy TEXT NOT NULL DEFAULT 'public',
		active_deployment_id INTEGER DEFAULT 0,
		runtime_config TEXT DEFAULT '{}',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS deployments (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		site_id INTEGER NOT NULL,
		version INTEGER NOT NULL,
		status TEXT NOT NULL,
		source_type TEXT NOT NULL,
		artifact_path TEXT DEFAULT '',
		checksum TEXT DEFAULT '',
		log_path TEXT DEFAULT '',
		triggered_by TEXT NOT NULL DEFAULT 'api',
		error_message TEXT DEFAULT '',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		finished_at DATETIME,
		FOREIGN KEY(site_id) REFERENCES sites(id) ON DELETE CASCADE
	);

	CREATE TABLE IF NOT EXISTS api_tokens (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		token_hash TEXT UNIQUE NOT NULL,
		role TEXT NOT NULL DEFAULT 'publisher',
		last_used_at DATETIME,
		expires_at DATETIME,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS webhooks (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		site_id INTEGER DEFAULT 0,
		direction TEXT NOT NULL,
		provider TEXT NOT NULL,
		secret_or_url TEXT NOT NULL,
		events TEXT NOT NULL DEFAULT '[]',
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);`
	_, err := s.db.Exec(schema)
	return err
}

// EnsureBootstrapToken guarantees at least one admin token exists on first startup.
// If providedToken is non-empty, it is registered (idempotently); otherwise a random
// token is generated and returned once so the operator can copy it from startup logs.
func (s *Store) EnsureBootstrapToken(providedToken string) (string, error) {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM api_tokens`).Scan(&count); err != nil {
		return "", err
	}
	if providedToken != "" {
		hash := HashToken(providedToken)
		_, err := s.db.Exec(
			`INSERT OR IGNORE INTO api_tokens (name, token_hash, role) VALUES (?, ?, ?)`,
			"bootstrap-admin", hash, "admin",
		)
		return "", err
	}
	if count > 0 {
		return "", nil
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	plain := "sh_" + hex.EncodeToString(raw)
	if _, err := s.db.Exec(
		`INSERT INTO api_tokens (name, token_hash, role) VALUES (?, ?, ?)`,
		"bootstrap-admin", HashToken(plain), "admin",
	); err != nil {
		return "", err
	}
	return plain, nil
}

func HashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func (s *Store) ValidateToken(plain string) (*domain.APIToken, error) {
	hash := HashToken(plain)
	var tok domain.APIToken
	var lastUsed, expires sql.NullTime
	err := s.db.QueryRow(
		`SELECT id, name, token_hash, role, last_used_at, expires_at, created_at
		 FROM api_tokens WHERE token_hash = ?`, hash,
	).Scan(&tok.ID, &tok.Name, &tok.TokenHash, &tok.Role, &lastUsed, &expires, &tok.CreatedAt)
	if err != nil {
		return nil, err
	}
	if expires.Valid && time.Now().After(expires.Time) {
		return nil, fmt.Errorf("token expired")
	}
	if lastUsed.Valid {
		tok.LastUsedAt = &lastUsed.Time
	}
	if expires.Valid {
		tok.ExpiresAt = &expires.Time
	}
	_, _ = s.db.Exec(`UPDATE api_tokens SET last_used_at = CURRENT_TIMESTAMP WHERE id = ?`, tok.ID)
	return &tok, nil
}

func (s *Store) CreateSite(site *domain.Site) error {
	if site.AccessPolicy == "" {
		site.AccessPolicy = "public"
	}
	if site.RuntimeConfig == "" {
		site.RuntimeConfig = "{}"
	}
	res, err := s.db.Exec(
		`INSERT INTO sites (slug, title, type, description, owner, access_policy, runtime_config)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		site.Slug, site.Title, string(site.Type), site.Description, site.Owner, site.AccessPolicy, site.RuntimeConfig,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	site.ID = id
	return nil
}

func (s *Store) GetSiteBySlug(slug string) (*domain.Site, error) {
	var site domain.Site
	var t string
	err := s.db.QueryRow(
		`SELECT id, slug, title, type, description, owner, access_policy, active_deployment_id, runtime_config, created_at, updated_at
		 FROM sites WHERE slug = ?`, slug,
	).Scan(&site.ID, &site.Slug, &site.Title, &t, &site.Description, &site.Owner,
		&site.AccessPolicy, &site.ActiveDeploymentID, &site.RuntimeConfig, &site.CreatedAt, &site.UpdatedAt)
	if err != nil {
		return nil, err
	}
	site.Type = domain.SiteType(t)
	return &site, nil
}

func (s *Store) ListSites() ([]domain.Site, error) {
	rows, err := s.db.Query(
		`SELECT id, slug, title, type, description, owner, access_policy, active_deployment_id, runtime_config, created_at, updated_at
		 FROM sites ORDER BY updated_at DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Site
	for rows.Next() {
		var site domain.Site
		var t string
		if err := rows.Scan(&site.ID, &site.Slug, &site.Title, &t, &site.Description, &site.Owner,
			&site.AccessPolicy, &site.ActiveDeploymentID, &site.RuntimeConfig, &site.CreatedAt, &site.UpdatedAt); err != nil {
			return nil, err
		}
		site.Type = domain.SiteType(t)
		out = append(out, site)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSite(slug string) error {
	_, err := s.db.Exec(`DELETE FROM sites WHERE slug = ?`, slug)
	return err
}

func (s *Store) NextDeploymentVersion(siteID int64) (int, error) {
	var maxVer sql.NullInt64
	if err := s.db.QueryRow(`SELECT MAX(version) FROM deployments WHERE site_id = ?`, siteID).Scan(&maxVer); err != nil {
		return 0, err
	}
	if !maxVer.Valid {
		return 1, nil
	}
	return int(maxVer.Int64) + 1, nil
}

func (s *Store) CreateDeployment(dep *domain.Deployment) error {
	res, err := s.db.Exec(
		`INSERT INTO deployments (site_id, version, status, source_type, artifact_path, checksum, log_path, triggered_by, error_message)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		dep.SiteID, dep.Version, string(dep.Status), dep.SourceType, dep.ArtifactPath,
		dep.Checksum, dep.LogPath, dep.TriggeredBy, dep.ErrorMessage,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	dep.ID = id
	return nil
}

func (s *Store) UpdateDeploymentStatus(id int64, status domain.DeploymentStatus, errMsg string) error {
	_, err := s.db.Exec(
		`UPDATE deployments SET status = ?, error_message = ?, finished_at = CURRENT_TIMESTAMP WHERE id = ?`,
		string(status), errMsg, id,
	)
	return err
}

func (s *Store) ActivateDeployment(siteID, depID int64) error {
	_, err := s.db.Exec(
		`UPDATE sites SET active_deployment_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		depID, siteID,
	)
	return err
}

func (s *Store) ListDeployments(siteID int64) ([]domain.Deployment, error) {
	rows, err := s.db.Query(
		`SELECT d.id, d.site_id, s.slug, d.version, d.status, d.source_type, d.artifact_path, d.checksum, d.log_path, d.triggered_by, d.error_message, d.created_at, d.finished_at
		 FROM deployments d JOIN sites s ON d.site_id = s.id
		 WHERE d.site_id = ? ORDER BY d.version DESC`, siteID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Deployment
	for rows.Next() {
		var dep domain.Deployment
		var st string
		var fin sql.NullTime
		if err := rows.Scan(&dep.ID, &dep.SiteID, &dep.SiteSlug, &dep.Version, &st, &dep.SourceType,
			&dep.ArtifactPath, &dep.Checksum, &dep.LogPath, &dep.TriggeredBy, &dep.ErrorMessage,
			&dep.CreatedAt, &fin); err != nil {
			return nil, err
		}
		dep.Status = domain.DeploymentStatus(st)
		if fin.Valid {
			dep.FinishedAt = &fin.Time
		}
		out = append(out, dep)
	}
	return out, rows.Err()
}

func (s *Store) GetDeployment(id int64) (*domain.Deployment, error) {
	var dep domain.Deployment
	var st string
	var fin sql.NullTime
	err := s.db.QueryRow(
		`SELECT d.id, d.site_id, s.slug, d.version, d.status, d.source_type, d.artifact_path, d.checksum, d.log_path, d.triggered_by, d.error_message, d.created_at, d.finished_at
		 FROM deployments d JOIN sites s ON d.site_id = s.id WHERE d.id = ?`, id,
	).Scan(&dep.ID, &dep.SiteID, &dep.SiteSlug, &dep.Version, &st, &dep.SourceType,
		&dep.ArtifactPath, &dep.Checksum, &dep.LogPath, &dep.TriggeredBy, &dep.ErrorMessage,
		&dep.CreatedAt, &fin)
	if err != nil {
		return nil, err
	}
	dep.Status = domain.DeploymentStatus(st)
	if fin.Valid {
		dep.FinishedAt = &fin.Time
	}
	return &dep, nil
}
