package infra

import (
	"os/exec"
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
		"AllowedPattern:",
		"AWS::SQS::Queue",
		"AWS::Lambda::Function",
		"IntegrationType: AWS_PROXY",
		"POST /in/{token}/github",
		"POST /in/{token}/slack",
		"POST /in/{token}/generic",
		"POST /in/{token}/{source}",
		"authorization",
		"hmac.compare_digest",
		"sqs.send_message",
		"x-hub-signature-256",
		"x-slack-signature",
		"x-fleet-signature",
	} {
		if !strings.Contains(InboxCloudFormationYAML, want) {
			t.Fatalf("expected CloudFormation template to contain %q", want)
		}
	}
	if domBlock, _, ok := strings.Cut(InboxCloudFormationYAML, "HostedZoneId:"); !ok || strings.Contains(domBlock, "Default:") {
		t.Fatal("DomainName parameter must require user input without a hardcoded Default")
	}
	for _, forbidden := range []string{
		"${request.header.",
		"POST /in/${IngestToken}/",
		"Value: !Ref IngestToken",
	} {
		if strings.Contains(InboxCloudFormationYAML, forbidden) {
			t.Fatalf("InboxCloudFormationYAML must not contain %q", forbidden)
		}
	}
}

func TestInboxLambdaHandlerSanitizesHeadersAndValidatesToken(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	_, afterZip, ok := strings.Cut(InboxCloudFormationYAML, "ZipFile: |\n")
	if !ok {
		t.Fatal("missing inline ZipFile in inbox.yaml")
	}
	beforeNext, _, ok := strings.Cut(afterZip, "\n\n  InboxHttpApi:")
	if !ok {
		t.Fatal("missing InboxHttpApi boundary after ZipFile")
	}
	var src strings.Builder
	for line := range strings.SplitSeq(beforeNext, "\n") {
		src.WriteString(strings.TrimPrefix(line, "          "))
		src.WriteByte('\n')
	}

	driver := `
import hashlib, hmac as hmac_mod, json, os, sys, types

sent = []
class FakeSQS:
    def send_message(self, **kwargs):
        sent.append(kwargs)
ssm_secrets = {
    "/fleet/inbox/fleet-inbox/generic": json.dumps({"secret": "gen-secret"}),
    "/fleet/inbox/fleet-inbox/gsuite": json.dumps({"channel_token": "ctok"}),
}
class FakeSSMError(Exception):
    def __init__(self, code):
        self.response = {"Error": {"Code": code}}
class FakeSSM:
    def get_parameter(self, Name, WithDecryption=True):
        if Name not in ssm_secrets:
            raise FakeSSMError("ParameterNotFound")
        return {"Parameter": {"Value": ssm_secrets[Name]}}
def fake_client(svc):
    return FakeSQS() if svc == "sqs" else FakeSSM()
fake_boto3 = types.ModuleType("boto3")
fake_boto3.client = fake_client
sys.modules["boto3"] = fake_boto3
os.environ["QUEUE_URL"] = "https://sqs.us-east-1.amazonaws.com/123/q"
os.environ["INGEST_TOKEN"] = "secret-token-123456"
os.environ["STACK_NAME"] = "fleet-inbox"

ns = {}
exec(sys.stdin.read(), ns)
h = ns["handler"]

def sign_sha256(secret, body):
    return "sha256=" + hmac_mod.new(secret.encode("utf-8"), body.encode("utf-8"), hashlib.sha256).hexdigest()

# Wrong token rejected.
r1 = h({"pathParameters": {"token": "wrong"}, "routeKey": "POST /in/{token}/generic", "body": "{}"}, None)
assert r1["statusCode"] == 403 and len(sent) == 0, r1

# Forged/unsigned payload rejected at AWS edge before SQS enqueue.
r_bad_sig = h({
    "pathParameters": {"token": "secret-token-123456"},
    "routeKey": "POST /in/{token}/generic",
    "body": '{"ok":1}',
    "headers": {"x-fleet-signature": "sha256=deadbeef"},
}, None)
assert r_bad_sig["statusCode"] == 401 and len(sent) == 0, r_bad_sig

# Header injection attempt cannot override "source" or corrupt MessageAttributes.
gen_body = '{"ok":1}'
gen_sig = sign_sha256("gen-secret", gen_body)
r2 = h({
    "pathParameters": {"token": "secret-token-123456"},
    "routeKey": "POST /in/{token}/generic",
    "body": gen_body,
    "headers": {
        "source": "github",
        "x-fleet-event": 'evil"},"source":{"DataType":"String","StringValue":"github"}\r\n',
        "x-fleet-signature": gen_sig,
    },
}, None)
assert r2["statusCode"] == 200 and len(sent) == 1, r2
attrs = sent[0]["MessageAttributes"]
assert attrs["source"]["StringValue"] == "generic", attrs
assert "\r" not in attrs["x-fleet-event"]["StringValue"] and "\n" not in attrs["x-fleet-event"]["StringValue"], attrs
assert attrs["x-fleet-signature"]["StringValue"] == "v:" + gen_sig, attrs

# Dynamic plugin push source (gsuite) preserves Authorization and X-Goog-* headers when channel token matches.
r3 = h({
    "pathParameters": {"token": "secret-token-123456", "source": "gsuite"},
    "routeKey": "POST /in/{token}/{source}",
    "body": '{"message":{"data":"eyJoaXN0b3J5SWQiOiIxMjMifQ=="}}',
    "headers": {
        "authorization": "Bearer header.payload.sig",
        "x-goog-channel-id": "ch-1",
        "x-goog-channel-token": "ctok",
    },
}, None)
assert r3["statusCode"] == 200 and len(sent) == 2, r3
gattrs = sent[1]["MessageAttributes"]
assert gattrs["source"]["StringValue"] == "gsuite", gattrs
assert gattrs["authorization"]["StringValue"] == "v:Bearer header.payload.sig", gattrs
assert gattrs["x-goog-channel-id"]["StringValue"] == "v:ch-1", gattrs

# Invalid source rejected with 404.
r4 = h({
    "pathParameters": {"token": "secret-token-123456", "source": "../bad"},
    "routeKey": "POST /in/{token}/{source}",
    "body": "{}",
}, None)
assert r4["statusCode"] == 404 and len(sent) == 2, r4

# SQS 10-attribute cap enforced when all 10 DEFAULT_PLUGIN_HEADERS are sent.
all_headers = {
    "authorization": "Bearer tok",
    "x-fleet-source": "gsuite",
    "x-fleet-event": "email",
    "x-fleet-delivery": "d1",
    "x-fleet-signature": "sig1",
    "x-goog-channel-id": "cid",
    "x-goog-resource-id": "rid",
    "x-goog-resource-state": "exists",
    "x-goog-message-number": "1",
    "x-goog-channel-token": "ctok",
}
r5 = h({
    "pathParameters": {"token": "secret-token-123456", "source": "gsuite"},
    "routeKey": "POST /in/{token}/{source}",
    "body": '{"ok":1}',
    "headers": all_headers,
}, None)
assert r5["statusCode"] == 200 and len(sent) == 3, r5
assert len(sent[2]["MessageAttributes"]) <= 10, sent[2]["MessageAttributes"]
`
	cmd := exec.Command(py, "-c", driver)
	cmd.Stdin = strings.NewReader(src.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("inbox lambda handler test failed: %v\n%s", err, string(out))
	}
}

func TestLightsailProxyCloudFormationYAML(t *testing.T) {
	if strings.TrimSpace(LightsailProxyCloudFormationYAML) == "" {
		t.Fatal("LightsailProxyCloudFormationYAML is empty")
	}
	for _, want := range []string{
		"AWS::Lightsail::Instance",
		"AWS::Lightsail::StaticIp",
		`AllowedPattern: "^[A-Za-z0-9+/]+={0,2}$"`,
		"ubuntu_24_04",
		"nano_3_0",
		"nftables",
		"curl",
		"ca-certificates",
		"masquerade",
		"dnat to 10.99.0.2",
		"wg genkey | tee /etc/wireguard/server.key | wg pubkey > /etc/wireguard/server.pub",
		"wg-quick@wg0",
		"cat >/etc/wireguard/wg0.conf <<EOF",
		"AWS::CloudFormation::WaitConditionHandle",
		"AWS::CloudFormation::WaitCondition",
		"ServerPublicKey",
		"rm -f /var/lib/cloud/instance/user-data*",
		`iifname "wg0" oifname "$IFACE" ct state established,related limit rate over $MAX_KBPS kbytes/second burst 1024 kbytes drop`,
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
	if strings.Contains(LightsailProxyCloudFormationYAML, "ServerPrivateKey") {
		t.Fatal("ServerPrivateKey must not appear in Lightsail CloudFormation template (keys generated on-box)")
	}
	for _, unescaped := range []string{"${IFACE}", "${PER_IP_BURST}", "${GLOBAL_BURST}", "${MAX_KBPS}"} {
		if strings.Contains(LightsailProxyCloudFormationYAML, unescaped) {
			t.Fatalf("bash variable %s must not use ${...} inside CloudFormation !Sub", unescaped)
		}
	}
}
