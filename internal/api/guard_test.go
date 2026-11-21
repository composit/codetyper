package api_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/api"
)

func TestHosts(t *testing.T) {
	t.Parallel()

	got := api.Hosts("127.0.0.1:7777", "http://factory-host:7777")
	for _, want := range []string{"127.0.0.1:7777", "localhost:7777", "[::1]:7777", "factory-host:7777"} {
		if !slices.Contains(got, want) {
			t.Errorf("Hosts missing %q: %v", want, got)
		}
	}

	if got := api.Hosts("100.64.0.5:7777", ""); !slices.Equal(got, []string{"100.64.0.5:7777"}) {
		t.Errorf("Hosts(tailnet) = %v", got)
	}
}

func TestGuardRejectsForeignHostAndCrossSite(t *testing.T) {
	t.Parallel()

	s := &api.Server{AllowedHosts: []string{"codetyper.example:7777"}}

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://evil.example/healthz", http.NoBody)
	req.Host = "evil.example"
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusMisdirectedRequest {
		t.Errorf("foreign host = %d, want 421", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://codetyper.example:7777/healthz", http.NoBody)
	req.Host = "codetyper.example:7777"
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("allowed host = %d, want 200", rec.Code)
	}

	for name, header := range map[string][2]string{
		"sec-fetch cross-site": {"Sec-Fetch-Site", "cross-site"},
		"foreign origin":       {"Origin", "http://evil.example"},
		"null origin":          {"Origin", "null"},
	} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://codetyper.example:7777/runs", strings.NewReader("{}"))
		req.Host = "codetyper.example:7777"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(header[0], header[1])
		s.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: POST = %d, want 403", name, rec.Code)
		}
	}
}

func TestCreateRunRequiresJSON(t *testing.T) {
	t.Parallel()

	ts, _ := newServer(t, "")

	res := do(t, http.MethodPost, ts.URL+"/runs", "", "application/x-www-form-urlencoded", "workflow=implement-spec&repo=r&title=t")
	if res.status != http.StatusUnsupportedMediaType {
		t.Errorf("form POST /runs = %d, want 415", res.status)
	}

	res = do(t, http.MethodPost, ts.URL+"/runs", "", "application/json", `{"workflow":"implement-spec","repo":"r","title":"t","body":"b"}`)
	if res.status != http.StatusCreated {
		t.Errorf("json POST /runs = %d %s", res.status, res.body)
	}
}
