// Package initcmd implements `linkwarden init`, the interactive first-run setup.
// (It can't be called "init": that name is reserved in Go.)
package initcmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/CerealKiller97/linkwarden-go-sdk"
	"github.com/linkwarden/cli/internal/utils"
	"github.com/linkwarden/cli/pkg/app"
	"github.com/linkwarden/cli/pkg/tui"
	"github.com/spf13/cobra"
)

// SkipAuthAnnotation marks a command that must run without credentials, so the
// root command doesn't demand LINKWARDEN_TOKEN before it.
const SkipAuthAnnotation = "linkwarden/skip-auth"

// cliTokenName names the session the Username / Password option signs in with,
// as listed under Settings → Access Tokens, and is the name suggested for a
// token the user creates there.
const cliTokenName = "linkwarden-cli"

// signOutTimeout bounds signing out a replaced session, so an unreachable old
// instance can't hold up init after the new sign-in has been saved.
const signOutTimeout = 5 * time.Second

// signInMethod is one entry in the "How would you like to set up your account?" menu.
type signInMethod struct {
	Label    string
	Password bool
}

var (
	methodPassword = signInMethod{Label: "Username / Password", Password: true}
	methodToken    = signInMethod{Label: "Access Token"}
)

// signInMethods builds the menu: username/password, unless the instance's login
// config says it turned password sign-in off, then the access token. Accounts
// that sign in with Google, Apple or another provider use the access token
// option, creating the token in the browser. Without a config (the instance
// couldn't be asked), both are offered.
func signInMethods(cfg *linkwarden.LoginConfig) []signInMethod {
	var methods []signInMethod

	if cfg == nil || cfg.CredentialsEnabled == nil || !strings.EqualFold(*cfg.CredentialsEnabled, "false") {
		methods = append(methods, methodPassword)
	}

	return append(methods, methodToken)
}

// openBrowser opens a URL in the user's browser; a variable so tests don't.
var openBrowser = utils.OpenBrowser

// newClient builds an SDK client; a variable so tests can point it elsewhere.
var newClient = func(baseURL string, token string) *linkwarden.Client {
	return linkwarden.New(baseURL, token)
}

func Command(app *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Set up the CLI with your Linkwarden account",
		Long: "Walks you through signing in to your Linkwarden instance with your username and " +
			"password or an access token, and saves the result to the CLI's config file.",
		Example: `  # Sign in (run it again any time to switch accounts or instances)
  linkwarden init`,
		Args:        cobra.NoArgs,
		Annotations: map[string]string{SkipAuthAnnotation: "true"},
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(app, cmd, args)
		},
	}
}

func run(app *app.App, cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()

	existing, err := utils.LoadConfig()
	if err != nil {
		return fmt.Errorf("reading existing config: %w", err)
	}

	fmt.Println()
	fmt.Println(banner(utils.ColorEnabled()))
	fmt.Println()

	if existing.Token != "" {
		_, answer, err := utils.Select(app,
			fmt.Sprintf("You're already set up for %s. Overwrite it?", existing.URL), []string{"No", "Yes"})
		if err != nil {
			return err
		}
		if answer != "Yes" {
			fmt.Println("Keeping your existing configuration.")
			return nil
		}
	}

	defaultURL := existing.URL
	if defaultURL == "" {
		defaultURL = utils.DefaultInstanceURL
	}

	rawURL, err := utils.InputDefault(app, "Linkwarden URL:", defaultURL, validateURL)
	if err != nil {
		return err
	}
	instanceURL := utils.NormalizeInstanceURL(rawURL)

	// Best effort: an older or unreachable instance just gets the default menu.
	loginCfg, err := newClient(instanceURL, "").Logins.Get(ctx)
	if err != nil {
		loginCfg = nil
	}

	method, err := pickSignInMethod(app, signInMethods(loginCfg))
	if err != nil {
		return err
	}

	var token string
	if method.Password {
		token, err = passwordFlow(ctx, app, instanceURL)
	} else {
		token, err = tokenFlow(app, instanceURL)
	}
	if err != nil {
		return err
	}

	user, err := verify(ctx, instanceURL, token)
	if err != nil {
		return err
	}

	path, err := utils.SaveConfig(utils.Config{URL: instanceURL, Token: token})
	if err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	signOutReplaced(ctx, existing, token)

	fmt.Println()
	fmt.Printf("%s Signed in as %s. Saved to %s\n",
		color(doneStyle, "✔"), user.Username, path)
	fmt.Println("You're all set. Try " + color(linkStyle, "linkwarden links list") + ".")

	return nil
}

// pickSignInMethod asks which sign-in method to use, or skips the question when
// there's only one, as on an instance with password sign-in turned off.
func pickSignInMethod(app *app.App, methods []signInMethod) (signInMethod, error) {
	if len(methods) == 1 {
		return methods[0], nil
	}

	labels := make([]string, len(methods))
	for i, m := range methods {
		labels[i] = m.Label
	}

	idx, _, err := utils.Select(app, "How would you like to set up your account?", labels)
	if err != nil {
		return signInMethod{}, err
	}

	return methods[idx], nil
}

// tokenFlow explains how to create an access token, opens the right settings
// page in the browser and asks the user to paste the token. It's also the way in
// for accounts that sign in with Google, Apple or another provider: that sign-in
// is an OAuth redirect that only ends in a browser session cookie, so the CLI
// can't receive a token from it; the user signs in in the browser and creates a
// token there instead.
func tokenFlow(app *app.App, instanceURL string) (string, error) {
	pageURL := accessTokensURL(instanceURL)

	fmt.Println()
	for _, line := range tokenSteps(pageURL, utils.ColorEnabled()) {
		fmt.Println(line)
	}
	fmt.Println()

	if err := openBrowser(pageURL); err != nil {
		fmt.Println("Couldn't open a browser; open the URL above manually.")
	}

	token, err := utils.Password(app, "Access token:", required("access token"))
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(token), nil
}

// tokenSteps is the numbered how-to tokenFlow prints.
func tokenSteps(pageURL string, colorOn bool) []string {
	step := stepStyle
	link := linkStyle
	c := func(style lipgloss.Style, s string) string {
		if !colorOn {
			return s
		}
		return style.Render(s)
	}

	steps := []string{
		fmt.Sprintf("Open %s (opening it in your browser now)", c(link, pageURL)),
		fmt.Sprintf("Click %s", c(link, "New Access Token")),
		fmt.Sprintf("Name it (e.g. %q), choose an expiry and click %s", cliTokenName, c(link, "Create Access Token")),
		"Copy the token and paste it below. It's only shown once.",
	}

	lines := []string{c(step, "Create a Personal Access Token in Linkwarden:")}
	for i, s := range steps {
		lines = append(lines, fmt.Sprintf("%s %s", c(step, fmt.Sprintf("%d.", i+1)), s))
	}

	return lines
}

// passwordFlow asks for email/username and password and signs in with them,
// returning the session token to save.
func passwordFlow(ctx context.Context, app *app.App, instanceURL string) (string, error) {
	username, err := utils.Input(app, "Email or username:", required("email or username"))
	if err != nil {
		return "", err
	}

	password, err := utils.Password(app, "Password:", required("password"))
	if err != nil {
		return "", err
	}

	return signIn(ctx, instanceURL, strings.TrimSpace(username), password)
}

// signIn signs in with a username and password and returns the session token,
// which the CLI saves and sends as its Bearer token, so the password is never
// stored. Linkwarden lists the session as cliTokenName under Settings → Access
// Tokens, where it can be revoked, the same way the mobile app and browser
// extension sign in.
func signIn(ctx context.Context, instanceURL string, username string, password string) (string, error) {
	session, err := newClient(instanceURL, "").Session.Create(ctx, linkwarden.CreateSessionRequest{
		Username:    username,
		Password:    password,
		SessionName: cliTokenName,
	})
	if err != nil {
		if hasStatus(err, http.StatusUnauthorized) {
			return "", errors.New("sign-in failed: check your email/username and password " +
				"(Linkwarden also refuses accounts whose email isn't verified yet)")
		}

		return "", fmt.Errorf("sign-in failed: %w", err)
	}

	return session, nil
}

// signOutReplaced signs out the session in the config init just replaced, so
// running init again doesn't leave a session behind on the instance for every
// sign-in. It's best effort: Linkwarden only revokes sessions this way, so an
// access token the user pasted earlier stays valid, and an unreachable instance
// or an already revoked session changes nothing.
func signOutReplaced(ctx context.Context, old utils.Config, newToken string) {
	if old.Token == "" || old.Token == newToken {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, signOutTimeout)
	defer cancel()

	_ = newClient(utils.NormalizeInstanceURL(old.URL), old.Token).Session.Delete(ctx)
}

// verify checks token against the instance and returns the signed-in user.
func verify(ctx context.Context, instanceURL string, token string) (*linkwarden.User, error) {
	user, err := newClient(instanceURL, token).Users.Me(ctx)
	if err != nil {
		if hasStatus(err, http.StatusUnauthorized) {
			return nil, errors.New("that token was rejected by " + instanceURL + ": check it and run init again")
		}

		return nil, fmt.Errorf("couldn't reach %s: %w", instanceURL, err)
	}

	return user, nil
}

// accessTokensURL is the Linkwarden settings page where access tokens are created.
func accessTokensURL(instanceURL string) string {
	return instanceURL + "/settings/access-tokens"
}

func validateURL(s string) error {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("enter a full URL, e.g. https://links.example.com")
	}

	return nil
}

func required(name string) func(string) error {
	return func(s string) error {
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("%s is required", name)
		}

		return nil
	}
}

func hasStatus(err error, status int) bool {
	var apiErr *linkwarden.APIError

	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}

// Styles share pkg/tui's Linkwarden palette with the rest of the CLI.
var (
	stepStyle = lipgloss.NewStyle().Bold(true).Foreground(tui.Sky)
	linkStyle = lipgloss.NewStyle().Foreground(tui.Ocean)
	doneStyle = lipgloss.NewStyle().Bold(true).Foreground(tui.Ocean)
)

func color(style lipgloss.Style, s string) string {
	if !utils.ColorEnabled() {
		return s
	}

	return style.Render(s)
}
