package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/system"
)

const (
	releaseSigningKeyEnv      = "FLEET_RELEASE_SIGNING_KEY"
	releaseMLDSASigningKeyEnv = "FLEET_RELEASE_SIGNING_KEY_MLDSA"
)

func cmdRelease(args []string, cio *IO) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleet release <init-trust|keygen|set-token|sign|check>")
	}
	switch args[0] {
	case "init-trust":
		return cmdReleaseInitTrust(args[1:], cio)
	case "keygen":
		return cmdReleaseKeygen(args[1:], cio)
	case "set-token":
		return cmdReleaseSetToken(args[1:], cio)
	case "sign":
		return cmdReleaseSign(args[1:], cio)
	case "check":
		return cmdReleaseCheck(args[1:], cio)
	default:
		return fmt.Errorf("unknown release command %q (expected init-trust, keygen, set-token, sign, or check)", args[0])
	}
}

func writeNewPrivateKeyFile(path, priv string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, priv+"\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// cmdReleaseInitTrust generates (or formats) a FLEET_RELEASE_TRUST_JSON payload for CI release builds.
func cmdReleaseInitTrust(args []string, cio *IO) error {
	fs := flag.NewFlagSet("release init-trust", flag.ContinueOnError)
	repo := fs.String("repo", "", "GitHub owner/repo hosting signed releases (e.g. alice/fleet-releases)")
	outDir := fs.String("out-dir", "", "generate new Ed25519 + ML-DSA-87 private keys in this directory (mode 0600)")
	edPubFlag := fs.String("ed25519-pub", "", "existing base64 Ed25519 public key")
	mlPubFlag := fs.String("mldsa-pub", "", "existing base64 ML-DSA-87 public key")
	if _, err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	r := strings.TrimSpace(*repo)
	dir := strings.TrimSpace(*outDir)
	edPub := strings.TrimSpace(*edPubFlag)
	mlPub := strings.TrimSpace(*mlPubFlag)
	if r == "" {
		return fmt.Errorf("usage: fleet release init-trust --repo OWNER/REPO (--out-dir DIR | --ed25519-pub PUB --mldsa-pub PUB)")
	}
	if dir != "" && (edPub != "" || mlPub != "") {
		return fmt.Errorf("--out-dir cannot be combined with --ed25519-pub or --mldsa-pub")
	}
	if dir == "" && (edPub == "" || mlPub == "") {
		return fmt.Errorf("provide --out-dir DIR to generate keys or both --ed25519-pub and --mldsa-pub")
	}

	var edPrivPath, mlPrivPath string
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		var edPriv, mlPriv string
		var err error
		edPub, edPriv, err = release.GenerateKey()
		if err != nil {
			return err
		}
		mlPub, mlPriv, err = release.GenerateMLDSAKey()
		if err != nil {
			return err
		}
		edPrivPath = filepath.Join(dir, "fleet-release.key")
		if err := writeNewPrivateKeyFile(edPrivPath, edPriv); err != nil {
			return err
		}
		mlPrivPath = filepath.Join(dir, "fleet-release-mldsa.key")
		if err := writeNewPrivateKeyFile(mlPrivPath, mlPriv); err != nil {
			_ = os.Remove(edPrivPath)
			return err
		}
	}

	trustBytes, err := release.FormatTrustJSON(r, []string{edPub}, []string{mlPub})
	if err != nil {
		return err
	}
	cio.printf("%s", trustBytes)
	cio.printf("\nNext (run in your code repository):\n")
	cio.printf("  1. gh variable set FLEET_RELEASE_TRUST_JSON --body '%s'\n", strings.TrimSpace(string(trustBytes)))
	if dir != "" {
		cio.printf("  2. gh secret set %s < %s\n", releaseSigningKeyEnv, edPrivPath)
		cio.printf("  3. gh secret set %s < %s\n", releaseMLDSASigningKeyEnv, mlPrivPath)
		cio.printf("  4. Back up %s and %s in your password manager, then delete them.\n", edPrivPath, mlPrivPath)
	}
	cio.printf("  If %s is a separate/private release repo:\n", r)
	cio.printf("    - gh secret set FLEET_RELEASE_PUBLISH_TOKEN  # fine-grained PAT with Contents: Read and write on %s\n", r)
	cio.printf("    - On the lighthouse: printf '%%s\\n' \"$READ_PAT\" | sudo fleet release set-token\n")
	return nil
}

// cmdReleaseSetToken installs or clears the root-owned GitHub token used by the lighthouse to fetch private releases.
func cmdReleaseSetToken(args []string, cio *IO) error {
	fs := flag.NewFlagSet("release set-token", flag.ContinueOnError)
	clearToken := fs.Bool("clear", false, "remove the stored release token")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if !system.IsRoot() {
		return fmt.Errorf("fleet release set-token runs as root (sudo fleet release set-token)")
	}
	tokenPath := paths.ReleaseTokenPath()
	if *clearToken {
		if err := os.Remove(tokenPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		cio.printf("removed %s\n", tokenPath)
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(cio.Stdin, 4096))
	if err != nil {
		return err
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return fmt.Errorf("empty token; pipe a GitHub token on stdin")
	}
	if _, err := system.WriteRootFile(tokenPath, tok+"\n", 0o600); err != nil {
		return err
	}
	cio.printf("wrote %s (mode 0600)\n", tokenPath)
	return nil
}

// cmdReleaseKeygen writes a new private signing key to a 0600 file and prints only the public key.
func cmdReleaseKeygen(args []string, cio *IO) error {
	fs := flag.NewFlagSet("release keygen", flag.ContinueOnError)
	out := fs.String("out", "", "write the private key seed to this new file (mode 0600)")
	alg := fs.String("alg", "ed25519", "signing algorithm (ed25519 or mldsa87)")
	if _, err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return fmt.Errorf("usage: fleet release keygen [--alg ed25519|mldsa87] --out PRIVATE_KEY_FILE")
	}
	var (
		pub, priv          string
		err                error
		trustField, envVar string
	)
	switch strings.ToLower(strings.TrimSpace(*alg)) {
	case "ed25519":
		pub, priv, err = release.GenerateKey()
		trustField = "keys"
		envVar = releaseSigningKeyEnv
	case "mldsa87":
		pub, priv, err = release.GenerateMLDSAKey()
		trustField = "mldsa_keys"
		envVar = releaseMLDSASigningKeyEnv
	default:
		return fmt.Errorf("unsupported algorithm %q (expected ed25519 or mldsa87)", *alg)
	}
	if err != nil {
		return err
	}
	if err := writeNewPrivateKeyFile(*out, priv); err != nil {
		return err
	}
	cio.printf("public key: %s\n", pub)
	cio.printf("private key written to %s\n\n", *out)
	cio.printf("Next:\n  1. Include this key in %q of FLEET_RELEASE_TRUST_JSON (or run 'fleet release init-trust').\n", trustField)
	cio.printf("  2. gh secret set %s < %s\n  3. Delete %s after storing it in your password manager.\n", envVar, *out, *out)
	return nil
}

// cmdReleaseSign writes manifest.json, manifest.json.sig, and manifest.json.mldsa.sig for --dir (CI only).
func cmdReleaseSign(args []string, cio *IO) error {
	fs := flag.NewFlagSet("release sign", flag.ContinueOnError)
	dir := fs.String("dir", "", "directory holding fleet-{darwin,linux}-{arm64,amd64}")
	commit := fs.String("commit", "", "release commit SHA")
	seq := fs.Int64("seq", 0, "release sequence (the commit's Unix time)")
	builtAt := fs.String("built-at", "", "release build time (RFC 3339)")
	if _, err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if *dir == "" || *commit == "" || *seq <= 0 || *builtAt == "" {
		return fmt.Errorf("usage: fleet release sign --dir DIR --commit SHA --seq UNIX_TIME --built-at RFC3339 (keys in $%s and $%s)", releaseSigningKeyEnv, releaseMLDSASigningKeyEnv)
	}
	m, err := release.SignDir(release.SignDirOptions{
		Dir:        *dir,
		Commit:     *commit,
		Seq:        *seq,
		BuiltAt:    *builtAt,
		Ed25519Key: os.Getenv(releaseSigningKeyEnv),
		MLDSAKey:   os.Getenv(releaseMLDSASigningKeyEnv),
	})
	if err != nil {
		return err
	}
	cio.printf("signed release %s (seq %d) in %s\n", m.ShortCommit(), m.Seq, *dir)
	return nil
}

func cmdReleaseCheck(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("release check", args); err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res struct {
		OK              bool `json:"ok"`
		Triggered       bool `json:"triggered"`
		CooldownSeconds int  `json:"cooldown_seconds"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/release/check", map[string]string{"reason": "cli_release_check"}, 10*time.Second, nil, &res); err != nil {
		return err
	}
	if res.Triggered {
		cio.printf("release check triggered on lighthouse\n")
	} else {
		cio.printf("release check already queued (cooldown %ds remaining)\n", res.CooldownSeconds)
	}
	return nil
}
