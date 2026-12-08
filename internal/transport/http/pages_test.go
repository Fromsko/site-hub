package http

import (
	"bytes"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"html-manager/internal/assets"
	"html-manager/internal/config"
	"html-manager/internal/observability"
	rt "html-manager/internal/runtime"
	fsstore "html-manager/internal/storage/fs"
)

func TestEmbeddedPagesAreSingleDocuments(t *testing.T) {
	pages := []struct {
		path     string
		asset    string
		topbars  int
		mainCode int
	}{
		{path: "/", asset: "ui/00-index.html", topbars: 1, mainCode: 1},
		{path: "/00-index.html", asset: "ui/00-index.html", topbars: 1, mainCode: 1},
		{path: "/00-services.html", asset: "ui/00-services.html", topbars: 1, mainCode: 1},
		{path: "/docs", asset: "ui/docs.html", topbars: 1},
	}

	for _, page := range pages {
		t.Run(page.path, func(t *testing.T) {
			want, err := fs.ReadFile(assets.FS, page.asset)
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range []string{"<!DOCTYPE", "<html", "<body", "</html>"} {
				if got := bytes.Count(want, []byte(marker)); got != 1 {
					t.Fatalf("%s count = %d, want 1", marker, got)
				}
			}
			if got := bytes.Count(want, []byte(`<header class="topbar">`)); got != page.topbars {
				t.Fatalf("topbar count = %d, want %d", got, page.topbars)
			}
			if page.mainCode > 0 {
				if got := bytes.Count(want, []byte("const $ =")); got != page.mainCode {
					t.Fatalf("main script count = %d, want %d", got, page.mainCode)
				}
			}
		})
	}
}

func TestEmbeddedPageResponses(t *testing.T) {
	fsMgr, err := fsstore.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{GinMode: "test"}
	server := NewServer(cfg, nil, fsMgr, nil, &rt.NoopDriver{}, slog.New(slog.NewTextHandler(testWriter{t}, nil)), observability.NewMetrics(), "test")
	router := server.Router()

	for _, page := range []struct {
		path  string
		asset string
	}{
		{path: "/", asset: "ui/00-index.html"},
		{path: "/00-services.html", asset: "ui/00-services.html"},
		{path: "/docs", asset: "ui/docs.html"},
	} {
		t.Run(page.path, func(t *testing.T) {
			want, err := fs.ReadFile(assets.FS, page.asset)
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, page.path, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body: %s", recorder.Code, recorder.Body.String())
			}
			if got := recorder.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Fatalf("content type = %q", got)
			}
			if !bytes.Equal(recorder.Body.Bytes(), want) {
				t.Fatal("response body differs from embedded asset")
			}
		})
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(p))
	return len(p), nil
}
