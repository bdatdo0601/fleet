package infra

import (
	"strings"
	"testing"
)

func TestInboxCloudFormationYAML(t *testing.T) {
	if strings.TrimSpace(InboxCloudFormationYAML) == "" {
		t.Fatal("InboxCloudFormationYAML is empty")
	}
	for _, want := range []string{
		"DomainName:",
		"MinLength: 1",
		"IntegrationSubtype: SQS-SendMessage",
		"POST /in/${IngestToken}/github",
		"POST /in/${IngestToken}/slack",
		"POST /in/${IngestToken}/generic",
		`v:${request.header.x-hub-signature-256}`,
		`v:${request.header.x-slack-signature}`,
		`v:${request.header.x-fleet-signature}`,
	} {
		if !strings.Contains(InboxCloudFormationYAML, want) {
			t.Fatalf("expected CloudFormation template to contain %q", want)
		}
	}
	if domBlock, _, ok := strings.Cut(InboxCloudFormationYAML, "HostedZoneId:"); !ok || strings.Contains(domBlock, "Default:") {
		t.Fatal("DomainName parameter must require user input without a hardcoded Default")
	}
	if strings.Contains(InboxCloudFormationYAML, "MessageAttributes: !Sub") {
		t.Fatal("MessageAttributes must not use !Sub so ${request.header.*} is preserved for API Gateway")
	}
	if strings.Contains(InboxCloudFormationYAML, "Value: !Ref IngestToken") {
		t.Fatal("IngestToken must not be exposed in CloudFormation Outputs")
	}
}
