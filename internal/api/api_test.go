package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/api"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

type submitter struct {
	s *store.Store
}

func (sub submitter) Submit(ctx context.Context, t *task.Task) (*store.Run, error) {
	id := store.NewID()
	t.ApplyDefaults(ctx, id)

	r := &store.Run{ID: id, Workflow: t.Workflow, Repo: t.Repo, Base: t.Base, Branch: t.Branch, Task: *t, BudgetUSD: 5}
	if err := sub.s.CreateRun(ctx, r); err != nil {
		return nil, err //nolint:wrapcheck // test double
	}

	return r, nil
}

func newServer(t *testing.T, token string) (*httptest.Server, *store.Store) {
	t.Helper()

	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	srv := &api.Server{Store: s, Loader: &workflow.Loader{}, Submitter: submitter{s: s}, Token: token}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	return ts, s
}

// result is a finished response: the body is read and closed.
type result struct {
	header  http.Header
	body    string
	cookies []*http.Cookie
	status  int
}

func do(t *testing.T, method, target, token, contentType, body string) result {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	resp, err := client.Do(req)
	if err != nil || resp == nil {
		t.Fatalf("Do: %v", err)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	return result{status: resp.StatusCode, header: resp.Header, cookies: resp.Cookies(), body: string(data)}
}

func TestAuth(t *testing.T) {
	t.Parallel()

	ts, _ := newServer(t, "secret")

	cases := map[string]struct {
		token string
		want  int
	}{"no token": {"", http.StatusUnauthorized}, "wrong token": {"wrong", http.StatusUnauthorized}, "right token": {"secret", http.StatusOK}}

	for name, tc := range cases {
		if res := do(t, http.MethodGet, ts.URL+"/runs", tc.token, "", ""); res.status != tc.want {
			t.Errorf("%s: GET /runs = %d, want %d", name, res.status, tc.want)
		}
	}

	if res := do(t, http.MethodGet, ts.URL+"/healthz", "", "", ""); res.status != http.StatusOK {
		t.Errorf("healthz = %d, want 200 without auth", res.status)
	}
}

func TestAuthCookieForBrowser(t *testing.T) {
	t.Parallel()

	ts, _ := newServer(t, "secret")

	// The browser path: ?token= once sets the cookie.
	res := do(t, http.MethodGet, ts.URL+"/inbox?token=secret", "", "", "")
	if res.status != http.StatusOK || !strings.Contains(res.body, "Nothing to answer") {
		t.Fatalf("inbox with ?token = %d %q", res.status, res.body)
	}

	for _, c := range res.cookies {
		if c.Name == api.TokenCookie && c.Value == "secret" {
			return
		}
	}

	t.Errorf("cookie not set: %v", res.cookies)
}

func createRun(t *testing.T, base string) store.Run {
	t.Helper()

	res := do(t, http.MethodPost, base+"/runs", "", "application/json",
		`{"workflow":"implement-spec","repo":"example","title":"Export things","body":"do it"}`)
	if res.status != http.StatusCreated {
		t.Fatalf("POST /runs = %d %s", res.status, res.body)
	}

	var created store.Run
	if err := json.Unmarshal([]byte(res.body), &created); err != nil {
		t.Fatal(err)
	}

	return created
}

func TestCreateRun(t *testing.T) {
	t.Parallel()

	ts, _ := newServer(t, "")
	created := createRun(t, ts.URL)

	if created.Status != store.RunQueued || created.Branch == "" || created.Task.Title != "Export things" {
		t.Errorf("created = %+v", created)
	}

	if res := do(t, http.MethodPost, ts.URL+"/runs", "", "application/json", `{"workflow":"nope","repo":"r","title":"t"}`); res.status != http.StatusBadRequest || !strings.Contains(res.body, "unknown workflow") {
		t.Errorf("POST unknown workflow = %d %s", res.status, res.body)
	}

	if res := do(t, http.MethodPost, ts.URL+"/runs", "", "application/json", `{"repo":"r"}`); res.status != http.StatusBadRequest {
		t.Errorf("POST invalid task = %d %s", res.status, res.body)
	}
}

func TestReadRuns(t *testing.T) {
	t.Parallel()

	ts, _ := newServer(t, "")
	created := createRun(t, ts.URL)

	if res := do(t, http.MethodGet, ts.URL+"/runs?status=queued", "", "", ""); res.status != http.StatusOK || !strings.Contains(res.body, created.ID) {
		t.Errorf("GET /runs = %d %s", res.status, res.body)
	}

	if res := do(t, http.MethodGet, ts.URL+"/runs/"+created.ID[:8], "", "", ""); res.status != http.StatusOK || !strings.Contains(res.body, `"steps":[]`) {
		t.Errorf("GET /runs/{id} = %d %s", res.status, res.body)
	}

	if res := do(t, http.MethodGet, ts.URL+"/runs/"+created.ID+"/events", "", "", ""); res.status != http.StatusOK || strings.TrimSpace(res.body) != "[]" {
		t.Errorf("GET events = %d %s", res.status, res.body)
	}

	if res := do(t, http.MethodGet, ts.URL+"/runs/ffffffff", "", "", ""); res.status != http.StatusNotFound {
		t.Errorf("GET missing run = %d", res.status)
	}
}

func seedQuestion(t *testing.T, s *store.Store, kind store.QuestionKind) *store.Question {
	t.Helper()

	r := &store.Run{ID: store.NewID(), Workflow: "w", Repo: "p", Base: "main", Branch: "b", Task: task.Task{Workflow: "w", Repo: "p", Title: "Export things"}}
	if err := s.CreateRun(t.Context(), r); err != nil {
		t.Fatal(err)
	}

	q := &store.Question{
		ID: store.NewID(), RunID: r.ID, Kind: kind, TimeoutAt: time.Now().Add(time.Hour),
		Prompt: json.RawMessage(`{"question":"Which color?","tool_name":"","input":null}`),
	}

	if kind == store.QuestionPermission {
		q.Prompt = json.RawMessage(`{"tool_name":"WebFetch","input":{"url":"https://x"}}`)
	}

	if err := s.CreateQuestion(t.Context(), q); err != nil {
		t.Fatal(err)
	}

	return q
}

func TestQuestionsJSON(t *testing.T) {
	t.Parallel()

	ts, s := newServer(t, "")
	q := seedQuestion(t, s, store.QuestionAsk)

	if res := do(t, http.MethodGet, ts.URL+"/questions", "", "", ""); res.status != http.StatusOK || !strings.Contains(res.body, q.ID) {
		t.Fatalf("GET /questions = %d %s", res.status, res.body)
	}

	if res := do(t, http.MethodPost, ts.URL+"/questions/"+q.ID[:8]+"/answer", "", "application/json", `{"answer":"blue"}`); res.status != http.StatusOK || !strings.Contains(res.body, q.RunID) {
		t.Fatalf("POST answer = %d %s", res.status, res.body)
	}

	assertAnswer(t, s, q.ID, `{"answer":"blue"}`)

	if res := do(t, http.MethodPost, ts.URL+"/questions/"+q.ID+"/answer", "", "application/json", `{"answer":"red"}`); res.status != http.StatusBadRequest {
		t.Errorf("second answer = %d, want 400", res.status)
	}
}

func assertAnswer(t *testing.T, s *store.Store, id, want string) {
	t.Helper()

	got, err := s.GetQuestion(t.Context(), id)
	if err != nil {
		t.Fatalf("GetQuestion: %v", err)
	}

	if string(got.Answer) != want {
		t.Errorf("stored answer = %s, want %s", got.Answer, want)
	}
}

func TestInboxFormPermission(t *testing.T) {
	t.Parallel()

	ts, s := newServer(t, "")
	q := seedQuestion(t, s, store.QuestionPermission)

	if res := do(t, http.MethodGet, ts.URL+"/inbox", "", "", ""); res.status != http.StatusOK || !strings.Contains(res.body, "Allow WebFetch") || !strings.Contains(res.body, q.ID) {
		t.Fatalf("GET /inbox = %d %s", res.status, res.body)
	}

	form := url.Values{"behavior": {"deny"}, "message": {"not now"}}

	if res := do(t, http.MethodPost, ts.URL+"/questions/"+q.ID+"/answer", "", "application/x-www-form-urlencoded", form.Encode()); res.status != http.StatusSeeOther || res.header.Get("Location") != "/inbox" {
		t.Errorf("form answer = %d %q", res.status, res.header.Get("Location"))
	}

	assertAnswer(t, s, q.ID, `{"behavior":"deny","message":"not now"}`)

	bad := url.Values{"behavior": {"maybe"}}
	if res := do(t, http.MethodPost, ts.URL+"/questions/"+seedQuestion(t, s, store.QuestionPermission).ID+"/answer", "", "application/x-www-form-urlencoded", bad.Encode()); res.status != http.StatusBadRequest {
		t.Errorf("bad behavior = %d, want 400", res.status)
	}
}
