package initcmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/CerealKiller97/linkwarden-go-sdk"
	"github.com/linkwarden/cli/internal/utils"
	"github.com/stretchr/testify/require"
)

// fakeServer is a fake Linkwarden instance that records sign-outs.
type fakeServer struct {
	*httptest.Server

	mu        sync.Mutex
	signedOut []string

	// passwordSignInOff makes /api/v1/logins report password sign-in turned
	// off. Otherwise the route 404s, like an older instance.
	passwordSignInOff atomic.Bool
}

// SignedOut returns the Bearer tokens DELETE /api/v1/session was called with.
func (f *fakeServer) SignedOut() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.signedOut)
}

// fakeLinkwarden serves the endpoints init uses. Signing in as alice/hunter2
// returns sessionToken. Both sessionToken and apiToken may call /users/me, as
// Linkwarden accepts sessions and access tokens alike. Init must never mint an
// access token: the session it signs in with is what it saves.
func fakeLinkwarden(t *testing.T, sessionToken string, apiToken string) *fakeServer {
	t.Helper()

	respond := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}

	fake := &fakeServer{}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/logins", func(w http.ResponseWriter, r *http.Request) {
		if !fake.passwordSignInOff.Load() {
			http.NotFound(w, r)
			return
		}
		respond(w, http.StatusOK, map[string]any{
			"credentialsEnabled": "false",
			"buttonAuths":        []map[string]string{{"method": "google", "name": "Google"}},
		})
	})
	mux.HandleFunc("POST /api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Username, Password, SessionName string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Username != "alice" || req.Password != "hunter2" {
			respond(w, http.StatusUnauthorized, map[string]string{"response": "Invalid credentials."})
			return
		}
		respond(w, http.StatusOK, map[string]any{"response": map[string]string{"token": sessionToken}})
	})
	mux.HandleFunc("DELETE /api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.signedOut = append(fake.signedOut, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		fake.mu.Unlock()
		respond(w, http.StatusOK, map[string]string{"response": "Session revoked."})
	})
	mux.HandleFunc("POST /api/v1/tokens", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("init minted an access token; it should save the session it signed in with")
		respond(w, http.StatusInternalServerError, map[string]string{"response": "unexpected"})
	})
	mux.HandleFunc("GET /api/v1/users/me", func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+sessionToken && auth != "Bearer "+apiToken {
			respond(w, http.StatusUnauthorized, map[string]string{"response": "nope"})
			return
		}
		respond(w, http.StatusOK, map[string]any{"response": map[string]any{"id": 1, "username": "alice"}})
	})

	fake.Server = httptest.NewServer(mux)
	t.Cleanup(fake.Close)

	return fake
}

func TestSignInReturnsSessionToken(t *testing.T) {
	assert := require.New(t)
	srv := fakeLinkwarden(t, "session-jwt", "api-token")

	token, err := signIn(context.Background(), srv.URL, "alice", "hunter2")
	assert.NoError(err)
	assert.Equal("session-jwt", token)
}

func TestSignInWrongPassword(t *testing.T) {
	assert := require.New(t)
	srv := fakeLinkwarden(t, "session-jwt", "api-token")

	_, err := signIn(context.Background(), srv.URL, "alice", "wrong")
	assert.ErrorContains(err, "sign-in failed")
}

func TestVerify(t *testing.T) {
	assert := require.New(t)
	srv := fakeLinkwarden(t, "session-jwt", "api-token")

	user, err := verify(context.Background(), srv.URL, "api-token")
	assert.NoError(err)
	assert.Equal("alice", user.Username)

	_, err = verify(context.Background(), srv.URL, "bad-token")
	assert.ErrorContains(err, "rejected")
}

func TestAccessTokensURL(t *testing.T) {
	require.Equal(t, "https://links.example.com/settings/access-tokens",
		accessTokensURL("https://links.example.com"))
}

func TestValidateURL(t *testing.T) {
	assert := require.New(t)

	assert.NoError(validateURL("https://cloud.linkwarden.app"))
	assert.NoError(validateURL(" http://localhost:3000/ "))
	assert.Error(validateURL("links.example.com"))
	assert.Error(validateURL("ftp://links.example.com"))
	assert.Error(validateURL(""))
}

func TestCommandFailsWithoutInteractiveTerminal(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	utils.SetNonInteractive(true)
	t.Cleanup(func() { utils.SetNonInteractive(false) })

	cmd := Command(nil)
	cmd.SetArgs(nil)
	require.ErrorContains(t, cmd.Execute(), "interactive terminal")
}

func labelsOf(methods []signInMethod) []string {
	labels := make([]string, len(methods))
	for i, m := range methods {
		labels[i] = m.Label
	}

	return labels
}

func TestSignInMethods(t *testing.T) {
	assert := require.New(t)
	str := func(s string) *string { return &s }
	both := []string{"Username / Password", "Access Token"}

	// Instance couldn't be asked: both, username/password first.
	assert.Equal(both, labelsOf(signInMethods(nil)))
	assert.True(signInMethods(nil)[0].Password)

	// SSO providers get no entries of their own: those accounts use a token.
	assert.Equal(both, labelsOf(signInMethods(&linkwarden.LoginConfig{
		CredentialsEnabled: str("true"),
		ButtonAuths: []linkwarden.ButtonAuth{
			{Method: "google", Name: "Google"},
			{Method: "apple", Name: "Apple"},
		},
	})))

	// Username/password hidden when the instance turned it off.
	assert.Equal([]string{"Access Token"}, labelsOf(signInMethods(&linkwarden.LoginConfig{
		CredentialsEnabled: str("false"),
		ButtonAuths:        []linkwarden.ButtonAuth{{Method: "apple", Name: "Apple"}},
	})))
}

func TestTokenSteps(t *testing.T) {
	assert := require.New(t)
	page := "https://links.example.com/settings/access-tokens"

	steps := tokenSteps(page, false)
	assert.Len(steps, 5) // heading + 4 steps
	assert.Contains(steps[1], page)
}

func TestBanner(t *testing.T) {
	assert := require.New(t)

	plain := banner(false)
	assert.NotContains(plain, "\x1b[", "no ANSI codes without color")
	assert.Contains(plain, "Welcome to Linkwarden CLI")
	assert.Len(strings.Split(plain, "\n"), len(logo))

	assert.Contains(banner(true), "\x1b[", "styled with color on")
}
