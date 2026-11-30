package cli

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/infra"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
)

const (
	defaultInboxRegion    = "us-east-2"
	defaultInboxDomain    = "inbox.fleet.datbdo.com"
	defaultInboxStack     = "fleet-inbox"
	defaultInboxQueueName = "fleet-inbox-events"
)

func cmdEventsInboxTemplate(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("events inbox-template", args); err != nil {
		return err
	}
	cio.printf("%s", infra.InboxCloudFormationYAML)
	return nil
}

func cmdEventsInboxPolicy(args []string, cio *IO) error {
	fs := flag.NewFlagSet("events inbox-policy", flag.ContinueOnError)
	queueARN := fs.String("queue-arn", "", "SQS queue ARN (auto-resolved from CloudFormation stack if omitted)")
	stackName := fs.String("stack", defaultInboxStack, "CloudFormation stack name")
	region := fs.String("region", defaultInboxRegion, "AWS region")
	profile := fs.String("profile", "", "optional AWS CLI profile")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}

	arn := strings.TrimSpace(*queueARN)
	if arn == "" {
		outputs, oErr := fetchStackOutputs(*stackName, *region, *profile)
		if oErr != nil {
			return fmt.Errorf("resolve QueueArn from stack %q (pass --queue-arn to override): %w", *stackName, oErr)
		}
		arn = strings.TrimSpace(outputs["QueueArn"])
		if arn == "" {
			return fmt.Errorf("stack %q did not output QueueArn; pass --queue-arn explicitly", *stackName)
		}
	}

	policy := map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{
			{
				"Effect": "Allow",
				"Action": []string{
					"sqs:ReceiveMessage",
					"sqs:DeleteMessage",
					"sqs:GetQueueAttributes",
					"sqs:ChangeMessageVisibility",
				},
				"Resource": arn,
			},
		},
	}
	return writeJSONOut(cio.Stdout, policy)
}

func cmdEventsInboxDeploy(args []string, cio *IO) error {
	fs := flag.NewFlagSet("events inbox-deploy", flag.ContinueOnError)
	region := fs.String("region", defaultInboxRegion, "AWS region")
	domain := fs.String("domain", defaultInboxDomain, "public webhook hostname")
	zoneID := fs.String("zone-id", "", "Route 53 hosted zone ID (auto-discovered from domain if omitted)")
	stackName := fs.String("stack", defaultInboxStack, "CloudFormation stack name")
	queueName := fs.String("queue-name", defaultInboxQueueName, "SQS queue name")
	token := fs.String("token", "", "secret ingest path token (auto-generated if omitted)")
	profile := fs.String("profile", "", "optional AWS CLI profile")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if _, err := exec.LookPath("aws"); err != nil {
		return fmt.Errorf("aws CLI not found: brew install awscli")
	}

	zid := strings.TrimSpace(*zoneID)
	if zid == "" {
		found, zErr := discoverRoute53Zone(*domain, *profile)
		if zErr != nil {
			return fmt.Errorf("discover Route 53 hosted zone for %s (pass --zone-id to specify): %w", *domain, zErr)
		}
		zid = found
	}

	ingestToken := strings.TrimSpace(*token)
	if ingestToken == "" {
		ingestToken, err = randomHexToken(16)
		if err != nil {
			return err
		}
	}
	if len(ingestToken) < 16 {
		return fmt.Errorf("--token must be at least 16 characters")
	}

	tmpFile, err := os.CreateTemp("", "fleet-inbox-*.yaml")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmpFile.WriteString(infra.InboxCloudFormationYAML); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	cmdArgs := appendAWSProfile([]string{
		"cloudformation", "deploy",
		"--region", *region,
		"--stack-name", *stackName,
		"--template-file", tmpPath,
		"--capabilities", "CAPABILITY_IAM",
		"--no-fail-on-empty-changeset",
		"--parameter-overrides",
		"DomainName=" + *domain,
		"HostedZoneId=" + zid,
		"IngestToken=" + ingestToken,
		"QueueName=" + *queueName,
	}, *profile)

	cio.printf("Deploying CloudFormation stack %s in %s (%s)...\n", *stackName, *region, *domain)
	cmd := exec.Command("aws", cmdArgs...)
	cmd.Stdout = cio.Stdout
	cmd.Stderr = cio.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("aws cloudformation deploy failed: %w", err)
	}

	outputs, err := fetchStackOutputs(*stackName, *region, *profile)
	if err != nil {
		return err
	}
	qURL := outputs["QueueUrl"]
	qARN := outputs["QueueArn"]
	base := "https://" + strings.TrimSuffix(*domain, ".") + "/in/" + ingestToken

	cio.printf("\nDeployed %s successfully.\n", *stackName)
	cio.printf("  Queue URL: %s\n", qURL)
	cio.printf("  Queue ARN: %s\n", qARN)
	cio.printf("\nWebhook URLs (keep the secret token path private):\n")
	cio.printf("  GitHub:  %s/github\n", base)
	cio.printf("  Slack:   %s/slack\n", base)
	cio.printf("  Generic: %s/generic\n", base)
	cio.printf("\nNext steps:\n")
	cio.printf("  1. Create a least-privilege IAM reader user with policy from:\n")
	cio.printf("     fleet events inbox-policy --queue-arn %s\n", qARN)
	cio.printf("  2. Save the IAM Access Key, Secret Key, and GitHub/Slack webhook secrets into 1Password (Fleet-Agent vault).\n")
	cio.printf("  3. Wire the lighthouse assistant:\n")
	cio.printf("     fleet events inbox-configure --queue-url %s --region %s --enable \\\n", qURL, *region)
	cio.printf("       --aws-access-key-op-ref 'op://Fleet-Agent/AWS-Inbox/access_key' \\\n")
	cio.printf("       --aws-secret-key-op-ref 'op://Fleet-Agent/AWS-Inbox/secret_key' \\\n")
	cio.printf("       --github-secret-op-ref 'op://Fleet-Agent/GitHub-Webhook/secret'\n")
	return nil
}

func cmdEventsInboxConfigure(args []string, cio *IO) error {
	fs := flag.NewFlagSet("events inbox-configure", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "assistant API base URL")
	queueURL := fs.String("queue-url", "", "SQS queue URL")
	region := fs.String("region", "", "AWS region (default us-east-2)")
	akRef := fs.String("aws-access-key-op-ref", "", "1Password op:// ref for AWS access key ID")
	skRef := fs.String("aws-secret-key-op-ref", "", "1Password op:// ref for AWS secret access key")
	ghRef := fs.String("github-secret-op-ref", "", "1Password op:// ref for GitHub webhook secret")
	slackRef := fs.String("slack-secret-op-ref", "", "1Password op:// ref for Slack signing secret")
	genRef := fs.String("generic-secret-op-ref", "", "1Password op:// ref for generic webhook HMAC secret")
	allowUnsignedGen := fs.Bool("allow-unsigned-generic", false, "allow unsigned generic webhooks")
	enableFlag := fs.Bool("enable", false, "enable SQS event inbox poller")
	disableFlag := fs.Bool("disable", false, "disable SQS event inbox poller")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}

	api, err := client.ResolveAPI(*apiFlag)
	if err != nil {
		return err
	}
	var curResp struct {
		Config assistant.Config `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/config", nil, 15*time.Second, nil, &curResp); err != nil {
		return err
	}

	cfg := assistant.NormalizeConfig(curResp.Config)
	in := cfg.Events.Inbox
	if strings.TrimSpace(*queueURL) != "" {
		in.SQSQueueURL = strings.TrimSpace(*queueURL)
	}
	if strings.TrimSpace(*region) != "" {
		in.AWSRegion = strings.TrimSpace(*region)
	}
	if strings.TrimSpace(*akRef) != "" {
		in.AWSAccessKeyOPRef = strings.TrimSpace(*akRef)
	}
	if strings.TrimSpace(*skRef) != "" {
		in.AWSSecretKeyOPRef = strings.TrimSpace(*skRef)
	}
	if in.Sources == nil {
		in.Sources = make(map[string]assistant.InboxSourceConfig)
	}
	setInboxSourceSecret(in.Sources, "github", *ghRef, false)
	setInboxSourceSecret(in.Sources, "slack", *slackRef, false)
	setInboxSourceSecret(in.Sources, "generic", *genRef, *allowUnsignedGen)
	if *enableFlag {
		in.Enabled = true
	}
	if *disableFlag {
		in.Enabled = false
	}
	cfg.Events.Inbox = in

	// Clear masked secret/list fields so server mergePreservedConfig keeps live values untouched.
	cfg.APIKey = ""
	cfg.MCPServers = nil
	cfg.Credentials = nil
	cfg.ExtraVaults = nil
	cfg.Embeddings.APIKey = ""

	var out struct {
		Config assistant.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/config", cfg, 20*time.Second, nil, &out); err != nil {
		return err
	}
	resIn := out.Config.Events.Inbox
	cio.info(fmt.Sprintf("event inbox updated (enabled=%v region=%s queue=%s sources=%d)", resIn.Enabled, resIn.AWSRegion, resIn.SQSQueueURL, len(resIn.Sources)))
	return nil
}

func cmdEventsInboxStatus(args []string, cio *IO) error {
	fs := flag.NewFlagSet("events inbox-status", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "assistant API base URL")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI(*apiFlag)
	if err != nil {
		return err
	}
	var res struct {
		Inbox assistant.InboxStatus `json:"inbox"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/status", nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res.Inbox)
	}
	st := res.Inbox
	cio.printf("enabled:   %v\n", st.Enabled)
	cio.printf("running:   %v (connected=%v)\n", st.Running, st.Connected)
	cio.printf("region:    %s\n", cmp.Or(st.AWSRegion, defaultInboxRegion))
	cio.printf("queue:     %s\n", cmp.Or(st.QueueURL, "(not configured)"))
	cio.printf("sources:   %s\n", cmp.Or(strings.Join(st.Sources, ", "), "none"))
	cio.printf("pull:      %s\n", cmp.Or(strings.Join(st.PullSources, ", "), "none"))
	cio.printf("counts:    received=%d dropped=%d\n", st.ReceivedCount, st.DroppedCount)
	if st.LastPollAt != "" {
		cio.printf("last_poll: %s\n", st.LastPollAt)
	}
	if st.LastError != "" {
		cio.printf("error:     %s\n", st.LastError)
	}
	return nil
}

func setInboxSourceSecret(sources map[string]assistant.InboxSourceConfig, name, secretRef string, allowUnsigned bool) {
	cleanRef := strings.TrimSpace(secretRef)
	if cleanRef == "" && !allowUnsigned {
		return
	}
	cur := sources[name]
	on := true
	cur.Enabled = &on
	if cleanRef != "" {
		cur.WebhookSecretOPRef = cleanRef
	}
	if allowUnsigned {
		cur.AllowUnsigned = true
	}
	sources[name] = cur
}

func appendAWSProfile(args []string, profile string) []string {
	if p := strings.TrimSpace(profile); p != "" {
		return append(args, "--profile", p)
	}
	return args
}

func fetchStackOutputs(stackName, region, profile string) (map[string]string, error) {
	args := appendAWSProfile([]string{
		"cloudformation", "describe-stacks",
		"--region", region,
		"--stack-name", stackName,
		"--query", "Stacks[0].Outputs",
		"--output", "json",
	}, profile)
	out, err := exec.Command("aws", args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	var items []struct {
		OutputKey   string `json:"OutputKey"`
		OutputValue string `json:"OutputValue"`
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, err
	}
	res := make(map[string]string, len(items))
	for _, it := range items {
		res[it.OutputKey] = it.OutputValue
	}
	return res, nil
}

func discoverRoute53Zone(domain, profile string) (string, error) {
	parts := strings.Split(strings.Trim(domain, "."), ".")
	for i := range parts {
		if len(parts)-i < 2 {
			break
		}
		cand := strings.Join(parts[i:], ".") + "."
		args := appendAWSProfile([]string{
			"route53", "list-hosted-zones-by-name",
			"--dns-name", cand,
			"--max-items", "1",
			"--output", "json",
		}, profile)
		out, err := exec.Command("aws", args...).Output()
		if err != nil {
			continue
		}
		var res struct {
			HostedZones []struct {
				ID   string `json:"Id"`
				Name string `json:"Name"`
			} `json:"HostedZones"`
		}
		if json.Unmarshal(out, &res) == nil && len(res.HostedZones) > 0 && strings.EqualFold(res.HostedZones[0].Name, cand) {
			return strings.TrimPrefix(res.HostedZones[0].ID, "/hostedzone/"), nil
		}
	}
	return "", fmt.Errorf("no matching Route 53 hosted zone found for %s", domain)
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
