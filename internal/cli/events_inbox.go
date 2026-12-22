package cli

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/infra"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
)

const (
	defaultInboxStack     = "fleet-inbox"
	defaultInboxQueueName = "fleet-inbox-events"
)

func resolveAWSRegion(explicit, profile string) string {
	if r := strings.TrimSpace(explicit); r != "" {
		return r
	}
	if r := cmp.Or(strings.TrimSpace(os.Getenv("AWS_REGION")), strings.TrimSpace(os.Getenv("AWS_DEFAULT_REGION"))); r != "" {
		return r
	}
	args := appendAWSProfile([]string{"configure", "get", "region"}, profile)
	if out, err := exec.Command("aws", args...).Output(); err == nil {
		if r := strings.TrimSpace(string(out)); r != "" {
			return r
		}
	}
	return ""
}

func resolveInboxDeployTarget(domainFlag, regionFlag, profile string, cio *IO) (string, string, error) {
	dom := strings.TrimSpace(domainFlag)
	if dom == "" && (cio.AskLine != nil || cio.isInteractive()) {
		ans, err := cio.askLine("Public webhook hostname (e.g. inbox.fleet.example.com): ")
		if err != nil {
			return "", "", err
		}
		dom = strings.TrimSpace(ans)
	}
	if dom == "" {
		return "", "", fmt.Errorf("--domain is required (e.g. --domain inbox.fleet.example.com)")
	}
	reg := resolveAWSRegion(regionFlag, profile)
	if reg == "" && (cio.AskLine != nil || cio.isInteractive()) {
		ans, err := cio.askLine("AWS region (e.g. us-east-1): ")
		if err != nil {
			return "", "", err
		}
		reg = strings.TrimSpace(ans)
	}
	if reg == "" {
		return "", "", fmt.Errorf("--region is required (or configure AWS_REGION / aws configure set region)")
	}
	return dom, reg, nil
}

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
	region := fs.String("region", "", "AWS region (defaults to AWS_REGION or AWS CLI config)")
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
		reg := resolveAWSRegion(*region, *profile)
		if reg == "" {
			return fmt.Errorf("--region is required when resolving QueueArn from CloudFormation stack")
		}
		outputs, oErr := fetchStackOutputs(*stackName, reg, *profile)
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
	region := fs.String("region", "", "AWS region (defaults to AWS_REGION or AWS CLI config)")
	domain := fs.String("domain", "", "public webhook hostname (e.g. inbox.fleet.example.com)")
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

	dom, reg, err := resolveInboxDeployTarget(*domain, *region, *profile, cio)
	if err != nil {
		return err
	}

	zid := strings.TrimSpace(*zoneID)
	if zid == "" {
		found, zErr := discoverRoute53Zone(dom, *profile)
		if zErr != nil {
			return fmt.Errorf("discover Route 53 hosted zone for %s (pass --zone-id to specify): %w", dom, zErr)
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

	tmpPath, cleanupTmpl, err := writeTempFile0600("fleet-inbox-*.yaml", infra.InboxCloudFormationYAML)
	if err != nil {
		return err
	}
	defer cleanupTmpl()

	paramsPath, cleanupParams, err := writeCFNParamsTempFile("fleet-inbox-params-*.json", []cfnParam{
		{ParameterKey: "DomainName", ParameterValue: dom},
		{ParameterKey: "HostedZoneId", ParameterValue: zid},
		{ParameterKey: "IngestToken", ParameterValue: ingestToken},
		{ParameterKey: "QueueName", ParameterValue: *queueName},
	})
	if err != nil {
		return err
	}
	defer cleanupParams()

	cmdArgs := appendAWSProfile([]string{
		"cloudformation", "deploy",
		"--region", reg,
		"--stack-name", *stackName,
		"--template-file", tmpPath,
		"--capabilities", "CAPABILITY_IAM",
		"--no-fail-on-empty-changeset",
		"--parameter-overrides", "file://" + paramsPath,
	}, *profile)

	cio.printf("Deploying CloudFormation stack %s in %s (%s)...\n", *stackName, reg, dom)
	cmd := exec.Command("aws", cmdArgs...)
	cmd.Stdout = cio.Stdout
	cmd.Stderr = cio.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("aws cloudformation deploy failed: %w", err)
	}

	outputs, err := fetchStackOutputs(*stackName, reg, *profile)
	if err != nil {
		return err
	}
	printInboxDeploySuccess(cio, *stackName, dom, reg, ingestToken, outputs)
	return nil
}

func printInboxDeploySuccess(cio *IO, stackName, dom, reg, ingestToken string, outputs map[string]string) {
	qURL := outputs["QueueUrl"]
	qARN := outputs["QueueArn"]
	base := "https://" + strings.TrimSuffix(dom, ".") + "/in/" + ingestToken

	cio.printf("\nDeployed %s successfully.\n", stackName)
	cio.printf("  Queue URL: %s\n", qURL)
	cio.printf("  Queue ARN: %s\n", qARN)
	cio.printf("\nWebhook URLs (keep the secret token path private):\n")
	cio.printf("  GitHub:  %s/github (forwarded to plugin push_sources such as big-boi)\n", base)
	cio.printf("  Slack:   %s/slack\n", base)
	cio.printf("  Generic: %s/generic\n", base)
	cio.printf("  Plugins: %s/<source> (e.g. %s/gsuite for manifest push_sources)\n", base, base)
	cio.printf("\nNext steps:\n")
	cio.printf("  1. Create a least-privilege IAM reader user with policy from:\n")
	cio.printf("     fleet events inbox-policy --queue-arn %s\n", qARN)
	cio.printf("  2. Save the IAM Access Key, Secret Key, and webhook secrets into 1Password (e.g. Fleet-Agent vault).\n")
	cio.printf("  3. Wire the lighthouse assistant:\n")
	cio.printf("     fleet events inbox-configure --queue-url %s --region %s --enable \\\n", qURL, reg)
	cio.printf("       --aws-access-key-op-ref 'op://Fleet-Agent/AWS-Inbox/access_key' \\\n")
	cio.printf("       --aws-secret-key-op-ref 'op://Fleet-Agent/AWS-Inbox/secret_key'\n")
}

func cmdEventsInboxConfigure(args []string, cio *IO) error {
	fs := flag.NewFlagSet("events inbox-configure", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "assistant API base URL")
	queueURL := fs.String("queue-url", "", "SQS queue URL")
	region := fs.String("region", "", "AWS region (inferred from --queue-url or AWS config if omitted)")
	akRef := fs.String("aws-access-key-op-ref", "", "1Password op:// ref for AWS access key ID")
	skRef := fs.String("aws-secret-key-op-ref", "", "1Password op:// ref for AWS secret access key")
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
	} else if strings.TrimSpace(in.AWSRegion) == "" {
		in.AWSRegion = cmp.Or(assistant.ParseSQSRegion(in.SQSQueueURL), resolveAWSRegion("", ""))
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

func cmdEventsInboxSyncSecrets(args []string, cio *IO) error {
	fs := flag.NewFlagSet("events inbox-sync-secrets", flag.ContinueOnError)
	stackName := fs.String("stack", defaultInboxStack, "CloudFormation stack name")
	region := fs.String("region", "", "AWS region (defaults to AWS_REGION or AWS CLI config)")
	profile := fs.String("profile", "", "optional AWS CLI profile")
	apiFlag := fs.String("api", "", "assistant API base URL (used when --source is omitted)")
	opTokenPath := fs.String("op-token-path", "", "optional path to 1Password service account token")
	var rawSources stringListFlag
	fs.Var(&rawSources, "source", "explicit source secret mapping NAME=op://vault/item/field (repeatable)")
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

	reg := resolveAWSRegion(*region, *profile)
	if reg == "" {
		return fmt.Errorf("--region is required (or configure AWS_REGION / aws configure set region)")
	}
	stack := cmp.Or(strings.TrimSpace(*stackName), defaultInboxStack)
	mappings, err := resolveInboxSecretMappings(rawSources, *apiFlag)
	if err != nil {
		return err
	}
	if len(mappings) == 0 {
		cio.printf("No inbox webhook secrets configured with op:// references.\n")
		return nil
	}

	reader := assistant.NewOPReader(strings.TrimSpace(*opTokenPath))
	synced, err := syncInboxSecretsToSSM(context.Background(), stack, reg, *profile, mappings, reader)
	if err != nil {
		return err
	}
	for _, paramName := range synced {
		cio.info("synced " + paramName)
	}
	return nil
}

type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }
func (f *stringListFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

var inboxSourceNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func resolveInboxSecretMappings(rawSources []string, apiFlag string) (map[string]string, error) {
	out := make(map[string]string)
	if len(rawSources) > 0 {
		for _, entry := range rawSources {
			name, ref, ok := strings.Cut(entry, "=")
			name = strings.ToLower(strings.TrimSpace(name))
			ref = strings.TrimSpace(ref)
			if !ok || !inboxSourceNameRe.MatchString(name) || !strings.HasPrefix(ref, "op://") {
				return nil, fmt.Errorf("invalid --source %q (expected NAME=op://vault/item/field)", entry)
			}
			out[name] = ref
		}
		return out, nil
	}

	api, err := client.ResolveAPI(apiFlag)
	if err != nil {
		return nil, err
	}
	var curResp struct {
		Config assistant.Config `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/config", nil, 15*time.Second, nil, &curResp); err != nil {
		return nil, err
	}
	cfg := assistant.NormalizeConfig(curResp.Config)
	for name, src := range cfg.Events.Inbox.Sources {
		cleanName := strings.ToLower(strings.TrimSpace(name))
		ref := strings.TrimSpace(src.WebhookSecretOPRef)
		if ref == "" || !strings.HasPrefix(ref, "op://") {
			continue
		}
		if !inboxSourceNameRe.MatchString(cleanName) {
			return nil, fmt.Errorf("invalid inbox source name %q", name)
		}
		out[cleanName] = ref
	}
	return out, nil
}

func syncInboxSecretsToSSM(
	ctx context.Context,
	stack, region, profile string,
	mappings map[string]string,
	opRead assistant.OPReaderFunc,
) ([]string, error) {
	names := make([]string, 0, len(mappings))
	for name := range mappings {
		names = append(names, name)
	}
	slices.Sort(names)

	synced := make([]string, 0, len(names))
	for _, name := range names {
		ref := mappings[name]
		secretVal, err := opRead(ctx, ref)
		if err != nil {
			return synced, fmt.Errorf("read secret for source %q (%s): %w", name, ref, err)
		}
		paramName := fmt.Sprintf("/fleet/inbox/%s/%s", stack, name)
		payload, err := json.Marshal(map[string]any{
			"Name":      paramName,
			"Value":     secretVal,
			"Type":      "SecureString",
			"Overwrite": true,
		})
		if err != nil {
			return synced, err
		}
		tmpPath, cleanup, err := writeTempFile0600("fleet-inbox-ssm-*.json", string(payload))
		if err != nil {
			return synced, err
		}
		cmdArgs := appendAWSProfile([]string{
			"ssm", "put-parameter",
			"--region", region,
			"--cli-input-json", "file://" + tmpPath,
		}, profile)
		out, runErr := exec.CommandContext(ctx, "aws", cmdArgs...).CombinedOutput()
		cleanup()
		if runErr != nil {
			return synced, fmt.Errorf("aws ssm put-parameter %s failed: %w: %s", paramName, runErr, strings.TrimSpace(string(out)))
		}
		synced = append(synced, paramName)
	}
	return synced, nil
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
	cio.printf("region:    %s\n", cmp.Or(st.AWSRegion, "(not configured)"))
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

type cfnParam struct {
	ParameterKey   string
	ParameterValue string
}

func writeTempFile0600(pattern, content string) (string, func(), error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	p := f.Name()
	cleanup := func() { _ = os.Remove(p) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return p, cleanup, nil
}

func writeCFNParamsTempFile(pattern string, params []cfnParam) (string, func(), error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return "", nil, err
	}
	return writeTempFile0600(pattern, string(raw))
}
