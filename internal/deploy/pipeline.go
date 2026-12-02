// Package deploy orchestrates site deployments via a Chain of Responsibility pipeline.
//
// Design Rationale (Why):
// Modeling each deployment as a composable chain of Steps (Preflight -> Sanitize/Materialize
// -> Activate -> EmitEvent) allows static bundles, single-page HTMLs, and optional Docker
// apps to share validation, persistence, metrics instrumentation, and rollback logic
// without branching spaghetti inside HTTP handlers.
//
// Invariants:
//   - Every deployment record transitions to either "ready" or "failed" before returning.
//   - Any step failure short-circuits subsequent steps and records the coded error.
package deploy

import (
	"context"
	"io"
	"log/slog"
	"regexp"
	"time"

	"html-manager/internal/domain"
	"html-manager/internal/events"
	"html-manager/internal/observability"
	fsstore "html-manager/internal/storage/fs"
	"html-manager/internal/store/sqlite"
)

var validSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

type DeployRequest struct {
	Site        domain.Site
	SourceType  string // "tarball" | "html" | "compose"
	HTMLContent string
	TarStream   io.Reader
	TriggeredBy string
}

type DeployContext struct {
	Req        DeployRequest
	Deployment domain.Deployment
	Artifact   string
	Checksum   string
}

type NextFunc func(ctx context.Context, dctx *DeployContext) error
type Step func(ctx context.Context, dctx *DeployContext, next NextFunc) error

// TimedStep is a seamless instrumentation decorator that logs step duration and
// errors without altering step business logic.
func TimedStep(name string, logger *slog.Logger, step Step) Step {
	return func(ctx context.Context, dctx *DeployContext, next NextFunc) error {
		start := time.Now()
		err := step(ctx, dctx, next)
		logger.Info("deploy.step",
			"trace_id", observability.TraceIDFromContext(ctx),
			"step", name,
			"site", dctx.Req.Site.Slug,
			"duration_ms", time.Since(start).Milliseconds(),
			"error", err,
		)
		return err
	}
}

func BuildChain(steps []Step) NextFunc {
	var runner func(idx int) NextFunc
	runner = func(idx int) NextFunc {
		if idx >= len(steps) {
			return func(_ context.Context, _ *DeployContext) error { return nil }
		}
		return func(ctx context.Context, dctx *DeployContext) error {
			return steps[idx](ctx, dctx, runner(idx+1))
		}
	}
	return runner(0)
}

type Engine struct {
	store   *sqlite.Store
	fs      *fsstore.Manager
	driver  domain.RuntimeDriver
	bus     *events.Bus
	logger  *slog.Logger
	metrics *observability.Metrics
}

func NewEngine(
	store *sqlite.Store,
	fs *fsstore.Manager,
	driver domain.RuntimeDriver,
	bus *events.Bus,
	logger *slog.Logger,
	metrics *observability.Metrics,
) *Engine {
	return &Engine{
		store:   store,
		fs:      fs,
		driver:  driver,
		bus:     bus,
		logger:  logger,
		metrics: metrics,
	}
}

func ValidateSlug(slug string) error {
	if !validSlugRe.MatchString(slug) {
		return domain.NewError("INVALID_SLUG", "slug must match ^[a-z0-9][a-z0-9-]{0,62}$", nil)
	}
	return nil
}

func (e *Engine) Execute(ctx context.Context, req DeployRequest) (*domain.Deployment, error) {
	if err := ValidateSlug(req.Site.Slug); err != nil {
		return nil, err
	}
	if req.TriggeredBy == "" {
		req.TriggeredBy = "api"
	}

	ver, err := e.store.NextDeploymentVersion(req.Site.ID)
	if err != nil {
		return nil, err
	}

	dctx := &DeployContext{
		Req: req,
		Deployment: domain.Deployment{
			SiteID:      req.Site.ID,
			SiteSlug:    req.Site.Slug,
			Version:     ver,
			Status:      domain.DeployBuilding,
			SourceType:  req.SourceType,
			TriggeredBy: req.TriggeredBy,
		},
	}

	if err := e.store.CreateDeployment(&dctx.Deployment); err != nil {
		return nil, err
	}

	steps := []Step{
		TimedStep("preflight", e.logger, e.preflightStep),
		TimedStep("materialize", e.logger, e.materializeStep),
		TimedStep("activate", e.logger, e.activateStep),
	}

	if err := BuildChain(steps)(ctx, dctx); err != nil {
		_ = e.store.UpdateDeploymentStatus(dctx.Deployment.ID, domain.DeployFailed, err.Error())
		dctx.Deployment.Status = domain.DeployFailed
		dctx.Deployment.ErrorMessage = err.Error()
		e.metrics.RecordDeploy(string(req.Site.Type), string(domain.DeployFailed))
		e.bus.Publish(ctx, domain.Event{
			Type:     "deploy.failed",
			SiteSlug: req.Site.Slug,
			DeployID: dctx.Deployment.ID,
			Payload:  map[string]any{"version": ver, "error": err.Error()},
		})
		return &dctx.Deployment, err
	}

	_ = e.store.UpdateDeploymentStatus(dctx.Deployment.ID, domain.DeployReady, "")
	dctx.Deployment.Status = domain.DeployReady
	e.metrics.RecordDeploy(string(req.Site.Type), string(domain.DeployReady))
	e.bus.Publish(ctx, domain.Event{
		Type:     "deploy.ready",
		SiteSlug: req.Site.Slug,
		DeployID: dctx.Deployment.ID,
		Payload:  map[string]any{"version": ver, "type": req.Site.Type},
	})
	return &dctx.Deployment, nil
}

func (e *Engine) preflightStep(ctx context.Context, dctx *DeployContext, next NextFunc) error {
	switch dctx.Req.Site.Type {
	case domain.SiteTypeStatic, domain.SiteTypeSinglePage:
		// Supported unconditionally in pure Go mode.
	case domain.SiteTypeDockerApp:
		if !e.driver.Enabled() {
			return domain.NewError("DOCKER_DISABLED", "cannot deploy docker_app when DOCKER_ENABLED is off", nil)
		}
	case domain.SiteTypeNextJS, domain.SiteTypeVite, domain.SiteTypeVue:
		return domain.NewError("TYPE_RESERVED", "framework build deployment is reserved for a future phase", nil)
	default:
		return domain.NewError("UNSUPPORTED_TYPE", "unsupported site type", nil)
	}
	return next(ctx, dctx)
}

func (e *Engine) materializeStep(ctx context.Context, dctx *DeployContext, next NextFunc) error {
	switch dctx.Req.Site.Type {
	case domain.SiteTypeSinglePage:
		dir, sum, err := e.fs.WriteSinglePage(dctx.Req.Site.Slug, dctx.Req.HTMLContent)
		if err != nil {
			return domain.NewError("FS_WRITE_FAILED", "failed to write single page html", err)
		}
		dctx.Artifact = dir
		dctx.Checksum = sum
	case domain.SiteTypeStatic:
		if dctx.Req.TarStream == nil {
			return domain.NewError("MISSING_BUNDLE", "static site deployment requires a .tar.gz bundle", nil)
		}
		dir, sum, err := e.fs.ExtractTarGzSafe(dctx.Req.Site.Slug, dctx.Req.TarStream)
		if err != nil {
			return domain.NewError("BUNDLE_EXTRACT_FAILED", err.Error(), err)
		}
		dctx.Artifact = dir
		dctx.Checksum = sum
	case domain.SiteTypeDockerApp:
		if err := e.driver.Deploy(ctx, dctx.Req.Site, dctx.Deployment); err != nil {
			return err
		}
	}
	return next(ctx, dctx)
}

func (e *Engine) activateStep(ctx context.Context, dctx *DeployContext, next NextFunc) error {
	if err := e.store.ActivateDeployment(dctx.Req.Site.ID, dctx.Deployment.ID); err != nil {
		return domain.NewError("ACTIVATE_FAILED", "failed to update active deployment", err)
	}
	return next(ctx, dctx)
}
