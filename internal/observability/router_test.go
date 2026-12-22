package observability

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbes(t *testing.T) {
	ok := func(context.Context) error { return nil }
	fail := func(context.Context) error { return errors.New("private connection string") }
	for _, tc := range []struct {
		path  string
		check Check
		want  int
	}{
		{"/healthz", fail, 200}, {"/readyz", fail, 503}, {"/readyz", ok, 200}, {"/metrics", ok, 200}, {"/api/eval/actors", ok, 404},
	} {
		w := httptest.NewRecorder()
		Router(ok, tc.check).ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.want || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("%s got %d", tc.path, w.Code)
		}
	}
}

func TestDocumentedRoutes(t *testing.T) {
	var specDoc struct{ Paths map[string]any }
	if err := json.Unmarshal(spec, &specDoc); err != nil {
		t.Fatal(err)
	}
	r := Router()
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		if _, ok := specDoc.Paths[path]; !ok {
			t.Errorf("missing %s", path)
		}
	}
	for _, path := range []string{"/healthz", "/readyz", "/metrics", "/docs", "/openapi.json"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 200 {
			t.Errorf("%s got %d", path, w.Code)
		}
	}
}
