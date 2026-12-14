package cli

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func cmdAuth(args []string, cio *IO) error {
	if len(args) == 0 {
		return errors.New("usage: fleet auth setup|status|disable|jwks|cli-login")
	}
	switch args[0] {
	case "setup":
		return cmdAuthSetup(args[1:], cio)
	case "status":
		return cmdAuthStatus(args[1:], cio)
	case "disable":
		return cmdAuthDisable(args[1:], cio)
	case "jwks":
		return cmdAuthJWKS(args[1:], cio)
	case "cli-login":
		return cmdAuthCLILogin(args[1:], cio)
	default:
		return fmt.Errorf("unknown auth subcommand %q (expected setup|status|disable|jwks|cli-login)", args[0])
	}
}

func resolveAuthSetupValues(cio *IO, domain, issuerFlag, clientIDFlag, secretFlag, cookieDomainFlag string) (issuer, cid, sec, cookieDom string, err error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuerFlag), "/")
	if issuer == "" && domain != "" {
		issuer = "https://auth." + domain
	}
	if issuer == "" {
		return "", "", "", "", errors.New("--issuer is required when mesh TLS domain is not configured")
	}
	cookieDom = strings.TrimSpace(cookieDomainFlag)
	if cookieDom == "" && domain != "" {
		cookieDom = "." + domain
	}
	cid = strings.TrimSpace(clientIDFlag)
	if cid == "" && (cio.AskLine != nil || cio.isInteractive()) {
		ans, aErr := cio.askLine("Pocket ID OIDC Client ID: ")
		if aErr != nil {
			return "", "", "", "", aErr
		}
		cid = strings.TrimSpace(ans)
	}
	if cid == "" {
		return "", "", "", "", errors.New("--client-id is required")
	}
	sec = strings.TrimSpace(secretFlag)
	if sec == "" && (cio.AskSecret != nil || cio.isInteractive()) {
		ans, aErr := cio.askSecret("Pocket ID OIDC Client Secret (leave blank for public PKCE): ")
		if aErr != nil {
			return "", "", "", "", aErr
		}
		sec = strings.TrimSpace(ans)
	}
	return issuer, cid, sec, cookieDom, nil
}

func cmdAuthSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("auth setup", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	issuer := fs.String("issuer", "", "OIDC issuer URL (default: https://auth.<mesh-domain>)")
	clientID := fs.String("client-id", "", "OIDC Client ID from Pocket ID")
	clientSecret := fs.String("client-secret", "", "OIDC Client Secret (optional for public PKCE clients)")
	cookieDomain := fs.String("cookie-domain", "", "SSO cookie domain (default: .<mesh-domain>)")
	sessionDays := fs.Int("session-days", auth.DefaultSessionTTLDays, "sliding SSO session lifetime in days")
	requireCLISession := fs.Bool("require-cli-admin-session", false, "require short-lived CLI admin session tokens on sensitive remote mutations")
	cliTTLMin := fs.Int("cli-ttl-minutes", auth.DefaultCLIAdminSessionTTLMinutes, "CLI admin session lifetime in minutes")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	sd := cmp.Or(strings.TrimSpace(*stateDir), paths.StateDir())
	domain := detectMeshDomain(sd)
	resolvedIssuer, cid, sec, resolvedCookieDomain, err := resolveAuthSetupValues(cio, domain, *issuer, *clientID, *clientSecret, *cookieDomain)
	if err != nil {
		return err
	}
	if _, _, err := auth.EnsureIdentityKey(sd); err != nil {
		return err
	}
	if _, err := auth.EnsureSessionKey(sd); err != nil {
		return err
	}
	if _, _, err := auth.EnsureSSHCA(sd); err != nil {
		return err
	}
	saved, err := auth.SaveConfig(sd, auth.Config{
		Enabled:                   true,
		Issuer:                    resolvedIssuer,
		ClientID:                  cid,
		ClientSecret:              sec,
		SessionTTLDays:            *sessionDays,
		CookieDomain:              resolvedCookieDomain,
		RequireCLIAdminSession:    *requireCLISession,
		CLIAdminSessionTTLMinutes: *cliTTLMin,
	})
	if err != nil {
		return err
	}
	if api, aErr := client.ResolveAPI(""); aErr == nil {
		_ = client.Call(api, http.MethodPut, "/v1/auth/config", saved, 10*time.Second, nil, nil)
	}
	cio.info(fmt.Sprintf("enabled core edge auth (issuer: %s)", saved.Issuer))
	if domain != "" {
		cio.info(fmt.Sprintf("register callback URL in Pocket ID: https://%s/_fleet/auth/callback", domain))
	}
	if _, pErr := plugins.LoadOne(sd, plugins.PocketIDPluginName); pErr != nil && strings.Contains(saved.Issuer, "auth.") {
		cio.info("tip: pocket-id plugin is not installed yet; run 'fleet plugin install pocket-id'")
	}
	return nil
}

func cmdAuthStatus(args []string, cio *IO) error {
	fs := flag.NewFlagSet("auth status", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if strings.TrimSpace(*stateDir) == "" {
		if api, aErr := client.ResolveAPI(""); aErr == nil {
			var status map[string]any
			if cErr := client.Call(api, http.MethodGet, "/v1/auth/status", nil, 10*time.Second, nil, &status); cErr == nil {
				if *jsonOut {
					return writeJSONOut(cio.Stdout, status)
				}
				cfgMap, _ := status["config"].(map[string]any)
				cio.printf("Core Auth Enabled: %v\n", cfgMap["enabled"])
				cio.printf("Issuer:            %v\n", cfgMap["issuer"])
				cio.printf("JWKS Key ID:       %v\n", status["jwks_kid"])
				cio.printf("SSH User CA:       %v\n", status["has_ssh_ca"])
				cio.printf("Revocation Epoch:  %v\n", status["revocation_epoch"])
				return nil
			}
		}
	}
	sd := cmp.Or(strings.TrimSpace(*stateDir), paths.StateDir())
	cfg, err := auth.LoadConfig(sd)
	if err != nil {
		return err
	}
	var kid string
	if _, pub, kErr := auth.LoadIdentityKey(sd); kErr == nil {
		kid = auth.KeyID(pub)
	}
	sshCA := auth.LoadSSHCAPub(sd)
	out := map[string]any{
		"config":     cfg.Redact(),
		"jwks_kid":   kid,
		"ssh_ca_pub": sshCA,
		"has_ssh_ca": sshCA != "",
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, out)
	}
	cio.printf("Core Auth Enabled: %v\n", cfg.Enabled)
	cio.printf("Issuer:            %s\n", cmp.Or(cfg.Issuer, "-"))
	cio.printf("JWKS Key ID:       %s\n", cmp.Or(kid, "-"))
	cio.printf("SSH User CA:       %v\n", sshCA != "")
	return nil
}

func cmdAuthDisable(args []string, cio *IO) error {
	fs := flag.NewFlagSet("auth disable", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	sd := cmp.Or(strings.TrimSpace(*stateDir), paths.StateDir())
	cfg, err := auth.LoadConfig(sd)
	if err != nil {
		return err
	}
	cfg.Enabled = false
	if _, err := auth.SaveConfig(sd, cfg); err != nil {
		return err
	}
	if api, aErr := client.ResolveAPI(""); aErr == nil {
		_ = client.Call(api, http.MethodPut, "/v1/auth/config", cfg, 10*time.Second, nil, nil)
	}
	cio.info("core edge auth disabled")
	return nil
}

func cmdAuthJWKS(args []string, cio *IO) error {
	fs := flag.NewFlagSet("auth jwks", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	sd := cmp.Or(strings.TrimSpace(*stateDir), paths.StateDir())
	_, pub, err := auth.EnsureIdentityKey(sd)
	if err != nil {
		return err
	}
	raw, err := auth.BuildJWKS(pub)
	if err != nil {
		return err
	}
	cio.printf("%s\n", string(raw))
	return nil
}

func isLoopbackAPIURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

func cmdAuthCLILogin(args []string, cio *IO) error {
	return runAuthCLILogin(args, cio, time.Second)
}

func runAuthCLILogin(args []string, cio *IO, pollInterval time.Duration) error {
	fs := flag.NewFlagSet("auth cli-login", flag.ContinueOnError)
	ttlMin := fs.Int("ttl-minutes", auth.DefaultCLIAdminSessionTTLMinutes, "CLI admin session lifetime in minutes")
	noOpen := fs.Bool("no-open", false, "print the approval URL without opening a browser")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if isLoopbackAPIURL(api) {
		var resp struct {
			Token     string `json:"token"`
			Device    string `json:"device"`
			Subject   string `json:"subject"`
			ExpiresAt string `json:"expires_at"`
		}
		if err := client.Call(api, http.MethodPost, "/v1/auth/cli-session", map[string]any{
			"ttl_minutes": *ttlMin,
		}, 15*time.Second, nil, &resp); err != nil {
			return err
		}
		if err := auth.SaveCLISessionToken(resp.Token); err != nil {
			return err
		}
		cio.info(fmt.Sprintf("saved CLI admin session for %s (expires %s)", resp.Device, resp.ExpiresAt))
		return nil
	}
	return runRemoteAuthCLILogin(api, *ttlMin, *noOpen, cio, pollInterval)
}

func runRemoteAuthCLILogin(api string, ttlMin int, noOpen bool, cio *IO, pollInterval time.Duration) error {
	var startResp struct {
		ChallengeID  string `json:"challenge_id"`
		Secret       string `json:"secret"`
		AuthorizeURL string `json:"authorize_url"`
		ExpiresAt    string `json:"expires_at"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/auth/cli-session/start", map[string]any{
		"ttl_minutes": ttlMin,
	}, 15*time.Second, nil, &startResp); err != nil {
		return err
	}
	cleanURL, uErr := validateBrowserURL(startResp.AuthorizeURL)
	if uErr != nil {
		return fmt.Errorf("server returned invalid authorize_url: %w", uErr)
	}
	cio.info("open this URL in your browser to approve CLI admin login: " + cleanURL)
	if !noOpen {
		openLocalBrowser(cleanURL)
	}

	deadline := time.Now().Add(5 * time.Minute)
	if exp, pErr := time.Parse(time.RFC3339, startResp.ExpiresAt); pErr == nil {
		deadline = exp
	}
	for time.Now().Before(deadline) {
		var pollResp struct {
			Status    string `json:"status"`
			Token     string `json:"token"`
			Device    string `json:"device"`
			Subject   string `json:"subject"`
			ExpiresAt string `json:"expires_at"`
		}
		if err := client.Call(api, http.MethodPost, "/v1/auth/cli-session/poll", map[string]any{
			"challenge_id": startResp.ChallengeID,
			"secret":       startResp.Secret,
		}, 15*time.Second, nil, &pollResp); err != nil {
			return err
		}
		switch pollResp.Status {
		case "approved":
			if err := auth.SaveCLISessionToken(pollResp.Token); err != nil {
				return err
			}
			cio.info(fmt.Sprintf("saved CLI admin session for %s as %s (expires %s)", pollResp.Device, cmp.Or(pollResp.Subject, pollResp.Device), pollResp.ExpiresAt))
			return nil
		case "denied":
			return errors.New("CLI admin login was denied")
		case "pending":
			time.Sleep(pollInterval)
		default:
			return fmt.Errorf("unexpected CLI login poll status %q", pollResp.Status)
		}
	}
	return errors.New("timed out waiting for browser approval of CLI admin login")
}

// injectPluginAuthEnv sets FLEET_IDENTITY_PUBKEY and FLEET_AUTH_REQUIRED when core auth is configured.
func injectPluginAuthEnv(stateDir string, env []string) []string {
	cfg, err := auth.LoadConfig(stateDir)
	if err != nil || !cfg.Enabled {
		return env
	}
	_, pub, err := auth.LoadIdentityKey(stateDir)
	if err != nil {
		return env
	}
	return append(env,
		"FLEET_AUTH_REQUIRED=true",
		"FLEET_IDENTITY_PUBKEY="+auth.EncodePublicKeyBase64(pub),
	)
}
