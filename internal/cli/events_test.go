package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant"
)

func TestEventsInboxPolicyAndTemplateCLI(t *testing.T) {
	var out, errBuf bytes.Buffer
	rc := Run([]string{"events", "inbox-policy", "--queue-arn", "arn:aws:sqs:us-east-2:123456789012:fleet-inbox-events"}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc != 0 {
		t.Fatalf("inbox-policy failed rc=%d err=%s", rc, errBuf.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("expected valid IAM policy JSON, got %v: %s", err, out.String())
	}
	if !strings.Contains(out.String(), "sqs:ReceiveMessage") || !strings.Contains(out.String(), "arn:aws:sqs:us-east-2:123456789012:fleet-inbox-events") {
		t.Fatalf("unexpected policy output: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"events", "inbox-template"}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc != 0 {
		t.Fatalf("inbox-template failed rc=%d err=%s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "AWS::SQS::Queue") || !strings.Contains(out.String(), "POST /in/{token}/github") || !strings.Contains(out.String(), "DomainName:") || !strings.Contains(out.String(), "MinLength: 1") {
		t.Fatalf("unexpected template output")
	}
}

func TestEventsInboxDeployPassesTokenViaTempFile(t *testing.T) {
	binDir := t.TempDir()
	captureArgv := filepath.Join(binDir, "argv.txt")
	captureParams := filepath.Join(binDir, "params.json")
	captureMode := filepath.Join(binDir, "mode.txt")
	awsShim := filepath.Join(binDir, "aws")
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
    prev="$a"
  done
  exit 0
fi
if [ "$1" = "cloudformation" ] && [ "$2" = "describe-stacks" ]; then
  printf '[{"OutputKey":"QueueUrl","OutputValue":"https://sqs.us-east-1.amazonaws.com/123/q"},{"OutputKey":"QueueArn","OutputValue":"arn:aws:sqs:us-east-1:123:q"}]\n'
  exit 0
fi
exit 0
`
	if err := os.WriteFile(awsShim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	secretTok := "super-secret-ingest-token-123456"
	var out, errBuf bytes.Buffer
	rc := Run([]string{
		"events", "inbox-deploy",
		"--domain", "inbox.example.com",
		"--region", "us-east-1",
		"--zone-id", "Z123456",
		"--token", secretTok,
	}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc != 0 {
		t.Fatalf("events inbox-deploy failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	argvBytes, err := os.ReadFile(captureArgv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argvBytes), secretTok) {
		t.Fatalf("IngestToken leaked into aws argv: %s", string(argvBytes))
	}
	if !strings.Contains(string(argvBytes), "file://") {
		t.Fatalf("expected file:// parameter overrides in argv, got: %s", string(argvBytes))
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
	found := false
	for _, p := range params {
		if p.ParameterKey == "IngestToken" && p.ParameterValue == secretTok {
			found = true
		}
	}
	if !found {
		t.Fatalf("IngestToken not found in temp params file: %+v", params)
	}
}

func TestEventsInboxDeployRequiresOrPromptsDomainAndRegion(t *testing.T) {
	binDir := t.TempDir()
	awsShim := filepath.Join(binDir, "aws")
	if err := os.WriteFile(awsShim, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")

	var out, errBuf bytes.Buffer
	rc := Run([]string{"events", "inbox-deploy"}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc == 0 || !strings.Contains(errBuf.String(), "--domain is required") {
		t.Fatalf("expected missing --domain error in non-interactive mode, got rc=%d err=%q", rc, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"events", "inbox-deploy", "--domain", "inbox.example.com"}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	if rc == 0 || !strings.Contains(errBuf.String(), "--region is required") {
		t.Fatalf("expected missing --region error in non-interactive mode, got rc=%d err=%q", rc, errBuf.String())
	}

	var prompts []string
	dom, reg, err := resolveInboxDeployTarget("", "", "", &IO{
		AskLine: func(prompt string) (string, error) {
			prompts = append(prompts, prompt)
			if strings.Contains(prompt, "hostname") {
				return "inbox.example.com", nil
			}
			return "eu-west-1", nil
		},
	})
	if err != nil || dom != "inbox.example.com" || reg != "eu-west-1" || len(prompts) != 2 {
		t.Fatalf("unexpected prompted deploy target: dom=%q reg=%q prompts=%v err=%v", dom, reg, prompts, err)
	}
}

func TestParseSQSRegion(t *testing.T) {
	cases := map[string]string{
		"https://sqs.us-west-2.amazonaws.com/123456789012/q":    "us-west-2",
		"https://sqs.cn-north-1.amazonaws.com.cn/123/q":         "cn-north-1",
		"http://127.0.0.1:4566/123456789012/fleet-inbox-events": "",
		"not-a-url": "",
	}
	for urlStr, want := range cases {
		if got := assistant.ParseSQSRegion(urlStr); got != want {
			t.Fatalf("ParseSQSRegion(%q) = %q, want %q", urlStr, got, want)
		}
	}
}

func TestSyncInboxSecretsToSSMViaTempFile(t *testing.T) {
	binDir := t.TempDir()
	captureArgv := filepath.Join(binDir, "argv.txt")
	captureInput := filepath.Join(binDir, "ssm-input.json")
	captureMode := filepath.Join(binDir, "mode.txt")
	awsShim := filepath.Join(binDir, "aws")
	script := `#!/bin/sh
set -eu
if [ "$1" = "ssm" ] && [ "$2" = "put-parameter" ]; then
  printf '%s\n' "$@" > "` + captureArgv + `"
  prev=""
  for a in "$@"; do
    if [ "$prev" = "--cli-input-json" ]; then
      p="${a#file://}"
      stat -f '%Lp' "$p" > "` + captureMode + `" 2>/dev/null || stat -c '%a' "$p" > "` + captureMode + `"
      cp "$p" "` + captureInput + `"
    fi
    prev="$a"
  done
  exit 0
fi
exit 1
`
	if err := os.WriteFile(awsShim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	const secretVal = "super-secret-webhook-hmac-999"
	mappings, err := resolveInboxSecretMappings([]string{"GitHub=op://FleetAgent/GitHub/webhook_secret"}, "")
	if err != nil {
		t.Fatalf("resolveInboxSecretMappings failed: %v", err)
	}
	synced, err := syncInboxSecretsToSSM(t.Context(), "fleet-inbox", "us-east-1", "", mappings, func(_ context.Context, ref string) (string, error) {
		if ref != "op://FleetAgent/GitHub/webhook_secret" {
			t.Fatalf("unexpected op ref %q", ref)
		}
		return secretVal, nil
	})
	if err != nil || len(synced) != 1 || synced[0] != "/fleet/inbox/fleet-inbox/github" {
		t.Fatalf("syncInboxSecretsToSSM = (%v, %v)", synced, err)
	}

	argvBytes, err := os.ReadFile(captureArgv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argvBytes), secretVal) {
		t.Fatalf("secret leaked into aws argv: %s", string(argvBytes))
	}
	modeBytes, err := os.ReadFile(captureMode)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(modeBytes)) != "600" {
		t.Fatalf("expected 0600 ssm input temp file, got %q", strings.TrimSpace(string(modeBytes)))
	}
	inputBytes, err := os.ReadFile(captureInput)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(inputBytes, &doc); err != nil {
		t.Fatalf("decode ssm input json: %v", err)
	}
	if doc["Name"] != "/fleet/inbox/fleet-inbox/github" || doc["Type"] != "SecureString" || doc["Value"] != secretVal || doc["Overwrite"] != true {
		t.Fatalf("unexpected ssm put-parameter payload: %+v", doc)
	}
}
