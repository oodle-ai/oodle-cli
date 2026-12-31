package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/oodle-ai/oodle-cli/internal/config"
)

// ErrLoginExpired means that the authorization server refused the saved
// refresh token. Only a new login helps, so nothing may try that token again.
var ErrLoginExpired = errors.New("the OAuth login has expired; run 'oodle auth login' to sign in again")

const (
	// refreshTimeout limits one token request. Other commands wait for the
	// lock during that time.
	refreshTimeout = 30 * time.Second
	// refreshLockWait is longer than refreshTimeout, so that a command that
	// waits gets the result of a slow refresh and does not send its own.
	refreshLockWait = refreshTimeout + 5*time.Second

	// invalidGrant is the OAuth error for a refresh token that is expired,
	// revoked or already used. Any other error can be temporary.
	invalidGrant = "invalid_grant"
)

// BuildOAuthTokenSource creates an oauth2.TokenSource from the given config.
// If refresh credentials are available, the source refreshes an expired token
// and saves the result.
func BuildOAuthTokenSource(cfg *config.Config) oauth2.TokenSource {
	if cfg == nil || cfg.OAuthAccessToken == "" {
		return nil
	}
	if cfg.OAuthRefreshToken == "" || cfg.OAuthClientID == "" || cfg.OAuthAuthServer == "" {
		return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: cfg.OAuthAccessToken})
	}
	return &savedTokenSource{
		cfg:      cfg,
		tok:      tokenFromConfig(cfg),
		lockWait: refreshLockWait,
	}
}

func tokenFromConfig(cfg *config.Config) *oauth2.Token {
	expiry, ok := cfg.OAuthExpiryTime()
	if !ok {
		// No persisted expiry means we should proactively refresh.
		expiry = time.Now().Add(-1 * time.Minute)
	}
	return &oauth2.Token{
		AccessToken:  cfg.OAuthAccessToken,
		RefreshToken: cfg.OAuthRefreshToken,
		Expiry:       expiry,
	}
}

// savedTokenSource refreshes the login that all oodle processes of a user
// share through the config file.
//
// An AI agent runs many commands at the same time. A refresh holds the config
// lock and reads the file first, so that one command refreshes and the others
// use its result. Without that, each command sends its own refresh. A server
// that rotates refresh tokens accepts only the first of them and can end the
// login.
type savedTokenSource struct {
	cfg      *config.Config
	lockWait time.Duration

	mu  sync.Mutex
	tok *oauth2.Token
	// refused is the refresh token that the server refused. It stops the
	// retries of this process when the config file cannot be written.
	refused string
}

// Token implements oauth2.TokenSource.
func (s *savedTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.tok.Valid() {
		return s.tok, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.lockWait)
	unlock, err := config.Lock(ctx)
	cancel()
	if err == nil {
		defer unlock()
	}
	// Without the lock, for example on a read-only disk, a refresh is still
	// better than a command that cannot run.

	saved := s.adoptSaved()
	if s.tok.Valid() {
		return s.tok, nil
	}
	if s.refused == s.tok.RefreshToken || saved.RefreshRefused(s.tok.RefreshToken) {
		return nil, ErrLoginExpired
	}

	used := s.tok.RefreshToken
	tok, err := s.refresh(used)
	if isInvalidGrant(err) {
		// An older CLI version does not take the lock, so with token
		// rotation it can use the token first. Its result is then in the
		// file.
		s.adoptSaved()
		if s.tok.Valid() {
			return s.tok, nil
		}
		s.refused = used
		s.saveRefused(used)
		return nil, ErrLoginExpired
	}
	if err != nil {
		return nil, fmt.Errorf("refreshing the OAuth login: %w", err)
	}

	s.setToken(tok)
	s.saveToken(used)
	return s.tok, nil
}

func (s *savedTokenSource) refresh(refreshToken string) (*oauth2.Token, error) {
	oauthCfg := &oauth2.Config{
		ClientID: s.cfg.OAuthClientID,
		Endpoint: oauth2.Endpoint{
			TokenURL:  s.cfg.TokenURL(),
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient,
		&http.Client{Timeout: refreshTimeout})
	return oauthCfg.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
}

func isInvalidGrant(err error) bool {
	var refused *oauth2.RetrieveError
	return errors.As(err, &refused) && refused.ErrorCode == invalidGrant
}

// adoptSaved takes the login from the config file when another process
// refreshed it or the user signed in again. It returns the file's config, or
// nil when there is none.
func (s *savedTokenSource) adoptSaved() *config.Config {
	saved, err := config.LoadFile()
	if err != nil || saved == nil {
		return nil
	}
	// A refresh token from the environment is the caller's choice. A login
	// for another deployment does not work here. Compare the access tokens:
	// a refresh can return the same refresh token.
	if s.cfg.OAuthRefreshFromEnv ||
		saved.OAuthAccessToken == "" ||
		saved.OAuthRefreshToken == "" ||
		saved.OAuthAccessToken == s.tok.AccessToken ||
		saved.OAuthClientID != s.cfg.OAuthClientID ||
		saved.TokenURL() != s.cfg.TokenURL() {
		return saved
	}
	s.setToken(tokenFromConfig(saved))
	return saved
}

func (s *savedTokenSource) setToken(tok *oauth2.Token) {
	s.tok = tok
	s.cfg.OAuthAccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		s.cfg.OAuthRefreshToken = tok.RefreshToken
	}
	if !tok.Expiry.IsZero() {
		s.cfg.OAuthTokenExpiry = tok.Expiry.UTC().Format(time.RFC3339)
	}
}

// saveToken writes the refreshed login to the config file. It changes only
// the token fields: s.cfg also holds values from flags and environment
// variables, which are for this command only.
func (s *savedTokenSource) saveToken(used string) {
	saved, err := config.LoadFile()
	if err != nil {
		return
	}
	if saved == nil {
		if !s.cfg.OAuthRefreshFromEnv {
			_ = s.cfg.Save()
		}
		return
	}
	// The user can log out or sign in elsewhere during the refresh.
	if saved.OAuthRefreshToken != used {
		return
	}
	saved.OAuthAccessToken = s.cfg.OAuthAccessToken
	saved.OAuthRefreshToken = s.cfg.OAuthRefreshToken
	saved.OAuthTokenExpiry = s.cfg.OAuthTokenExpiry
	saved.OAuthRefusedRefresh = ""
	_ = saved.Save()
}

// saveRefused records the refused token, so that the next commands stop
// before they send it again.
func (s *savedTokenSource) saveRefused(used string) {
	saved, err := config.LoadFile()
	if err != nil || saved == nil || saved.OAuthRefreshToken != used {
		return
	}
	saved.MarkRefreshRefused()
	_ = saved.Save()
}
