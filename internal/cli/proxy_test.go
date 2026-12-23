package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/proxy"
)

func TestProxyTemplateConfigureAndStatus(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("FLEET_STATE_DIR", stateDir)

	var out, errBuf bytes.Buffer
	rc := Run([]string{"proxy", "template"}, &IO{Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "AWS::Lightsail::Instance") || !strings.Contains(out.String(), "AWS::Lightsail::StaticIp") {
		t.Fatalf("proxy template failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	_, srvPub, err := proxy.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{
		"proxy", "configure",
		"--endpoint", "203.0.113.10:51820",
		"--server-pubkey", srvPub,
		"--host", "lighthouse.example.com",
		"--port", "443",
	}, &IO{Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "Client public key") {
		t.Fatalf("proxy configure failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	cfgPath := paths.ProxyConfigPath(stateDir)
	fi, err := os.Stat(cfgPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 proxy.json, got %v err=%v", fi.Mode().Perm(), err)
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"proxy", "status", "--json"}, &IO{Stdout: &out, Stderr: &errBuf})
	if rc != 0 {
		t.Fatalf("proxy status --json failed: rc=%d err=%q", rc, errBuf.String())
	}
	var statusPayload map[string]any
	if err := json.Unmarshal(out.Bytes(), &statusPayload); err != nil {
		t.Fatalf("decode proxy status JSON: %v (%s)", err, out.String())
	}
	if statusPayload["configured"] != true {
		t.Fatalf("expected configured=true, got %+v", statusPayload)
	}
	cfgMap, ok := statusPayload["config"].(map[string]any)
	if !ok {
		t.Fatalf("missing config object in status JSON: %+v", statusPayload)
	}
	if _, leaked := cfgMap["client_private_key"]; leaked {
		t.Fatalf("client_private_key must not appear in status JSON: %+v", cfgMap)
	}
	if cfgMap["has_private_key"] != true || cfgMap["endpoint"] != "203.0.113.10:51820" {
		t.Fatalf("unexpected status config fields: %+v", cfgMap)
	}
}

func TestProxyDestroyFailsClosedWhenNonInteractive(t *testing.T) {
	t.Setenv("FLEET_STATE_DIR", t.TempDir())
	binDir := t.TempDir()
	invokedMarker := filepath.Join(binDir, "aws-called")
	awsShim := filepath.Join(binDir, "aws")
	if err := os.WriteFile(awsShim, []byte("#!/bin/sh\ntouch "+invokedMarker+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	var out, errBuf bytes.Buffer
	rc := Run([]string{"proxy", "destroy", "--region", "us-east-1"}, &IO{
		Stdin:  strings.NewReader("y\n"),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc == 0 || !strings.Contains(errBuf.String(), "--yes") {
		t.Fatalf("expected non-interactive proxy destroy without --yes to fail closed, got rc=%d err=%q", rc, errBuf.String())
	}
	if _, err := os.Stat(invokedMarker); !os.IsNotExist(err) {
		t.Fatalf("aws must not be invoked when proxy destroy fails closed")
	}
}

func TestRunLightsailStackDeployRotatesWaitConditionAndReadsServerPubKey(t *testing.T) {
	binDir := t.TempDir()
	captureArgv := filepath.Join(binDir, "argv.txt")
	captureParams := filepath.Join(binDir, "params.json")
	captureTemplate := filepath.Join(binDir, "template.yaml")
	captureMode := filepath.Join(binDir, "mode.txt")
	describeOut := filepath.Join(binDir, "describe.json")
	awsShim := filepath.Join(binDir, "aws")
	_, srvPub, err := proxy.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	nestedPub, err := json.Marshal(map[string]string{"fleet-udp-proxy": srvPub})
	if err != nil {
		t.Fatal(err)
	}
	describeJSON, err := json.Marshal([]map[string]string{
		{"OutputKey": "StaticIp", "OutputValue": "203.0.113.10"},
		{"OutputKey": "ServerPublicKey", "OutputValue": string(nestedPub)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(describeOut, append(describeJSON, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
set -eu
if [ "$1" = "cloudformation" ] && [ "$2" = "deploy" ]; then
  printf '%s\n' "$@" > "` + captureArgv + `"
  prev=""
  for a in "$@"; do
    if [ "$prev" = "--parameter-overrides" ]; then
      p="${a#file://}"
      stat -f '%Lp' "$p" > "` + captureMode + `" 2>/dev/null || stat -c '%a' "$p" > "` + captureMode + `"
      cp "$p" "` + captureParams + `"
    fi
    if [ "$prev" = "--template-file" ]; then
      cp "$a" "` + captureTemplate + `"
    fi
    prev="$a"
  done
  exit 0
fi
if [ "$1" = "cloudformation" ] && [ "$2" = "describe-stacks" ]; then
  cat "` + describeOut + `"
  exit 0
fi
exit 0
`
	if err := os.WriteFile(awsShim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	_, cliPub, err := proxy.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	outputs, err := runLightsailStackDeploy(lightsailDeployOpts{
		Host:       "lighthouse.example.com",
		Port:       443,
		Region:     "us-east-1",
		StackName:  "fleet-udp-proxy",
		BundleID:   proxy.DefaultBundleID,
		WGPort:     proxy.DefaultWireGuardPort,
		PerIPRate:  proxy.DefaultPerIPRateLimit,
		GlobalRate: proxy.DefaultGlobalRateLimit,
		MaxMbit:    proxy.DefaultMaxMbitPerSec,
	}, cliPub, &IO{Stdout: &out, Stderr: &errBuf})
	if err != nil || outputs["StaticIp"] != "203.0.113.10" {
		t.Fatalf("runLightsailStackDeploy failed: outputs=%+v err=%v", outputs, err)
	}
	gotSrvPub, err := extractServerPublicKeyOutput(outputs["ServerPublicKey"], "fleet-udp-proxy")
	if err != nil || gotSrvPub != srvPub {
		t.Fatalf("extractServerPublicKeyOutput = (%q, %v), want %q", gotSrvPub, err, srvPub)
	}
	modeBytes, err := os.ReadFile(captureMode)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(modeBytes)) != "600" {
		t.Fatalf("expected 0600 params temp file, got mode %q", strings.TrimSpace(string(modeBytes)))
	}
	paramsBytes, err := os.ReadFile(captureParams)
	if err != nil {
		t.Fatal(err)
	}
	var params []cfnParam
	if err := json.Unmarshal(paramsBytes, &params); err != nil {
		t.Fatalf("decode params json: %v", err)
	}
	for _, p := range params {
		if p.ParameterKey == "ServerPrivateKey" {
			t.Fatalf("ServerPrivateKey must not be passed in CloudFormation params: %+v", params)
		}
	}
	tmplBytes, err := os.ReadFile(captureTemplate)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := string(tmplBytes)
	if strings.Contains(tmpl, lightsailWaitNonceToken) {
		t.Fatalf("expected WaitCondition nonce placeholder to be replaced in rendered template")
	}
	if !strings.Contains(tmpl, "ProxyWaitHandle2") || !strings.Contains(tmpl, "ProxyWaitCondition2") {
		t.Fatalf("expected rotated timestamped WaitCondition logical IDs in rendered template")
	}
	if strings.Contains(tmpl, "ServerPrivateKey") {
		t.Fatalf("rendered template must not reference ServerPrivateKey")
	}
}
