package cli

import (
	"bytes"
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
	if !strings.Contains(out.String(), "SQS-SendMessage") || !strings.Contains(out.String(), "DomainName:") || !strings.Contains(out.String(), "MinLength: 1") {
		t.Fatalf("unexpected template output")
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
