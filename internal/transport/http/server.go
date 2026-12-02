// Package http implements the Gin HTTP transport, middleware chain, static site
// path routing (/s/:slug/ and migrated /domains/*), and REST API for SiteHub.
//
// Design Rationale (Why):
// Combining the embedded control-plane UI, nginx-compatible /_list/ directory API,
// safe host-FS static serving, and authenticated /api/v1 endpoints in one Gin router
// eliminates the separate nginx container (display) and avoids bind-mount inode issues.
//
// Invariants:
//   - /s/:slug without a trailing slash always 301-redirects to /s/:slug/ so relative
//     asset references (./assets/...) resolve under the site prefix.
//   - All mutating /api/v1 and /api/v1/docker routes require a valid Bearer token.
package http

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"html-manager/internal/assets"
	"html-manager/internal/config"
	"html-manager/internal/deploy"
	"html-manager/internal/domain"
	"html-manager/internal/observability"
	rt "html-manager/internal/runtime"
	fsstore "html-manager/internal/storage/fs"
	"html-manager/internal/store/sqlite"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

type Server struct {
	cfg     *config.Config
	store   *sqlite.Store
	fs      *fsstore.Manager
	engine  *deploy.Engine
	driver  domain.RuntimeDriver
	logger  *slog.Logger
	metrics *observability.Metrics
	version string
}

func NewServer(
	cfg *config.Config,
	store *sqlite.Store,
	fsMgr *fsstore.Manager,
	engine *deploy.Engine,
	driver domain.RuntimeDriver,
	logger *slog.Logger,
	metrics *observability.Metrics,
	version string,
) *Server {
	return &Server{
		cfg:     cfg,
		store:   store,
		fs:      fsMgr,
		engine:  engine,
		driver:  driver,
		logger:  logger,
		metrics: metrics,
		version: version,
	}
}

func (s *Server) Router() *gin.Engine {
	gin.SetMode(s.cfg.GinMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(cors.New(cors.Config{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Authorization", "X-Trace-ID"},
		ExposeHeaders:    []string{"Content-Length", "X-Trace-ID"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))
	r.Use(s.traceAndMetricsMiddleware())

	// Health and Prometheus metrics
	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "version": s.version, "docker_enabled": s.driver.Enabled()})
	})
	r.GET("/metrics", func(c *gin.Context) {
		c.String(http.StatusOK, s.metrics.PrometheusText())
	})

	// Embedded control-plane UIs & docs
	r.GET("/", s.serveEmbeddedHTML("ui/00-index.html"))
	r.GET("/00-index.html", s.serveEmbeddedHTML("ui/00-index.html"))
	r.GET("/00-md.html", s.serveEmbeddedHTML("ui/00-md.html"))
	r.GET("/00-services.html", s.serveEmbeddedHTML("ui/00-services.html"))
	r.GET("/docs", s.serveEmbeddedHTML("ui/docs.html"))
	r.GET("/downloads/skill.zip", s.serveSkillZip)

	// Nginx-compatible autoindex JSON endpoint for 00-index.html
	r.GET("/_list/*dir", s.handleAutoIndex)
	r.GET("/_list", s.handleAutoIndex)

	// Path-routed static sites (/s/<slug>/) with mandatory trailing-slash redirect
	r.GET("/s/:slug", func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "/s/"+c.Param("slug")+"/")
	})
	r.GET("/s/:slug/*filepath", s.handleServeSite)
	r.GET("/page/:slug", s.handleServeSinglePage)

	// Public capabilities & git webhook
	v1 := r.Group("/api/v1")
	{
		v1.GET("/capabilities", s.handleCapabilities)
		v1.POST("/webhooks/git/:slug", s.handleGitWebhook)

		authed := v1.Group("")
		authed.Use(s.bearerAuthMiddleware())
		{
			authed.GET("/check", s.handleCheck)
			authed.GET("/fs/tree", s.handleFSTree)

			authed.GET("/sites", s.handleListSites)
			authed.POST("/sites", s.handleCreateSite)
			authed.GET("/sites/:slug", s.handleGetSite)
			authed.DELETE("/sites/:slug", s.handleDeleteSite)

			authed.POST("/sites/:slug/deployments", s.handleDeploy)
			authed.GET("/sites/:slug/deployments", s.handleListDeployments)
			authed.GET("/deployments/:id", s.handleGetDeployment)

			authed.GET("/docker/containers", s.handleDockerContainers)
			authed.POST("/docker/containers/:id/:action", s.handleDockerAction)
		}
	}

	// Fallback to data/sites/ so migrated /domains/... URLs resolve transparently
	r.NoRoute(s.handleFallbackStatic)

	return r
}

func (s *Server) traceAndMetricsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		traceID := c.GetHeader("X-Trace-ID")
		ctx := observability.WithTraceID(c.Request.Context(), traceID)
		c.Request = c.Request.WithContext(ctx)
		c.Header("X-Trace-ID", observability.TraceIDFromContext(ctx))

		c.Next()

		status := c.Writer.Status()
		s.metrics.RecordHTTP(c.Request.Method, status)
		s.logger.Info("http.request",
			"trace_id", observability.TraceIDFromContext(ctx),
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}
}

func (s *Server) bearerAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		auth := c.GetHeader("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"ok":    false,
				"error": gin.H{"code": "UNAUTHORIZED", "message": "missing Bearer token"},
			})
			return
		}
		plain := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		tok, err := s.store.ValidateToken(plain)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"ok":    false,
				"error": gin.H{"code": "INVALID_TOKEN", "message": "invalid or expired token"},
			})
			return
		}
		c.Set("api_token", tok)
		c.Next()
	}
}

func (s *Server) serveEmbeddedHTML(assetPath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		data, err := fs.ReadFile(assets.FS, assetPath)
		if err != nil {
			c.String(http.StatusNotFound, "asset not found")
			return
		}
		c.Data(http.StatusOK, "text/html; charset=utf-8", data)
	}
}

func (s *Server) serveSkillZip(c *gin.Context) {
	data, err := fs.ReadFile(assets.FS, "dist/skill.zip")
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": gin.H{"code": "NOT_FOUND", "message": "skill.zip not embedded"}})
		return
	}
	filename := fmt.Sprintf("sitehub-skill-%s.zip", s.version)
	c.Header("Content-Disposition", "attachment; filename="+filename)
	c.Data(http.StatusOK, "application/zip", data)
}

func (s *Server) handleAutoIndex(c *gin.Context) {
	dir := strings.TrimPrefix(c.Param("dir"), "/")
	entries, err := s.fs.ListAutoIndex(dir)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, entries)
}

func (s *Server) handleFSTree(c *gin.Context) {
	dir := strings.TrimPrefix(c.Query("dir"), "/")
	entries, err := s.fs.ListAutoIndex(dir)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": gin.H{"code": "FS_NOT_FOUND", "message": err.Error()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": entries})
}

func (s *Server) handleServeSite(c *gin.Context) {
	slug := c.Param("slug")
	rel := strings.TrimPrefix(c.Param("filepath"), "/")
	if rel == "" {
		rel = "index.html"
	}
	s.serveSiteFile(c, filepath.Join(slug, rel))
}

func (s *Server) handleServeSinglePage(c *gin.Context) {
	slug := c.Param("slug")
	s.serveSiteFile(c, filepath.Join(slug, "index.html"))
}

func (s *Server) handleFallbackStatic(c *gin.Context) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		c.Status(http.StatusNotFound)
		return
	}
	rel := strings.TrimPrefix(c.Request.URL.Path, "/")
	if rel == "" {
		c.Status(http.StatusNotFound)
		return
	}
	s.serveSiteFile(c, rel)
}

func (s *Server) serveSiteFile(c *gin.Context, rel string) {
	target, err := s.fs.ResolveSafe(rel)
	if err != nil {
		c.String(http.StatusForbidden, "forbidden")
		return
	}
	info, err := os.Stat(target)
	if err != nil {
		c.String(http.StatusNotFound, "not found")
		return
	}
	if info.IsDir() {
		if !strings.HasSuffix(c.Request.URL.Path, "/") {
			c.Redirect(http.StatusMovedPermanently, c.Request.URL.Path+"/")
			return
		}
		target = filepath.Join(target, "index.html")
		if _, err := os.Stat(target); err != nil {
			c.String(http.StatusNotFound, "index.html not found")
			return
		}
	}
	if strings.HasSuffix(strings.ToLower(target), ".md") {
		c.Header("Content-Type", "text/markdown; charset=utf-8")
	}
	c.File(target)
}

func (s *Server) handleCapabilities(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"ok": true,
		"data": domain.Capabilities{
			Version:       s.version,
			DockerEnabled: s.driver.Enabled(),
			SupportedType: []string{string(domain.SiteTypeStatic), string(domain.SiteTypeSinglePage), string(domain.SiteTypeDockerApp)},
			ReservedTypes: []string{string(domain.SiteTypeNextJS), string(domain.SiteTypeVite), string(domain.SiteTypeVue)},
			ListenAddr:    s.cfg.Host + ":" + s.cfg.Port,
		},
	})
}

func (s *Server) handleCheck(c *gin.Context) {
	tokAny, _ := c.Get("api_token")
	tok, _ := tokAny.(*domain.APIToken)
	c.JSON(http.StatusOK, gin.H{
		"ok": true,
		"data": gin.H{
			"version":        s.version,
			"docker_enabled": s.driver.Enabled(),
			"driver":         s.driver.Name(),
			"token_name":     tok.Name,
			"token_role":     tok.Role,
		},
	})
}

func (s *Server) handleListSites(c *gin.Context) {
	sites, err := s.store.ListSites()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": gin.H{"code": "DB_ERROR", "message": err.Error()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": sites})
}

func (s *Server) handleCreateSite(c *gin.Context) {
	var body struct {
		Slug        string          `json:"slug" binding:"required"`
		Title       string          `json:"title" binding:"required"`
		Type        domain.SiteType `json:"type"`
		Description string          `json:"description"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": gin.H{"code": "BAD_REQUEST", "message": err.Error()}})
		return
	}
	if err := deploy.ValidateSlug(body.Slug); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": gin.H{"code": domain.ErrorCode(err), "message": err.Error()}})
		return
	}
	if body.Type == "" {
		body.Type = domain.SiteTypeStatic
	}
	tokAny, _ := c.Get("api_token")
	tok, _ := tokAny.(*domain.APIToken)
	site := &domain.Site{
		Slug:        body.Slug,
		Title:       body.Title,
		Type:        body.Type,
		Description: body.Description,
		Owner:       tok.Name,
	}
	if err := s.store.CreateSite(site); err != nil {
		c.JSON(http.StatusConflict, gin.H{"ok": false, "error": gin.H{"code": "SITE_EXISTS", "message": err.Error()}})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"ok": true, "data": site})
}

func (s *Server) handleGetSite(c *gin.Context) {
	site, err := s.store.GetSiteBySlug(c.Param("slug"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": gin.H{"code": "SITE_NOT_FOUND", "message": "site not found"}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": site})
}

func (s *Server) handleDeleteSite(c *gin.Context) {
	if err := s.store.DeleteSite(c.Param("slug")); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": gin.H{"code": "DB_ERROR", "message": err.Error()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleDeploy(c *gin.Context) {
	slug := c.Param("slug")
	site, err := s.store.GetSiteBySlug(slug)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": gin.H{"code": "SITE_NOT_FOUND", "message": "site not found"}})
		return
	}

	req := deploy.DeployRequest{
		Site:        *site,
		TriggeredBy: "api",
	}

	ct := c.GetHeader("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		fh, err := c.FormFile("bundle")
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": gin.H{"code": "BAD_REQUEST", "message": "missing multipart field 'bundle'"}})
			return
		}
		f, err := fh.Open()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": gin.H{"code": "UPLOAD_ERROR", "message": err.Error()}})
			return
		}
		defer f.Close()
		req.SourceType = "tarball"
		req.TarStream = f
	} else {
		var body struct {
			SourceType  string `json:"source_type"`
			HTMLContent string `json:"html_content"`
			TriggeredBy string `json:"triggered_by"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": gin.H{"code": "BAD_REQUEST", "message": err.Error()}})
			return
		}
		req.SourceType = body.SourceType
		if req.SourceType == "" {
			req.SourceType = "html"
		}
		req.HTMLContent = body.HTMLContent
		if body.TriggeredBy != "" {
			req.TriggeredBy = body.TriggeredBy
		}
	}

	dep, err := s.engine.Execute(c.Request.Context(), req)
	if err != nil {
		code := domain.ErrorCode(err)
		status := http.StatusBadRequest
		if code == "DOCKER_DISABLED" {
			status = http.StatusNotImplemented
		}
		c.JSON(status, gin.H{
			"ok":    false,
			"data":  dep,
			"error": gin.H{"code": code, "message": err.Error()},
		})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"ok":   true,
		"data": dep,
		"url":  fmt.Sprintf("/s/%s/", site.Slug),
	})
}

func (s *Server) handleListDeployments(c *gin.Context) {
	site, err := s.store.GetSiteBySlug(c.Param("slug"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": gin.H{"code": "SITE_NOT_FOUND", "message": "site not found"}})
		return
	}
	deps, err := s.store.ListDeployments(site.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": gin.H{"code": "DB_ERROR", "message": err.Error()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": deps})
}

func (s *Server) handleGetDeployment(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": gin.H{"code": "BAD_ID", "message": "invalid deployment id"}})
		return
	}
	dep, err := s.store.GetDeployment(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": gin.H{"code": "NOT_FOUND", "message": "deployment not found"}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": dep})
}

func (s *Server) handleDockerContainers(c *gin.Context) {
	if !s.driver.Enabled() {
		c.JSON(http.StatusNotImplemented, gin.H{"ok": false, "error": gin.H{"code": "DOCKER_DISABLED", "message": "Docker control plane is disabled"}})
		return
	}
	// Unwrap InstrumentedDriver or call directly via type assertion on socket driver
	dd := rt.NewDockerDriver(s.cfg.DockerSocket)
	list, err := dd.ListContainers(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "error": gin.H{"code": "DOCKER_ERROR", "message": err.Error()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": list})
}

func (s *Server) handleDockerAction(c *gin.Context) {
	if !s.driver.Enabled() {
		c.JSON(http.StatusNotImplemented, gin.H{"ok": false, "error": gin.H{"code": "DOCKER_DISABLED", "message": "Docker control plane is disabled"}})
		return
	}
	dd := rt.NewDockerDriver(s.cfg.DockerSocket)
	if err := dd.ContainerAction(c.Request.Context(), c.Param("id"), c.Param("action")); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": gin.H{"code": domain.ErrorCode(err), "message": err.Error()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleGitWebhook(c *gin.Context) {
	var payload map[string]any
	_ = json.NewDecoder(c.Request.Body).Decode(&payload)
	c.JSON(http.StatusAccepted, gin.H{
		"ok":      true,
		"message": "webhook accepted",
		"slug":    c.Param("slug"),
	})
}
