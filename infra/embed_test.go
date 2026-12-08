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

func TestLightsailProxyCloudFormationYAML(t *testing.T) {
	if strings.TrimSpace(LightsailProxyCloudFormationYAML) == "" {
		t.Fatal("LightsailProxyCloudFormationYAML is empty")
	}
	for _, want := range []string{
		"AWS::Lightsail::Instance",
		"AWS::Lightsail::StaticIp",
		"NoEcho: true",
		"ubuntu_24_04",
		"nano_3_0",
		"nftables",
		"masquerade",
		"dnat to 10.99.0.2",
		"wg-quick@wg0",
		"burst 1024 kbytes",
		"nf_conntrack_udp_timeout=15",
		"modprobe nf_conntrack",
		"sysctl -e --system",
		"systemctl restart nftables",
		"systemctl restart wg-quick@wg0",
		"nf_conntrack_max=65536",
		"chmod 600 /var/log/cloud-init.log",
		"set -eu",
		"StaticIpName:",
		"HasStaticIpName",
	} {
		if !strings.Contains(LightsailProxyCloudFormationYAML, want) {
			t.Fatalf("expected Lightsail CloudFormation template to contain %q", want)
		}
	}
	if strings.Contains(LightsailProxyCloudFormationYAML, "pipefail") {
		t.Fatal("Lightsail UserData must remain POSIX /bin/sh compatible without pipefail")
	}
	if strings.Contains(LightsailProxyCloudFormationYAML, "Value: !Ref ServerPrivateKey") {
		t.Fatal("ServerPrivateKey must not be exposed in CloudFormation Outputs")
	}
	for _, unescaped := range []string{"${IFACE}", "${PER_IP_BURST}", "${GLOBAL_BURST}", "${MAX_KBPS}"} {
		if strings.Contains(LightsailProxyCloudFormationYAML, unescaped) {
			t.Fatalf("bash variable %s must not use ${...} inside CloudFormation !Sub", unescaped)
		}
	}
}
