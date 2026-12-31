package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oodle-ai/oodle-cli/internal/config"
)

// loginServer is an authorization server and an Oodle API in one. Each
// refresh token works once (refresh token rotation), unless keepRefresh is
// set. A deployment can use either, so the client must work with both.
type loginServer struct {
	*httptest.Server

	mu            sync.Mutex
	refresh       string // the only refresh token that works
	access        string // the only access token that works
	keepRefresh   bool   // a refresh returns the same refresh token
	refreshStatus int    // when set, the status of each refresh answer
	onRefresh     func() // runs before a refresh gets its answer
	issued        int
	refreshCalls  int
	apiCalls      int
	lastAPIKey    string
	lastBearer    string
}

func newLoginServer(t *testing.T, refresh string) *loginServer {
	t.Helper()
	s := &loginServer{refresh: refresh}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/oauth/token" {
			s.answerRefresh(w, r)
			return
		}
		s.apiCalls++
		s.lastAPIKey = r.Header.Get("X-API-Key")
		s.lastBearer = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.lastAPIKey == "" && s.lastBearer != s.access {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *loginServer) answerRefresh(w http.ResponseWriter, r *http.Request) {
	s.refreshCalls++
	if s.onRefresh != nil {
		s.onRefresh()
	}
	if s.refreshStatus != 0 {
		w.WriteHeader(s.refreshStatus)
		_, _ = w.Write([]byte(`{"error":"temporarily_unavailable"}`))
		return
	}
	if r.FormValue("refresh_token") != s.refresh {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Unknown or invalid refresh token."}`))
		return
	}
	s.issue()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  s.access,
		"refresh_token": s.refresh,
		"token_type":    "Bearer",
		"expires_in":    3600,
	})
}

// issue replaces the tokens that work.
func (s *loginServer) issue() {
	s.issued++
	s.access = fmt.Sprintf("access-%d", s.issued)
	if !s.keepRefresh {
		s.refresh = fmt.Sprintf("refresh-%d", s.issued)
	}
}

func (s *loginServer) counts() (refreshCalls, apiCalls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshCalls, s.apiCalls
}

// expiredLogin is a login whose access token is too old, so that the next
// request must refresh it.
func expiredLogin(s *loginServer, refresh string) *config.Config {
	return &config.Config{
		OAuthAccessToken:  "expired-access",
		OAuthRefreshToken: refresh,
		OAuthTokenExpiry:  time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		OAuthClientID:     "client-id",
		OAuthAuthServer:   s.URL,
		APIURL:            s.URL,
		Instance:          "demo",
	}
}

func useConfigFile(t *testing.T, cfg *config.Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("OODLE_CONFIG", path)
	if cfg != nil {
		if err := cfg.Save(); err != nil {
			t.Fatalf("Save: %v", err)
		}
	}
	return path
}

func mustLoadFile(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.LoadFile()
	if err != nil || cfg == nil {
		t.Fatalf("LoadFile = %v, %v", cfg, err)
	}
	return cfg
}

// runCommand does what one oodle command does: it reads the config, makes a
// client and sends a request.
func runCommand(t *testing.T) error {
	t.Helper()
	cfg, err := config.LoadConfig("", "", "")
	if err != nil {
		return err
	}
	return listKeys(t, cfg)
}

func listKeys(t *testing.T, cfg *config.Config) error {
	t.Helper()
	c, err := NewClient(cfg, 0)
	if err != nil {
		return err
	}
	return listKeysWith(c)
}

func listKeysWith(c *Client) error {
	resp, err := c.Inner.ListApiKeysWithResponse(context.Background(), "demo")
	if err != nil {
		return err
	}
	return CheckResponse(resp.HTTPResponse, resp.Body)
}

func TestRefusedLoginStopsBeforeAnyRequest(t *testing.T) {
	srv := newLoginServer(t, "another-token")
	useConfigFile(t, expiredLogin(srv, "revoked"))

	for i := 0; i < 5; i++ {
		err := runCommand(t)
		if !errors.Is(err, ErrLoginExpired) {
			t.Fatalf("command %d: err = %v, want ErrLoginExpired", i, err)
		}
		if !strings.Contains(err.Error(), "oodle auth login") {
			t.Fatalf("error %q does not name the fix", err)
		}
	}
	refreshes, requests := srv.counts()
	if refreshes != 1 {
		t.Errorf("5 commands sent the refused token %d times, want 1", refreshes)
	}
	if requests != 0 {
		t.Errorf("%d API requests went out without a credential, want 0", requests)
	}
}

func TestRefusedLoginIsNotRetriedInOneProcess(t *testing.T) {
	srv := newLoginServer(t, "another-token")
	// No config file: the process itself must remember the refusal.
	useConfigFile(t, nil)
	c, err := NewClient(expiredLogin(srv, "revoked"), 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := listKeysWith(c); !errors.Is(err, ErrLoginExpired) {
			t.Fatalf("request %d: err = %v, want ErrLoginExpired", i, err)
		}
	}
	if refreshes, _ := srv.counts(); refreshes != 1 {
		t.Errorf("refresh calls = %d, want 1", refreshes)
	}
}

func TestRefusedTokenIsNotStoredInPlainText(t *testing.T) {
	srv := newLoginServer(t, "another-token")
	path := useConfigFile(t, expiredLogin(srv, "revoked-secret"))
	_ = runCommand(t)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "revoked-secret"); n != 1 {
		t.Errorf("the refresh token is in the file %d times, want 1", n)
	}
	if !mustLoadFile(t).RefreshRefused("revoked-secret") {
		t.Error("the file does not record the refusal")
	}
}

func TestRefusedLoginFallsBackToAPIKey(t *testing.T) {
	srv := newLoginServer(t, "another-token")
	cfg := expiredLogin(srv, "revoked")
	cfg.APIKey = "configured-key"
	useConfigFile(t, cfg)

	for i := 0; i < 3; i++ {
		if err := runCommand(t); err != nil {
			t.Fatalf("command %d: %v", i, err)
		}
	}
	if srv.lastAPIKey != "configured-key" || srv.lastBearer != "" {
		t.Errorf("X-API-Key = %q, Bearer = %q; want only the API key", srv.lastAPIKey, srv.lastBearer)
	}
	if refreshes, _ := srv.counts(); refreshes != 1 {
		t.Errorf("refresh calls = %d, want 1", refreshes)
	}
}

// A server that is down must not end the login: the same token works later.
func TestTemporaryRefreshFailureIsTriedAgain(t *testing.T) {
	for _, status := range []int{
		http.StatusTooManyRequests,
		http.StatusBadGateway,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := newLoginServer(t, "good")
			useConfigFile(t, expiredLogin(srv, "good"))

			srv.refreshStatus = status
			err := runCommand(t)
			if err == nil || errors.Is(err, ErrLoginExpired) {
				t.Fatalf("err = %v, want a refresh error that is not ErrLoginExpired", err)
			}
			if _, requests := srv.counts(); requests != 0 {
				t.Errorf("%d API requests went out without a credential, want 0", requests)
			}

			srv.refreshStatus = 0
			if err := runCommand(t); err != nil {
				t.Fatalf("after the server came back: %v", err)
			}
		})
	}
}

// An agent starts many commands at once. One of them refreshes, and the
// others use its result: this server refuses a second use of the same token.
func TestParallelCommandsRefreshOnce(t *testing.T) {
	t.Run("rotating refresh token", func(t *testing.T) {
		testParallelCommandsRefreshOnce(t, false)
	})
	t.Run("reusable refresh token", func(t *testing.T) {
		testParallelCommandsRefreshOnce(t, true)
	})
}

func testParallelCommandsRefreshOnce(t *testing.T, keepRefresh bool) {
	srv := newLoginServer(t, "good")
	srv.keepRefresh = keepRefresh
	useConfigFile(t, expiredLogin(srv, "good"))

	const commands = 20
	errs := make([]error, commands)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range errs {
		// Load the config first, so that each command starts with the
		// expired login.
		cfg, err := config.LoadConfig("", "", "")
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = listKeys(t, cfg)
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("command %d: %v", i, err)
		}
	}
	if refreshes, _ := srv.counts(); refreshes != 1 {
		t.Errorf("refresh calls = %d, want 1", refreshes)
	}
	saved := mustLoadFile(t)
	if saved.OAuthRefreshToken != srv.refresh || saved.OAuthAccessToken != srv.access {
		t.Errorf("saved login = %q, %q; want %q, %q",
			saved.OAuthRefreshToken, saved.OAuthAccessToken, srv.refresh, srv.access)
	}
}

// 'oodle mcp serve' runs for days, so it must take a new login without a
// restart.
func TestRunningProcessUsesNewLogin(t *testing.T) {
	srv := newLoginServer(t, "another-token")
	cfg := expiredLogin(srv, "revoked")
	useConfigFile(t, cfg)
	c, err := NewClient(cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := listKeysWith(c); !errors.Is(err, ErrLoginExpired) {
		t.Fatalf("err = %v, want ErrLoginExpired", err)
	}

	srv.issue()
	login := expiredLogin(srv, srv.refresh)
	login.OAuthAccessToken = srv.access
	login.OAuthTokenExpiry = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if err := login.Save(); err != nil {
		t.Fatal(err)
	}

	if err := listKeysWith(c); err != nil {
		t.Fatalf("after the new login: %v", err)
	}
	if refreshes, _ := srv.counts(); refreshes != 1 {
		t.Errorf("refresh calls = %d, want 1", refreshes)
	}
}

func TestLoginOfAnotherDeploymentIsNotUsed(t *testing.T) {
	other := newLoginServer(t, "other")
	other.issue()
	srv := newLoginServer(t, "another-token")
	cfg := expiredLogin(srv, "revoked")

	login := expiredLogin(other, other.refresh)
	login.OAuthAccessToken = other.access
	login.OAuthTokenExpiry = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	useConfigFile(t, login)

	if err := listKeys(t, cfg); !errors.Is(err, ErrLoginExpired) {
		t.Fatalf("err = %v, want ErrLoginExpired", err)
	}
	saved := mustLoadFile(t)
	if saved.OAuthRefreshToken != other.refresh || saved.OAuthRefusedRefresh != "" {
		t.Error("the login of the other deployment changed")
	}
}

// An older CLI version takes no lock. When it uses the token first, the
// refusal is not the end of the login.
func TestRefusalAfterAnotherProcessRefreshed(t *testing.T) {
	srv := newLoginServer(t, "good")
	cfg := expiredLogin(srv, "good")
	useConfigFile(t, cfg)

	srv.onRefresh = func() {
		srv.issue()
		winner := expiredLogin(srv, srv.refresh)
		winner.OAuthAccessToken = srv.access
		winner.OAuthTokenExpiry = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		if err := winner.Save(); err != nil {
			t.Error(err)
		}
	}
	if err := listKeys(t, cfg); err != nil {
		t.Fatalf("command: %v", err)
	}
	if saved := mustLoadFile(t); saved.OAuthRefusedRefresh != "" {
		t.Error("the refusal was recorded for a login that works")
	}
}

// --instance and similar values are for one command. A refresh during that
// command must not make them the default.
func TestRefreshSavesOnlyTokens(t *testing.T) {
	srv := newLoginServer(t, "good")
	useConfigFile(t, expiredLogin(srv, "good"))

	cfg, err := config.LoadConfig("", "one-time-instance", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := listKeys(t, cfg); err != nil {
		t.Fatal(err)
	}
	saved := mustLoadFile(t)
	if saved.OAuthRefreshToken != srv.refresh || saved.OAuthAccessToken != srv.access {
		t.Error("the refreshed login was not saved")
	}
	if saved.Instance != "demo" {
		t.Errorf("saved instance = %q, want demo", saved.Instance)
	}
}

func TestRefreshDoesNotUndoLogout(t *testing.T) {
	srv := newLoginServer(t, "good")
	cfg := expiredLogin(srv, "good")
	useConfigFile(t, cfg)

	srv.onRefresh = func() {
		if err := (&config.Config{Instance: "demo", APIURL: srv.URL}).Save(); err != nil {
			t.Error(err)
		}
	}
	if err := listKeys(t, cfg); err != nil {
		t.Fatal(err)
	}
	if saved := mustLoadFile(t); saved.OAuthAccessToken != "" || saved.OAuthRefreshToken != "" {
		t.Error("the refresh wrote the login back after the logout")
	}
}

func TestRefreshTokenFromEnvironment(t *testing.T) {
	srv := newLoginServer(t, "env-refresh")
	useConfigFile(t, expiredLogin(srv, "file-refresh"))
	t.Setenv("OODLE_OAUTH_REFRESH_TOKEN", "env-refresh")

	if err := runCommand(t); err != nil {
		t.Fatalf("command: %v", err)
	}
	if got := mustLoadFile(t).OAuthRefreshToken; got != "file-refresh" {
		t.Errorf("saved refresh token = %q, want the login in the file unchanged", got)
	}
}

func TestRefreshWorksWithoutLock(t *testing.T) {
	srv := newLoginServer(t, "good")
	cfg := expiredLogin(srv, "good")
	useConfigFile(t, cfg)
	unlock, err := config.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	ts := BuildOAuthTokenSource(cfg).(*savedTokenSource)
	ts.lockWait = 10 * time.Millisecond
	tok, err := ts.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok.AccessToken != srv.access {
		t.Errorf("access token = %q, want %q", tok.AccessToken, srv.access)
	}
}
