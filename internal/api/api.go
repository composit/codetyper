// Package api is the factory's local HTTP interface: submit and inspect runs,
// read and answer questions, and a one-page inbox for a browser on the
// tailnet. The daemon serves it; the CLI uses it when the daemon is up.
package api

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

//go:embed inbox.html
var templates embed.FS

const (
	// TokenCookie carries the API token for the browser inbox page.
	TokenCookie = "codetyper_token"

	maxBody      = 1 << 20
	defaultLimit = 50
	maxLimit     = 1000
	cookieMaxAge = 30 * 24 * 60 * 60
)

// Errors surfaced as HTTP responses.
var (
	ErrUnauthorized = errors.New("api: unauthorized")
	ErrBadRequest   = errors.New("api: bad request")
	ErrForbidden    = errors.New("api: forbidden")
	ErrHost         = errors.New("api: request Host is not one this server answers to")
	ErrContentType  = errors.New("api: Content-Type must be application/json")
)

// Submitter turns a validated task into a queued run; the daemon's
// implementation resolves the budget and wakes the scheduler.
type Submitter interface {
	Submit(ctx context.Context, t *task.Task) (*store.Run, error)
}

// Server holds the handlers' dependencies.
type Server struct {
	Store     *store.Store
	Loader    *workflow.Loader
	Submitter Submitter
	page      *template.Template
	// Token is required as a bearer token (or cookie for the inbox page).
	// Empty disables authentication, which only tests should do: the daemon
	// generates one when none is configured.
	Token string
	// AllowedHosts are the Host header values this server answers to (the
	// bind address and the public URL's host). Anything else is refused,
	// which defeats DNS rebinding; empty allows any host.
	AllowedHosts []string
}

// Handler routes the API.
func (s *Server) Handler() http.Handler {
	s.page = template.Must(template.New("inbox.html").Funcs(template.FuncMap{"short": shortID, "summary": questionSummary, "since": since}).ParseFS(templates, "inbox.html"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /runs", s.auth(requireJSON(s.createRun)))
	mux.HandleFunc("GET /runs", s.auth(s.listRuns))
	mux.HandleFunc("GET /runs/{id}", s.auth(s.getRun))
	mux.HandleFunc("GET /runs/{id}/events", s.auth(s.listEvents))
	mux.HandleFunc("GET /questions", s.auth(s.listQuestions))
	mux.HandleFunc("POST /questions/{id}/answer", s.auth(s.answerQuestion))
	mux.HandleFunc("GET /inbox", s.auth(s.inboxPage))

	return s.guard(mux)
}

// guard refuses requests for a Host this server does not answer to and
// state-changing requests that a browser sent from another site.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hostAllowed(r.Host) {
			writeError(w, http.StatusMisdirectedRequest, fmt.Errorf("%w: %q", ErrHost, r.Host))

			return
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead && crossSite(r, s.hostAllowed) {
			writeError(w, http.StatusForbidden, fmt.Errorf("%w: cross-site request", ErrForbidden))

			return
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) hostAllowed(host string) bool {
	if len(s.AllowedHosts) == 0 {
		return true
	}

	for _, h := range s.AllowedHosts {
		if strings.EqualFold(h, host) {
			return true
		}
	}

	return false
}

// crossSite reports whether the browser says the request came from another
// site (Sec-Fetch-Site) or its Origin names a host we do not serve.
func crossSite(r *http.Request, hostAllowed func(string) bool) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" {
		return true
	}

	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		return origin == "null"
	}

	u, err := url.Parse(origin)
	if err != nil {
		return true
	}

	return !hostAllowed(u.Host)
}

// requireJSON rejects a POST whose body is not declared as JSON, so a plain
// HTML form cannot submit a run.
func requireJSON(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeError(w, http.StatusUnsupportedMediaType, ErrContentType)

			return
		}

		next(w, r)
	}
}

// auth enforces the bearer token. A browser may present it once as
// ?token=, which sets a cookie, or via that cookie afterwards.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Token == "" || s.authorized(w, r) {
			next(w, r)

			return
		}

		w.Header().Set("WWW-Authenticate", `Bearer realm="codetyper"`)
		writeError(w, http.StatusUnauthorized, ErrUnauthorized)
	}
}

func (s *Server) authorized(w http.ResponseWriter, r *http.Request) bool {
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return tokenEqual(bearer, s.Token)
	}

	if q := r.URL.Query().Get("token"); q != "" && tokenEqual(q, s.Token) {
		http.SetCookie(w, &http.Cookie{Name: TokenCookie, Value: q, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: cookieMaxAge})

		return true
	}

	if c, err := r.Cookie(TokenCookie); err == nil {
		return tokenEqual(c.Value, s.Token)
	}

	return false
}

func tokenEqual(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) createRun(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	t, err := task.Parse(r.Context(), body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	if _, _, errLoad := s.Loader.Load(r.Context(), t.Workflow); errLoad != nil {
		writeError(w, http.StatusBadRequest, errLoad)

		return
	}

	run, err := s.Submitter.Submit(r.Context(), t)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)

		return
	}

	writeJSON(w, http.StatusCreated, run)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	filter := store.RunFilter{Workflow: r.URL.Query().Get("workflow"), Repo: r.URL.Query().Get("repo"), Limit: limitParam(r)}

	if st := r.URL.Query().Get("status"); st != "" {
		status, err := store.ParseRunStatus(r.Context(), st)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)

			return
		}

		filter.Status = status
	}

	runs, err := s.Store.ListRuns(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)

		return
	}

	if runs == nil {
		runs = []store.Run{}
	}

	writeJSON(w, http.StatusOK, runs)
}

// runDetail is a run with its steps.
type runDetail struct {
	*store.Run

	Steps []store.Step `json:"steps"`
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.Store.FindRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, statusFor(err), err)

		return
	}

	steps, err := s.Store.ListSteps(r.Context(), run.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)

		return
	}

	if steps == nil {
		steps = []store.Step{}
	}

	writeJSON(w, http.StatusOK, runDetail{Run: run, Steps: steps})
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request) {
	run, err := s.Store.FindRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, statusFor(err), err)

		return
	}

	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64) //nolint:errcheck // absent or malformed means 0

	events, err := s.Store.ListEvents(r.Context(), run.ID, after, limitParam(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)

		return
	}

	if events == nil {
		events = []store.Event{}
	}

	writeJSON(w, http.StatusOK, events)
}

func (s *Server) listQuestions(w http.ResponseWriter, r *http.Request) {
	qs, err := s.Store.OpenQuestions(r.Context(), r.URL.Query().Get("run"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)

		return
	}

	if qs == nil {
		qs = []store.Question{}
	}

	writeJSON(w, http.StatusOK, qs)
}

// answerBody is the JSON or form body of an answer: text for ask
// questions, behavior (+ message) for permission questions.
type answerBody struct {
	Answer   string `json:"answer"`
	Behavior string `json:"behavior"`
	Message  string `json:"message"`
}

func (s *Server) answerQuestion(w http.ResponseWriter, r *http.Request) {
	q, err := s.Store.FindQuestion(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, statusFor(err), err)

		return
	}

	body, err := readAnswer(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	payload, err := EncodeAnswer(q.Kind, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	if err := s.Store.AnswerQuestion(r.Context(), q.ID, payload); err != nil {
		writeError(w, statusFor(err), err)

		return
	}

	slog.InfoContext(r.Context(), "question answered", "question", q.ID, "run", q.RunID)

	if isForm(r) {
		http.Redirect(w, r, "/inbox", http.StatusSeeOther)

		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "answered", "run_id": q.RunID})
}

// EncodeAnswer turns an answer body into the stored answer shape.
func EncodeAnswer(kind store.QuestionKind, b *answerBody) (json.RawMessage, error) {
	var v any

	switch kind {
	case store.QuestionAsk:
		if b.Answer == "" {
			return nil, fmt.Errorf("%w: answer is required", ErrBadRequest)
		}

		v = map[string]string{"answer": b.Answer}
	case store.QuestionPermission:
		switch strings.ToLower(b.Behavior) {
		case relay.BehaviorAllow:
			v = relay.PermissionDecision{Behavior: relay.BehaviorAllow}
		case relay.BehaviorDeny:
			v = relay.PermissionDecision{Behavior: relay.BehaviorDeny, Message: b.Message}
		default:
			return nil, fmt.Errorf("%w: behavior must be allow or deny", ErrBadRequest)
		}
	default:
		return nil, fmt.Errorf("%w: unknown question kind %q", ErrBadRequest, kind)
	}

	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding answer: %w", err)
	}

	return data, nil
}

func (s *Server) inboxPage(w http.ResponseWriter, r *http.Request) {
	qs, err := s.Store.OpenQuestions(r.Context(), "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)

		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	if err := s.page.Execute(w, map[string]any{"Questions": qs, "Now": time.Now()}); err != nil {
		slog.WarnContext(r.Context(), "rendering inbox", "error", err)
	}
}

func readBody(r *http.Request) ([]byte, error) {
	body, err := readAll(r)
	if err != nil {
		return nil, err
	}

	if len(body) == 0 {
		return nil, fmt.Errorf("%w: empty body", ErrBadRequest)
	}

	return body, nil
}

func readAnswer(r *http.Request) (*answerBody, error) {
	if isForm(r) {
		if err := r.ParseForm(); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBadRequest, err)
		}

		return &answerBody{Answer: r.PostForm.Get("answer"), Behavior: r.PostForm.Get("behavior"), Message: r.PostForm.Get("message")}, nil
	}

	body, err := readBody(r)
	if err != nil {
		return nil, err
	}

	var b answerBody
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadRequest, err)
	}

	return &b, nil
}

func isForm(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded")
}

func readAll(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("%w: reading body: %w", ErrBadRequest, err)
	}

	return body, nil
}

func limitParam(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n <= 0 {
		return defaultLimit
	}

	return min(n, maxLimit)
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrAmbiguous), errors.Is(err, store.ErrAlreadyAnswered), errors.Is(err, ErrBadRequest):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Warn("writing response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func shortID(id string) string {
	const n = 8
	if len(id) <= n {
		return id
	}

	return id[:n]
}

func since(t time.Time) string {
	return time.Since(t).Round(time.Minute).String()
}

// questionSummary renders a question for the page.
func questionSummary(q *store.Question) string {
	var p struct {
		Question string          `json:"question"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	}

	if err := json.Unmarshal(q.Prompt, &p); err != nil {
		return string(q.Prompt)
	}

	if p.Question != "" {
		return p.Question
	}

	if p.ToolName != "" {
		return "Allow " + p.ToolName + " " + string(p.Input) + "?"
	}

	return string(q.Prompt)
}
