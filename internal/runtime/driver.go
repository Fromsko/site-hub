// Package runtime provides the optional RuntimeDriver abstraction for container
// orchestration alongside a zero-dependency NoopDriver fallback.
//
// Design Rationale (Why):
// Docker must be strictly optional (DOCKER_ENABLED=auto|true|false). By talking to
// the Docker Engine API directly over the Unix domain socket with stdlib net/http,
// we avoid heavy transitive SDK dependencies while still supporting container listing,
// lifecycle control, and status checks whenever /var/run/docker.sock is present.
//
// Invariants:
//   - NoopDriver.Enabled() is always false and rejects docker_app deployments cleanly.
//   - DockerDriver never executes "docker build" in Phase 1 (prebuilt images only).
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"html-manager/internal/domain"
)

func NewDriver(mode, socketPath string) domain.RuntimeDriver {
	switch mode {
	case "false", "0", "off":
		return &NoopDriver{}
	case "true", "1", "on":
		return NewDockerDriver(socketPath)
	default: // "auto"
		if _, err := os.Stat(socketPath); err == nil {
			d := NewDockerDriver(socketPath)
			if d.Ping(context.Background()) == nil {
				return d
			}
		}
		return &NoopDriver{}
	}
}

type NoopDriver struct{}

func (n *NoopDriver) Enabled() bool { return false }
func (n *NoopDriver) Name() string  { return "noop" }

func (n *NoopDriver) Deploy(_ context.Context, _ domain.Site, _ domain.Deployment) error {
	return domain.NewError("DOCKER_DISABLED", "Docker control plane is disabled on this server", nil)
}

func (n *NoopDriver) Rollback(_ context.Context, _ domain.Site, _ domain.Deployment) error {
	return domain.NewError("DOCKER_DISABLED", "Docker control plane is disabled on this server", nil)
}

func (n *NoopDriver) Status(_ context.Context, _ domain.Site) (domain.RuntimeStatus, error) {
	return domain.RuntimeStatus{Running: false, State: "disabled"}, nil
}

func (n *NoopDriver) Logs(_ context.Context, _ domain.Site, _ int) (io.ReadCloser, error) {
	return nil, domain.NewError("DOCKER_DISABLED", "Docker control plane is disabled on this server", nil)
}

type ContainerSummary struct {
	ID     string   `json:"Id"`
	Names  []string `json:"Names"`
	Image  string   `json:"Image"`
	State  string   `json:"State"`
	Status string   `json:"Status"`
}

type DockerDriver struct {
	socketPath string
	client     *http.Client
}

func NewDockerDriver(socketPath string) *DockerDriver {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &DockerDriver{
		socketPath: socketPath,
		client:     &http.Client{Transport: tr, Timeout: 10 * time.Second},
	}
}

func (d *DockerDriver) Enabled() bool { return true }
func (d *DockerDriver) Name() string  { return "docker" }

func (d *DockerDriver) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("docker ping returned %d", resp.StatusCode)
	}
	return nil
}

func (d *DockerDriver) ListContainers(ctx context.Context) ([]ContainerSummary, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/json?all=true", nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("docker api status %d", resp.StatusCode)
	}
	var list []ContainerSummary
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, err
	}
	return list, nil
}

func (d *DockerDriver) ContainerAction(ctx context.Context, id, action string) error {
	switch action {
	case "start", "stop", "restart":
	default:
		return domain.NewError("INVALID_ACTION", "unsupported container action", nil)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://docker/containers/%s/%s", id, action), nil)
	if err != nil {
		return err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		return domain.NewError("DOCKER_API_ERROR", fmt.Sprintf("docker %s returned %d", action, resp.StatusCode), nil)
	}
	return nil
}

func (d *DockerDriver) Deploy(_ context.Context, site domain.Site, _ domain.Deployment) error {
	// Phase 1 prebuilt-image orchestration hook; full compose/run spec handled in Phase 2.
	return domain.NewError("NOT_IMPLEMENTED", fmt.Sprintf("docker_app deploy for %s reserved for Phase 2", site.Slug), nil)
}

func (d *DockerDriver) Rollback(_ context.Context, site domain.Site, _ domain.Deployment) error {
	return domain.NewError("NOT_IMPLEMENTED", fmt.Sprintf("docker_app rollback for %s reserved for Phase 2", site.Slug), nil)
}

func (d *DockerDriver) Status(ctx context.Context, site domain.Site) (domain.RuntimeStatus, error) {
	list, err := d.ListContainers(ctx)
	if err != nil {
		return domain.RuntimeStatus{Running: false, State: "error", Detail: err.Error()}, err
	}
	targetName := "/" + site.Slug
	for _, c := range list {
		for _, n := range c.Names {
			if n == targetName {
				return domain.RuntimeStatus{
					Running: c.State == "running",
					State:   c.State,
					Detail:  c.Status,
				}, nil
			}
		}
	}
	return domain.RuntimeStatus{Running: false, State: "not_found"}, nil
}

func (d *DockerDriver) Logs(ctx context.Context, site domain.Site, tail int) (io.ReadCloser, error) {
	if tail <= 0 {
		tail = 100
	}
	url := fmt.Sprintf("http://docker/containers/%s/logs?stdout=1&stderr=1&tail=%d", site.Slug, tail)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, domain.NewError("DOCKER_API_ERROR", fmt.Sprintf("logs returned %d", resp.StatusCode), nil)
	}
	return resp.Body, nil
}
