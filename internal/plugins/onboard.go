package plugins

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// CmdRunner executes external CLI commands (`op`, `aws`) and returns stdout, stderr, and error.
type CmdRunner func(ctx context.Context, env []string, name string, args ...string) ([]byte, []byte, error)

// OnboardOpts configures 1Password and optional AWS onboarding for a plugin.
type OnboardOpts struct {
	Vault       string
	Item        string
	Profile     string
	SetupAWS    bool
	ForceRotate bool
	Interactive bool
	Overrides   map[string]string
	In          io.Reader
	Out         io.Writer
	Runner      CmdRunner
}

// OnboardSummary describes what 1Password fields were created, preserved, generated, or fetched from AWS.
type OnboardSummary struct {
	Vault           string   `json:"vault"`
	Item            string   `json:"item"`
	Profile         string   `json:"profile,omitempty"`
	Created         bool     `json:"created"`
	WrittenFields   []string `json:"written_fields,omitempty"`
	PreservedFields []string `json:"preserved_fields,omitempty"`
	GeneratedFields []string `json:"generated_fields,omitempty"`
	AWSFields       []string `json:"aws_fields,omitempty"`
}

// MissingRequiredFieldsError reports required 1Password fields that still need user values.
type MissingRequiredFieldsError struct {
	Fields []SecretFieldSpec
}

func (e *MissingRequiredFieldsError) Error() string {
	if e == nil || len(e.Fields) == 0 {
		return "missing required 1Password fields"
	}
	f := e.Fields[0]
	return fmt.Sprintf("missing required 1Password field %q (%s); re-run with --set %s=... or --setup-aws", f.Field, f.Env, f.Field)
}

func defaultCmdRunner(ctx context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func resolveOPServiceAccountToken(stateDir string) string {
	if tok := strings.TrimSpace(os.Getenv("OP_SERVICE_ACCOUNT_TOKEN")); tok != "" {
		return tok
	}
	tokPath := paths.OPServiceAccountTokenPath(cmp.Or(strings.TrimSpace(stateDir), paths.StateDir()))
	raw, err := os.ReadFile(tokPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func buildOPEnv(stateDir string) []string {
	tok := resolveOPServiceAccountToken(stateDir)
	if tok == "" || strings.TrimSpace(os.Getenv("OP_SERVICE_ACCOUNT_TOKEN")) != "" {
		return nil
	}
	return append(os.Environ(), "OP_SERVICE_ACCOUNT_TOKEN="+tok)
}

func runOPCommand(ctx context.Context, runner CmdRunner, opEnv []string, args ...string) ([]byte, error) {
	out, errOut, err := runner(ctx, opEnv, "op", args...)
	if err != nil {
		msg := strings.TrimSpace(string(errOut))
		if msg == "" {
			return out, err
		}
		return out, fmt.Errorf("%w (%s)", err, msg)
	}
	return out, nil
}

func checkOPAuthAndVault(ctx context.Context, runner CmdRunner, opEnv []string, vault string) error {
	if _, err := runOPCommand(ctx, runner, opEnv, "whoami"); err != nil {
		return fmt.Errorf("1Password CLI auth check failed (`op whoami`): %w", err)
	}
	if _, err := runOPCommand(ctx, runner, opEnv, "vault", "get", vault); err != nil {
		return fmt.Errorf("1Password vault %q not accessible: %w", vault, err)
	}
	return nil
}

type opItemFieldJSON struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Value   string `json:"value"`
	Section *struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	} `json:"section"`
}

type opItemJSON struct {
	ID     string            `json:"id"`
	Fields []opItemFieldJSON `json:"fields"`
}

func parseOPItemFields(raw []byte) (map[string]string, error) {
	var doc opItemJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse 1Password item JSON: %w", err)
	}
	values := make(map[string]string, len(doc.Fields))
	// Top-level fields take precedence over sectioned fields with the same bare label.
	for _, f := range doc.Fields {
		if f.Section != nil && strings.TrimSpace(f.Section.Label) != "" {
			continue
		}
		val := strings.TrimRight(f.Value, "\r\n")
		if val == "" || f.Label == "" {
			continue
		}
		values[f.Label] = val
	}
	for _, f := range doc.Fields {
		if f.Section == nil {
			continue
		}
		secLabel := strings.TrimSpace(f.Section.Label)
		if secLabel == "" {
			continue
		}
		val := strings.TrimRight(f.Value, "\r\n")
		if val == "" || f.Label == "" {
			continue
		}
		values[secLabel+"/"+f.Label] = val
		if values[f.Label] == "" {
			values[f.Label] = val
		}
	}
	for _, f := range doc.Fields {
		val := strings.TrimRight(f.Value, "\r\n")
		if val == "" || f.ID == "" {
			continue
		}
		if values[f.ID] == "" {
			values[f.ID] = val
		}
	}
	return values, nil
}

func fetchOPItemFields(
	ctx context.Context,
	runner CmdRunner,
	opEnv []string,
	vault, item string,
) (map[string]string, error) {
	out, err := runOPCommand(ctx, runner, opEnv, "item", "get", item, "--vault", vault, "--format", "json", "--reveal")
	if err != nil {
		return nil, err
	}
	return parseOPItemFields(out)
}

func readExistingOPFields(
	ctx context.Context,
	runner CmdRunner,
	opEnv []string,
	vault, item string,
	fields []SecretFieldSpec,
) (itemExists bool, existing map[string]string, fetchErr error) {
	allFields, err := fetchOPItemFields(ctx, runner, opEnv, vault, item)
	if err != nil {
		return false, map[string]string{}, err
	}
	existing = make(map[string]string, len(fields))
	for _, f := range fields {
		if val := allFields[f.Field]; val != "" {
			existing[f.Field] = val
		}
	}
	return true, existing, nil
}

func fetchCFNOutputs(ctx context.Context, runner CmdRunner, cfg AWSConfig) (map[string]string, error) {
	outMap := make(map[string]string)
	if cfg.StackName == "" {
		return outMap, nil
	}
	out, errOut, err := runner(ctx, nil, "aws", "cloudformation", "describe-stacks",
		"--stack-name", cfg.StackName, "--region", cfg.Region, "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("aws cloudformation describe-stacks %s: %w (%s)", cfg.StackName, err, strings.TrimSpace(string(errOut)))
	}
	var parsed struct {
		Stacks []struct {
			Outputs []struct {
				Key   string `json:"OutputKey"`
				Value string `json:"OutputValue"`
			} `json:"Outputs"`
		} `json:"Stacks"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, fmt.Errorf("parse CloudFormation outputs: %w", err)
	}
	if len(parsed.Stacks) > 0 {
		for _, o := range parsed.Stacks[0].Outputs {
			outMap[o.Key] = o.Value
		}
	}
	return outMap, nil
}

func provisionIAMAccessKey(ctx context.Context, runner CmdRunner, userName, policyARN, region string) (keyID, secretKey string, err error) {
	if _, _, gErr := runner(ctx, nil, "aws", "iam", "get-user", "--user-name", userName); gErr != nil {
		if _, errOut, cErr := runner(ctx, nil, "aws", "iam", "create-user", "--user-name", userName); cErr != nil {
			return "", "", fmt.Errorf("aws iam create-user %s: %w (%s)", userName, cErr, strings.TrimSpace(string(errOut)))
		}
	}
	if policyARN != "" {
		if _, errOut, aErr := runner(ctx, nil, "aws", "iam", "attach-user-policy", "--user-name", userName, "--policy-arn", policyARN); aErr != nil {
			return "", "", fmt.Errorf("aws iam attach-user-policy %s: %w (%s)", userName, aErr, strings.TrimSpace(string(errOut)))
		}
	}
	args := []string{"iam", "create-access-key", "--user-name", userName, "--output", "json"}
	if region != "" {
		args = append(args, "--region", region)
	}
	out, errOut, err := runner(ctx, nil, "aws", args...)
	if err != nil {
		return "", "", fmt.Errorf("aws iam create-access-key %s: %w (%s)", userName, err, strings.TrimSpace(string(errOut)))
	}
	var resp struct {
		AccessKey struct {
			AccessKeyID     string `json:"AccessKeyId"`
			SecretAccessKey string `json:"SecretAccessKey"`
		} `json:"AccessKey"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", "", fmt.Errorf("parse IAM access key JSON: %w", err)
	}
	if resp.AccessKey.AccessKeyID == "" || resp.AccessKey.SecretAccessKey == "" {
		return "", "", errors.New("IAM create-access-key returned empty credentials")
	}
	return resp.AccessKey.AccessKeyID, resp.AccessKey.SecretAccessKey, nil
}

func populateAWSFields(
	ctx context.Context,
	runner CmdRunner,
	cfg AWSConfig,
	fields []SecretFieldSpec,
	values map[string]string,
	forceRotate bool,
) ([]string, error) {
	cfnOutputs, err := fetchCFNOutputs(ctx, runner, cfg)
	if err != nil {
		return nil, err
	}
	var resolved []string
	needIAM := false
	for _, f := range fields {
		if !forceRotate && values[f.Field] != "" {
			continue
		}
		switch {
		case strings.HasPrefix(f.Provider, "aws_cfn:"):
			key := strings.TrimPrefix(f.Provider, "aws_cfn:")
			if v := strings.TrimSpace(cfnOutputs[key]); v != "" {
				values[f.Field] = v
				resolved = append(resolved, f.Field)
			}
		case strings.HasPrefix(f.Provider, "aws_ssm:"):
			param := strings.TrimPrefix(f.Provider, "aws_ssm:")
			out, _, sErr := runner(ctx, nil, "aws", "ssm", "get-parameter",
				"--name", param, "--with-decryption", "--region", cfg.Region,
				"--query", "Parameter.Value", "--output", "text")
			if sErr == nil {
				if v := strings.TrimSpace(string(out)); v != "" && v != "None" && v != "UNCONFIGURED" {
					values[f.Field] = v
					resolved = append(resolved, f.Field)
				}
			}
		case f.Provider == "aws_iam":
			needIAM = true
		}
	}
	if needIAM && cfg.IAMUser != "" {
		policyARN := cfnOutputs[cmp.Or(cfg.PolicyARNOutput, "LighthousePublisherPolicyArn")]
		keyID, secretKey, kErr := provisionIAMAccessKey(ctx, runner, cfg.IAMUser, policyARN, cfg.Region)
		if kErr != nil {
			return nil, kErr
		}
		for _, f := range fields {
			if f.Provider != "aws_iam" {
				continue
			}
			if strings.Contains(strings.ToUpper(f.Env), "SECRET") {
				values[f.Field] = secretKey
			} else {
				values[f.Field] = keyID
			}
			resolved = append(resolved, f.Field)
		}
	}
	return resolved, nil
}

func randomHex32() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func applyOverridesAndGenerate(
	fields []SecretFieldSpec,
	overrides map[string]string,
	values map[string]string,
	summary *OnboardSummary,
) error {
	for _, f := range fields {
		if v, ok := overrides[f.Field]; ok && strings.TrimSpace(v) != "" {
			values[f.Field] = strings.TrimSpace(v)
		} else if v, ok := overrides[f.Env]; ok && strings.TrimSpace(v) != "" {
			values[f.Field] = strings.TrimSpace(v)
		}
		if values[f.Field] == "" && f.Generate == "hex32" {
			gen, err := randomHex32()
			if err != nil {
				return err
			}
			values[f.Field] = gen
			summary.GeneratedFields = append(summary.GeneratedFields, f.Field)
		}
	}
	return nil
}

// PromptMissingFields prompts the user on in/out for each required secret field and returns field->value.
func PromptMissingFields(fields []SecretFieldSpec, in io.Reader, out io.Writer) (map[string]string, error) {
	if in == nil {
		return nil, nil
	}
	values := make(map[string]string, len(fields))
	if err := promptMissingRequiredFields(fields, values, in, out); err != nil {
		return nil, err
	}
	return values, nil
}

func promptMissingRequiredFields(
	fields []SecretFieldSpec,
	values map[string]string,
	in io.Reader,
	out io.Writer,
) error {
	scanner := bufio.NewScanner(in)
	for _, f := range fields {
		if !f.Required || values[f.Field] != "" {
			continue
		}
		desc := cmp.Or(f.Description, f.Env)
		if out != nil {
			_, _ = fmt.Fprintf(out, "Enter value for %s (%s): ", f.Field, desc)
		}
		if scanner.Scan() {
			if txt := strings.TrimSpace(scanner.Text()); txt != "" {
				values[f.Field] = txt
			}
		}
	}
	return scanner.Err()
}

func saveOPItem(
	ctx context.Context,
	runner CmdRunner,
	opEnv []string,
	vault, item string,
	exists bool,
	fields []SecretFieldSpec,
	values, existing map[string]string,
) ([]string, error) {
	var args []string
	if exists {
		args = []string{"item", "edit", item, "--vault", vault}
	} else {
		args = []string{"item", "create", "--category=API Credential", "--vault", vault, "--title", item}
	}
	var written []string
	for _, f := range fields {
		val := strings.TrimSpace(values[f.Field])
		if val == "" {
			continue
		}
		if exists && val == strings.TrimSpace(existing[f.Field]) {
			continue
		}
		kind := "password"
		if f.Concealed != nil && !*f.Concealed {
			kind = "text"
		}
		args = append(args, fmt.Sprintf("%s[%s]=%s", f.Field, kind, val))
		written = append(written, f.Field)
	}
	if len(written) == 0 {
		return nil, nil
	}
	if _, err := runOPCommand(ctx, runner, opEnv, args...); err != nil {
		return nil, fmt.Errorf("save 1Password item %s/%s: %w", vault, item, err)
	}
	return written, nil
}

func buildEffectiveSecretFields(
	fields []SecretFieldSpec,
	profile string,
	rawOverrides map[string]string,
) (effectiveFields []SecretFieldSpec, origByEffective map[string]SecretFieldSpec, effectiveOverrides map[string]string) {
	effectiveFields = make([]SecretFieldSpec, len(fields))
	origByEffective = make(map[string]SecretFieldSpec, len(fields))
	effectiveOverrides = make(map[string]string, len(rawOverrides))
	maps.Copy(effectiveOverrides, rawOverrides)
	for i, f := range fields {
		eff := f
		if profile != "" {
			eff.Field = profile + "__" + f.Field
			if _, hasPrefixed := effectiveOverrides[eff.Field]; !hasPrefixed {
				if v, ok := rawOverrides[f.Field]; ok && strings.TrimSpace(v) != "" {
					effectiveOverrides[eff.Field] = v
				} else if v, ok := rawOverrides[f.Env]; ok && strings.TrimSpace(v) != "" {
					effectiveOverrides[eff.Field] = v
				}
			}
		}
		effectiveFields[i] = eff
		origByEffective[eff.Field] = f
	}
	return effectiveFields, origByEffective, effectiveOverrides
}

func missingRequiredSecretFields(fields []SecretFieldSpec, origByEffective map[string]SecretFieldSpec, values map[string]string) []SecretFieldSpec {
	var missing []SecretFieldSpec
	for _, f := range fields {
		if f.Required && strings.TrimSpace(values[f.Field]) == "" {
			if orig, ok := origByEffective[f.Field]; ok {
				missing = append(missing, orig)
			} else {
				missing = append(missing, f)
			}
		}
	}
	return missing
}

// OnboardSecrets populates op://<vault>/<item>/<field> entries for a plugin using existing values,
// optional AWS CloudFormation/SSM/IAM provisioning, overrides, hex32 generation, and prompts.
func OnboardSecrets(ctx context.Context, stateDir string, inst InstalledPlugin, opts OnboardOpts) (OnboardSummary, error) {
	sec := inst.Manifest.Secrets
	if sec == nil {
		return OnboardSummary{}, fmt.Errorf("plugin %q does not declare a secrets schema", inst.Manifest.Name)
	}
	profile := strings.ToLower(strings.TrimSpace(opts.Profile))
	if profile != "" && !profileNamePattern.MatchString(profile) {
		return OnboardSummary{}, fmt.Errorf("invalid secrets profile %q (expected lowercase alphanumeric, _, or -)", opts.Profile)
	}
	runner := opts.Runner
	if runner == nil {
		runner = defaultCmdRunner
	}
	vault := cmp.Or(strings.TrimSpace(opts.Vault), sec.Vault, defaultSecretsVault)
	item := cmp.Or(strings.TrimSpace(opts.Item), sec.Item, "plugin-"+inst.Manifest.Name)
	opEnv := buildOPEnv(stateDir)

	effectiveFields, origByEffective, effectiveOverrides := buildEffectiveSecretFields(sec.Fields, profile, opts.Overrides)
	exists, existing, getErr := readExistingOPFields(ctx, runner, opEnv, vault, item, effectiveFields)
	if getErr != nil {
		// Verify auth and vault only when item lookup fails so existing items resolve in one op call.
		if err := checkOPAuthAndVault(ctx, runner, opEnv, vault); err != nil {
			return OnboardSummary{}, err
		}
	}
	summary := OnboardSummary{Vault: vault, Item: item, Profile: profile, Created: !exists}
	values := make(map[string]string, len(effectiveFields))
	for k, v := range existing {
		values[k] = v
		if !opts.ForceRotate {
			summary.PreservedFields = append(summary.PreservedFields, k)
		}
	}
	if opts.SetupAWS && inst.Manifest.AWS != nil {
		awsResolved, aErr := populateAWSFields(ctx, runner, *inst.Manifest.AWS, effectiveFields, values, opts.ForceRotate)
		if aErr != nil {
			return OnboardSummary{}, aErr
		}
		summary.AWSFields = awsResolved
	}
	if err := applyOverridesAndGenerate(effectiveFields, effectiveOverrides, values, &summary); err != nil {
		return OnboardSummary{}, err
	}
	if opts.Interactive && opts.In != nil {
		if err := promptMissingRequiredFields(effectiveFields, values, opts.In, opts.Out); err != nil {
			return OnboardSummary{}, err
		}
	}
	if missing := missingRequiredSecretFields(effectiveFields, origByEffective, values); len(missing) > 0 {
		return OnboardSummary{}, &MissingRequiredFieldsError{Fields: missing}
	}
	written, err := saveOPItem(ctx, runner, opEnv, vault, item, exists, effectiveFields, values, existing)
	if err != nil {
		return OnboardSummary{}, err
	}
	summary.WrittenFields = written
	return summary, nil
}

// PluginDataDir returns the persistent per-plugin data directory expanded for ${DATA_DIR}.
func PluginDataDir(pluginName string) string {
	homeDir, _ := os.UserHomeDir()
	homeDir = cmp.Or(strings.TrimSpace(homeDir), os.Getenv("HOME"), ".")
	return filepath.Join(homeDir, ".local", "share", pluginName)
}

var fleetDomainTemplateTokens = []string{
	"${FLEET_DOMAIN}",
	"${FLEET_UI_URL}",
	"${PLUGIN_URL}",
}

func expandServiceTemplate(raw, pluginDir, homeDir, pluginName, fleetDomain, subdomain string) (string, bool) {
	if fleetDomain == "" {
		for _, tok := range fleetDomainTemplateTokens {
			if strings.Contains(raw, tok) {
				return "", false
			}
		}
	}
	dataDir := filepath.Join(homeDir, ".local", "share", pluginName)
	cfgDir := filepath.Join(homeDir, ".config", pluginName)
	fleetUIURL := ""
	if fleetDomain != "" {
		fleetUIURL = "https://" + fleetDomain
	}
	pluginURL := ""
	if fleetDomain != "" && subdomain != "" {
		pluginURL = "https://" + subdomain + "." + fleetDomain
	}
	r := strings.NewReplacer(
		"${PLUGIN_DIR}", pluginDir,
		"${HOME}", homeDir,
		"${DATA_DIR}", dataDir,
		"${CONFIG_DIR}", cfgDir,
		"${PLUGIN_SUBDOMAIN}", subdomain,
		"${FLEET_DOMAIN}", fleetDomain,
		"${FLEET_UI_URL}", fleetUIURL,
		"${PLUGIN_URL}", pluginURL,
	)
	return r.Replace(raw), true
}

func formatMissingRequiredSecretErr(vault, item, pluginName, profile string, f SecretFieldSpec, cause error) error {
	fieldPrefix := ""
	if profile != "" {
		fieldPrefix = profile + "__"
	}
	ref := fmt.Sprintf("op://%s/%s/%s%s", vault, item, fieldPrefix, f.Field)
	if cause == nil {
		return fmt.Errorf("1Password field %s returned empty required secret", ref)
	}
	if profile != "" {
		return fmt.Errorf("failed resolving required secret %s for plugin %q profile %q (run `fleet plugin setup %s --profile %s`): %w", ref, pluginName, profile, pluginName, profile, cause)
	}
	return fmt.Errorf("failed resolving required secret %s for plugin %q (run `fleet plugin setup %s` / `fleet assistant op-setup`): %w", ref, pluginName, pluginName, cause)
}

func firstRequiredSecretField(fields []SecretFieldSpec) (SecretFieldSpec, bool) {
	for _, f := range fields {
		if f.Required {
			return f, true
		}
	}
	return SecretFieldSpec{}, false
}

func resolveSecretFieldsFromMap(
	pluginName, vault, item, profile string,
	fields []SecretFieldSpec,
	itemFields, envMap map[string]string,
) error {
	envPrefix := ""
	fieldPrefix := ""
	if profile != "" {
		envPrefix = strings.ToUpper(strings.ReplaceAll(profile, "-", "_")) + "_"
		fieldPrefix = profile + "__"
	}
	for _, f := range fields {
		if val := itemFields[fieldPrefix+f.Field]; val != "" {
			envMap[envPrefix+f.Env] = val
		} else if f.Required {
			return formatMissingRequiredSecretErr(vault, item, pluginName, profile, f, nil)
		}
	}
	return nil
}

func resolveSecretsIntoEnv(ctx context.Context, stateDir string, inst InstalledPlugin, runner CmdRunner, envMap map[string]string) error {
	sec := inst.Manifest.Secrets
	if sec == nil || len(sec.Fields) == 0 {
		return nil
	}
	opEnv := buildOPEnv(stateDir)
	vault := cmp.Or(sec.Vault, defaultSecretsVault)
	item := cmp.Or(sec.Item, "plugin-"+inst.Manifest.Name)

	var activeProfiles []string
	for _, rawProf := range sec.Profiles {
		prof := strings.ToLower(strings.TrimSpace(rawProf))
		if prof != "" {
			activeProfiles = append(activeProfiles, prof)
		}
	}

	itemFields, getErr := fetchOPItemFields(ctx, runner, opEnv, vault, item)
	if getErr != nil {
		if reqField, ok := firstRequiredSecretField(sec.Fields); ok {
			firstProf := ""
			if len(activeProfiles) > 0 {
				firstProf = activeProfiles[0]
			}
			return formatMissingRequiredSecretErr(vault, item, inst.Manifest.Name, firstProf, reqField, getErr)
		}
		return nil
	}

	if len(activeProfiles) == 0 {
		return resolveSecretFieldsFromMap(inst.Manifest.Name, vault, item, "", sec.Fields, itemFields, envMap)
	}
	for _, prof := range activeProfiles {
		if err := resolveSecretFieldsFromMap(inst.Manifest.Name, vault, item, prof, sec.Fields, itemFields, envMap); err != nil {
			return err
		}
	}
	envMap["FLEET_SECRET_PROFILES"] = strings.Join(activeProfiles, ",")
	return nil
}

// ResolveServiceEnv builds the child process environment for `fleet plugin run`, expanding
// service.env templates and resolving op://<vault>/<item>/<field> secrets purely in memory.
func ResolveServiceEnv(ctx context.Context, stateDir string, inst InstalledPlugin, runner CmdRunner) ([]string, error) {
	if runner == nil {
		runner = defaultCmdRunner
	}
	homeDir, _ := os.UserHomeDir()
	homeDir = cmp.Or(strings.TrimSpace(homeDir), os.Getenv("HOME"), ".")

	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	dataDir := filepath.Join(homeDir, ".local", "share", inst.Manifest.Name)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("prepare plugin data dir %s: %w", dataDir, err)
	}
	fleetDomain := strings.TrimSpace(envMap["FLEET_DOMAIN"])
	if fleetDomain != "" {
		envMap["FLEET_DOMAIN"] = fleetDomain
	}
	subdomain := ""
	if inst.Manifest.Edge != nil {
		subdomain = strings.ToLower(strings.TrimSpace(inst.Manifest.Edge.Subdomain))
	}
	if inst.Manifest.Service != nil {
		for k, v := range inst.Manifest.Service.Env {
			if expanded, ok := expandServiceTemplate(v, inst.Dir, homeDir, inst.Manifest.Name, fleetDomain, subdomain); ok {
				envMap[k] = expanded
			}
		}
		if uploadPath := strings.TrimSpace(envMap["UPLOAD_PATH"]); uploadPath != "" {
			if err := os.MkdirAll(uploadPath, 0o700); err != nil {
				return nil, fmt.Errorf("prepare plugin upload dir %s: %w", uploadPath, err)
			}
		}
	}

	if err := resolveSecretsIntoEnv(ctx, stateDir, inst, runner, envMap); err != nil {
		return nil, err
	}
	if inst.Manifest.Config != nil {
		envMap["FLEET_PLUGIN_CONFIG_PATH"] = PluginConfigPath(stateDir, inst.Manifest.Name)
	}
	if inst.Manifest.Name != ObservabilityPluginName {
		if baseURL, ok := ResolveObservabilityEndpoints(stateDir); ok {
			envMap["FLEET_OBSERVABILITY_URL"] = baseURL
			envMap["FLEET_METRICS_PUSH_URL"] = baseURL + "/api/v1/import/prometheus"
			envMap["FLEET_LOGS_PUSH_URL"] = baseURL + "/insert/jsonline"
		}
	}

	outEnv := make([]string, 0, len(envMap))
	for k, v := range envMap {
		outEnv = append(outEnv, k+"="+v)
	}
	return outEnv, nil
}

// ResolveServiceCommand expands relative paths in service.command against inst.Dir.
func ResolveServiceCommand(inst InstalledPlugin) ([]string, error) {
	if inst.Manifest.Service == nil || len(inst.Manifest.Service.Command) == 0 {
		return nil, fmt.Errorf("plugin %q does not define service.command", inst.Manifest.Name)
	}
	out := make([]string, len(inst.Manifest.Service.Command))
	for i, arg := range inst.Manifest.Service.Command {
		if after, ok := strings.CutPrefix(arg, "./"); ok {
			out[i] = filepath.Join(inst.Dir, after)
		} else if i == 0 && arg == "fleet" {
			if resolved, lErr := exec.LookPath("fleet"); lErr == nil && resolved != "" {
				out[i] = resolved
			} else if exe, eErr := os.Executable(); eErr == nil && exe != "" {
				out[i] = exe
			} else {
				out[i] = paths.InstalledBinaryPath()
			}
		} else {
			out[i] = arg
		}
	}
	return out, nil
}
