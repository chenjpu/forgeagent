package control

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSPAFallbackServesConsoleRoutes(t *testing.T) {
	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<html>spa</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: &Config{WebDir: webDir}}
	handler := s.Handler()

	// Direct navigation/refresh of any console route must return the SPA shell
	// without HTTP auth; the app itself authenticates via Connect bearer tokens.
	required := append([]string{"/"}, spaRoutes...)
	for _, route := range required {
		req := httptest.NewRequest(http.MethodGet, route, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "spa") {
			t.Fatalf("GET %s = %d body=%q", route, rec.Code, rec.Body.String())
		}
	}
	for _, route := range []string{"/api/overview", "/forgeagent.v1.SystemService/Health", "/unknown"} {
		if s.isPublicSPA(route) {
			t.Fatalf("%s must not be a public SPA route", route)
		}
	}
}
