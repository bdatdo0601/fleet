package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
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
	if !strings.Contains(out.String(), "SQS-SendMessage") || !strings.Contains(out.String(), "inbox.fleet.datbdo.com") {
		t.Fatalf("unexpected template output")
	}
}
