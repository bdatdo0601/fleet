package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestApproveMobileTemplate(t *testing.T) {
	tmp := t.TempDir()
	etcDir := filepath.Join(tmp, "etc")
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_NEBULA_ETC", etcDir)

	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/mobile-template" {
			gotQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(core.MobileTemplateResult{
				CA:    "-----BEGIN NEBULA CERTIFICATE-----\nCA\n-----END NEBULA CERTIFICATE-----",
				CAID:  "abc123",
				Group: "admin",
				Lighthouse: &core.LighthouseInfo{
					IP:         "10.213.0.1",
					Address:    "home.example.com:443",
					LANAddress: "192.168.1.50:443",
					DNSDomain:  "fleet.example.com",
				},
				Config: "pki:\n  ca: |\n    test\nstatic_host_map:\n  \"10.213.0.1\":\n    - \"home.example.com:443\"\n",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	nodeBytes, _ := json.Marshal(client.NodeConfig{Name: "lighthouse", API: srv.URL})
	if err := os.WriteFile(filepath.Join(etcDir, "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	outFile := filepath.Join(tmp, "out", "mobile.yml")
	var out, errBuf bytes.Buffer
	rc := Run([]string{"approve-mobile", "--template", "--group", "admin", "--out", outFile}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc != 0 {
		t.Fatalf("approve-mobile --template failed rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}
	if gotQuery != "group=admin" {
		t.Fatalf("expected query group=admin, got %q", gotQuery)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "static_host_map:") {
		t.Fatalf("unexpected template file contents: %s", string(raw))
	}

	// Refuse overwrite without --force.
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"approve-mobile", "--template", "--out", outFile}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc == 0 || !strings.Contains(errBuf.String(), "already exists") {
		t.Fatalf("expected overwrite refusal, got rc=%d err=%s", rc, errBuf.String())
	}

	// Stdout mode with --out -.
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"approve-mobile", "--template", "--out", "-"}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc != 0 || !strings.Contains(out.String(), "static_host_map:") {
		t.Fatalf("expected stdout template output, got rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}
}

func TestApproveMobileGenerateKey(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	if err := f.SetTLS(tlsdns.Config{
		Domain:     "fleet.example.com",
		PrivateDNS: true,
	}); err != nil {
		t.Fatal(err)
	}

	outFile := filepath.Join(tmp, "iphone.nebula.yml")
	var out, errBuf bytes.Buffer
	rc := Run([]string{"approve-mobile", "iphone", "--generate-key", "--out", outFile}, &IO{
		Stdin:         strings.NewReader(""),
		Stdout:        &out,
		Stderr:        &errBuf,
		ConfirmFn:     func(string) error { return nil },
		AskPassphrase: func(bool) (string, error) { return testPass, nil },
	})
	if rc != 0 {
		t.Fatalf("approve-mobile --generate-key failed rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}

	fi, err := os.Stat(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 mode on %s, got %o", outFile, fi.Mode().Perm())
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(raw)
	for _, want := range []string{
		"  ca: |",
		"  cert: |",
		"  key: |",
		"static_host_map:",
		"192.168.1.50:443",
		"home.example.com:443",
		"mobile_nebula:",
		"fleet.example.com",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("missing %q in generated YAML:\n%s", want, cfg)
		}
	}

	// Refuse overwrite without --force.
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"approve-mobile", "iphone", "--generate-key", "--replace", "--out", outFile}, &IO{
		Stdin:         strings.NewReader(""),
		Stdout:        &out,
		Stderr:        &errBuf,
		ConfirmFn:     func(string) error { return nil },
		AskPassphrase: func(bool) (string, error) { return testPass, nil },
	})
	if rc == 0 || !strings.Contains(errBuf.String(), "already exists") {
		t.Fatalf("expected overwrite refusal without --force, got rc=%d err=%s", rc, errBuf.String())
	}

	// Allow overwrite with --force and --replace.
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"approve-mobile", "iphone", "--generate-key", "--replace", "--force", "--out", outFile}, &IO{
		Stdin:         strings.NewReader(""),
		Stdout:        &out,
		Stderr:        &errBuf,
		ConfirmFn:     func(string) error { return nil },
		AskPassphrase: func(bool) (string, error) { return testPass, nil },
	})
	if rc != 0 {
		t.Fatalf("expected overwrite with --force to succeed, got rc=%d err=%s", rc, errBuf.String())
	}
}

func TestApproveMobilePasteAndQR(t *testing.T) {
	_, _, tmp := setupCLIServer(t)

	pubFile := filepath.Join(tmp, "ipad.pub")
	if err := pki.Keygen(filepath.Join(tmp, "ipad.key"), pubFile); err != nil {
		t.Fatal(err)
	}
	pubPEM, err := os.ReadFile(pubFile)
	if err != nil {
		t.Fatal(err)
	}

	// With --qr.
	var outQR, errQR bytes.Buffer
	rc := Run([]string{"approve-mobile", "ipad", "--qr"}, &IO{
		Stdin:         strings.NewReader(string(pubPEM)),
		Stdout:        &outQR,
		Stderr:        &errQR,
		ConfirmFn:     func(string) error { return nil },
		AskPassphrase: func(bool) (string, error) { return testPass, nil },
	})
	if rc != 0 {
		t.Fatalf("approve-mobile --qr failed rc=%d out=%s err=%s", rc, outQR.String(), errQR.String())
	}
	for _, want := range []string{
		"--- Certificate QR",
		"--- CA QR",
		"█",
		"--- Certificate (paste into the app) ---",
		"--- CA (paste into the app) ---",
		"--- Hosts ---",
		"--- Relays ---",
	} {
		if !strings.Contains(outQR.String(), want) {
			t.Fatalf("missing %q in --qr output:\n%s", want, outQR.String())
		}
	}

	// Without --qr (backwards-compatible output).
	var outPlain, errPlain bytes.Buffer
	rc = Run([]string{"approve-mobile", "ipad", "--replace"}, &IO{
		Stdin:         strings.NewReader(string(pubPEM)),
		Stdout:        &outPlain,
		Stderr:        &errPlain,
		ConfirmFn:     func(string) error { return nil },
		AskPassphrase: func(bool) (string, error) { return testPass, nil },
	})
	if rc != 0 {
		t.Fatalf("approve-mobile plain failed rc=%d err=%s", rc, errPlain.String())
	}
	if strings.Contains(outPlain.String(), "Certificate QR") || strings.Contains(outPlain.String(), "█") {
		t.Fatalf("plain output should not render QR codes:\n%s", outPlain.String())
	}
	if !strings.Contains(outPlain.String(), "--- Certificate (paste into the app) ---") {
		t.Fatalf("expected standard text output:\n%s", outPlain.String())
	}
}

func TestSetAndCertRenewMobileQR(t *testing.T) {
	_, _, tmp := setupCLIServer(t)

	pubFile := filepath.Join(tmp, "phone.pub")
	if err := pki.Keygen(filepath.Join(tmp, "phone.key"), pubFile); err != nil {
		t.Fatal(err)
	}
	pubPEM, err := os.ReadFile(pubFile)
	if err != nil {
		t.Fatal(err)
	}

	var outApprove, errApprove bytes.Buffer
	rc := Run([]string{"approve-mobile", "phone"}, &IO{
		Stdin:         strings.NewReader(string(pubPEM)),
		Stdout:        &outApprove,
		Stderr:        &errApprove,
		ConfirmFn:     func(string) error { return nil },
		AskPassphrase: func(bool) (string, error) { return testPass, nil },
	})
	if rc != 0 {
		t.Fatalf("approve-mobile phone failed rc=%d out=%s err=%s", rc, outApprove.String(), errApprove.String())
	}

	runCmd := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := Run(args, &IO{
			Stdin:         strings.NewReader(""),
			Stdout:        &out,
			Stderr:        &errBuf,
			AskPassphrase: func(bool) (string, error) { return testPass, nil },
		})
		if code != 0 {
			t.Fatalf("%v failed rc=%d out=%s err=%s", args, code, out.String(), errBuf.String())
		}
		return out.String()
	}

	renewQR := runCmd("cert", "renew", "phone", "--group", "mobile-admin", "--qr")
	for _, want := range []string{"--- Certificate QR", "--- CA QR", "█", "remains valid until expiry"} {
		if !strings.Contains(renewQR, want) {
			t.Fatalf("cert renew --qr missing %q:\n%s", want, renewQR)
		}
	}

	setQR := runCmd("set", "phone", "--group", "mobile-admin", "--qr")
	for _, want := range []string{"--- Certificate QR", "--- CA QR", "█"} {
		if !strings.Contains(setQR, want) {
			t.Fatalf("set --qr missing %q:\n%s", want, setQR)
		}
	}

	renewPlain := runCmd("cert", "renew", "phone", "--group", "mobile-admin")
	if strings.Contains(renewPlain, "Certificate QR") || strings.Contains(renewPlain, "█") {
		t.Fatalf("cert renew without --qr should not print QR:\n%s", renewPlain)
	}

	setPlain := runCmd("set", "phone", "--group", "mobile-admin")
	if strings.Contains(setPlain, "Certificate QR") || strings.Contains(setPlain, "█") {
		t.Fatalf("set without --qr should not print QR:\n%s", setPlain)
	}
}

func TestApproveMobileInvalidFlagCombinations(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "template_with_name",
			args: []string{"approve-mobile", "--template", "iphone"},
			want: "usage: fleet approve-mobile --template",
		},
		{
			name: "template_with_qr",
			args: []string{"approve-mobile", "--template", "--qr"},
			want: "--template cannot be combined",
		},
		{
			name: "generate_key_with_qr",
			args: []string{"approve-mobile", "iphone", "--generate-key", "--qr"},
			want: "--generate-key cannot be combined with --qr",
		},
		{
			name: "generate_key_stdout",
			args: []string{"approve-mobile", "iphone", "--generate-key", "--out", "-"},
			want: "cannot write private key to stdout",
		},
		{
			name: "out_without_mode",
			args: []string{"approve-mobile", "iphone", "--out", "foo.yml"},
			want: "require --generate-key or --template",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			rc := Run(tc.args, &IO{
				Stdin:  strings.NewReader(""),
				Stdout: &out,
				Stderr: &errBuf,
			})
			if rc == 0 || !strings.Contains(errBuf.String(), tc.want) {
				t.Fatalf("expected error containing %q, got rc=%d err=%q", tc.want, rc, errBuf.String())
			}
		})
	}
}
