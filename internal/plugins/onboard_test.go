package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func TestOnboardSecretsAWSAndResolveServiceEnv(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	if err := os.WriteFile(paths.OPServiceAccountTokenPath(stateDir), []byte("ops_test_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	concealedFalse := false
	inst := InstalledPlugin{
		Dir: filepath.Join(stateDir, "plugins", "big-boi"),
		Manifest: Manifest{
			Name:    "big-boi",
			Version: "2.0.0",
			Service: &ServiceConfig{
				Upstream: "http://127.0.0.1:7810",
				Command:  []string{"node", "./runtime/daemon.mjs"},
				Env: map[string]string{
					"BIGBOI_STUDIO_DIST_DIR": "${PLUGIN_DIR}/runtime/studio-dist",
				},
			},
			Secrets: &SecretsConfig{
				Vault: "FleetAgent",
				Item:  "plugin-big-boi",
				Fields: []SecretFieldSpec{
					{Env: "BIGBOI_SESSION_SECRET", Field: "session_secret", Required: true, Generate: "hex32"},
					{Env: "BIGBOI_SITE_BUCKET", Field: "site_bucket", Provider: "aws_cfn:PublicSiteBucketName", Concealed: &concealedFalse},
					{Env: "BIGBOI_INGEST_DEVICE_TOKENS", Field: "ingest_device_tokens", Provider: "aws_ssm:/big-boi/prod/ingest-device-tokens"},
					{Env: "AWS_ACCESS_KEY_ID", Field: "aws_access_key_id", Provider: "aws_iam", Concealed: &concealedFalse},
					{Env: "AWS_SECRET_ACCESS_KEY", Field: "aws_secret_access_key", Provider: "aws_iam"},
					{Env: "POCKET_ID_CLIENT_SECRET", Field: "pocket_id_client_secret", Required: false},
				},
			},
			AWS: &AWSConfig{
				Region:          "us-east-1",
				StackName:       "BigBoiPublicStack-prod",
				IAMUser:         "fleet-plugin-big-boi-prod",
				PolicyARNOutput: "LighthousePublisherPolicyArn",
			},
		},
	}

	stored := map[string]string{}
	var iamCreated bool
	var outBuf bytes.Buffer

	runner := func(_ context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
		switch name {
		case "op":
			hasTok := slices.Contains(env, "OP_SERVICE_ACCOUNT_TOKEN=ops_test_tok")
			if !hasTok {
				return nil, []byte("missing OP_SERVICE_ACCOUNT_TOKEN"), errors.New("exit 1")
			}
			switch args[0] {
			case "whoami":
				return []byte(`{"user":"service"}`), nil, nil
			case "vault":
				return []byte(`{"name":"FleetAgent"}`), nil, nil
			case "item":
				if args[1] == "get" {
					if len(stored) == 0 {
						return nil, []byte("not found"), errors.New("exit 1")
					}
					return []byte(`{"id":"item-1"}`), nil, nil
				}
				for _, a := range args {
					if k, v, ok := strings.Cut(a, "="); ok {
						fieldName, _, _ := strings.Cut(k, "[")
						stored[fieldName] = v
					}
				}
				return []byte(`{"id":"item-1"}`), nil, nil
			case "read":
				ref := args[len(args)-1]
				parts := strings.Split(strings.TrimPrefix(ref, "op://"), "/")
				if len(parts) == 3 {
					if val, ok := stored[parts[2]]; ok {
						return []byte(val), nil, nil
					}
				}
				return nil, []byte("field missing"), errors.New("exit 1")
			}
		case "aws":
			switch args[0] {
			case "cloudformation":
				b, _ := json.Marshal(map[string]any{
					"Stacks": []any{map[string]any{
						"Outputs": []any{
							map[string]string{"OutputKey": "PublicSiteBucketName", "OutputValue": "big-public-site-prod"},
							map[string]string{"OutputKey": "LighthousePublisherPolicyArn", "OutputValue": "arn:aws:iam::123:policy/Pub"},
						},
					}},
				})
				return b, nil, nil
			case "ssm":
				return []byte("dev-tok-1"), nil, nil
			case "iam":
				if args[1] == "get-user" && !iamCreated {
					return nil, []byte("NoSuchEntity"), errors.New("exit 254")
				}
				if args[1] == "create-user" {
					iamCreated = true
					return []byte(`{}`), nil, nil
				}
				if args[1] == "attach-user-policy" {
					return []byte(`{}`), nil, nil
				}
				if args[1] == "create-access-key" {
					return []byte(`{"AccessKey":{"AccessKeyId":"AKIA_TEST","SecretAccessKey":"SECRET_TEST"}}`), nil, nil
				}
			}
		}
		return nil, nil, errors.New("unexpected command: " + name)
	}

	sum, err := OnboardSecrets(context.Background(), stateDir, inst, OnboardOpts{
		SetupAWS: true,
		Out:      &outBuf,
		Runner:   runner,
	})
	if err != nil {
		t.Fatalf("OnboardSecrets failed: %v", err)
	}
	if !sum.Created || len(sum.GeneratedFields) != 1 || len(sum.AWSFields) != 4 {
		t.Fatalf("unexpected onboard summary: %+v", sum)
	}
	if stored["site_bucket"] != "big-public-site-prod" || stored["aws_access_key_id"] != "AKIA_TEST" || stored["aws_secret_access_key"] != "SECRET_TEST" {
		t.Fatalf("unexpected stored fields: %+v", stored)
	}

	resolvedEnv, err := ResolveServiceEnv(context.Background(), stateDir, inst, runner)
	if err != nil {
		t.Fatalf("ResolveServiceEnv failed: %v", err)
	}
	joined := strings.Join(resolvedEnv, "\n")
	if !strings.Contains(joined, "BIGBOI_STUDIO_DIST_DIR="+inst.Dir+"/runtime/studio-dist") {
		t.Fatalf("expected expanded BIGBOI_STUDIO_DIST_DIR in env: %s", joined)
	}
	if !strings.Contains(joined, "AWS_SECRET_ACCESS_KEY=SECRET_TEST") || !strings.Contains(joined, "BIGBOI_SESSION_SECRET="+stored["session_secret"]) {
		t.Fatalf("expected resolved 1Password secrets in env")
	}

	cmd, err := ResolveServiceCommand(inst)
	if err != nil || cmd[1] != filepath.Join(inst.Dir, "runtime", "daemon.mjs") {
		t.Fatalf("ResolveServiceCommand got %+v err=%v", cmd, err)
	}
}

func TestOnboardSecretsMissingRequiredFieldsError(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	inst := InstalledPlugin{
		Manifest: Manifest{
			Name:    "needs-secrets",
			Version: "1.0.0",
			Secrets: &SecretsConfig{
				Vault: "FleetAgent",
				Item:  "plugin-needs-secrets",
				Fields: []SecretFieldSpec{
					{Env: "API_KEY", Field: "api_key", Required: true},
					{Env: "WEBHOOK_SECRET", Field: "webhook_secret", Required: true},
					{Env: "OPTIONAL_FLAG", Field: "optional_flag", Required: false},
				},
			},
		},
	}
	runner := func(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
		if name == "op" {
			switch args[0] {
			case "whoami":
				return []byte(`{"user":"service"}`), nil, nil
			case "vault":
				return []byte(`{"name":"FleetAgent"}`), nil, nil
			case "item":
				return nil, []byte("not found"), errors.New("exit 1")
			}
		}
		return nil, nil, errors.New("unexpected command")
	}
	_, err := OnboardSecrets(context.Background(), stateDir, inst, OnboardOpts{
		Interactive: false,
		Runner:      runner,
	})
	missingErr, ok := errors.AsType[*MissingRequiredFieldsError](err)
	if !ok {
		t.Fatalf("expected *MissingRequiredFieldsError, got %T (%v)", err, err)
	}
	if len(missingErr.Fields) != 2 || missingErr.Fields[0].Field != "api_key" || missingErr.Fields[1].Field != "webhook_secret" {
		t.Fatalf("unexpected missing fields: %+v", missingErr.Fields)
	}
	if !strings.Contains(missingErr.Error(), `missing required 1Password field "api_key" (API_KEY)`) {
		t.Fatalf("unexpected error string: %q", missingErr.Error())
	}
}

func TestOnboardSecretsProfilesAndResolveServiceEnv(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	if err := os.WriteFile(paths.OPServiceAccountTokenPath(stateDir), []byte("ops_test_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inst := InstalledPlugin{
		Dir: filepath.Join(stateDir, "plugins", "slacker"),
		Manifest: Manifest{
			Name:    "slacker",
			Version: "1.0.0",
			Secrets: &SecretsConfig{
				Vault:    "FleetAgent",
				Item:     "plugin-slacker",
				Profiles: []string{"purplefish", "personal"},
				Fields: []SecretFieldSpec{
					{Env: "APP_TOKEN", Field: "app_token", Required: true},
					{Env: "USER_TOKEN", Field: "user_token", Required: true},
					{Env: "BOT_TOKEN", Field: "bot_token", Required: false},
				},
			},
		},
	}

	stored := map[string]string{}
	runner := func(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
		if name != "op" || len(args) == 0 {
			return nil, nil, errors.New("unexpected command")
		}
		switch args[0] {
		case "whoami":
			return []byte(`{"user":"service"}`), nil, nil
		case "vault":
			return []byte(`{"name":"FleetAgent"}`), nil, nil
		case "item":
			if args[1] == "get" {
				if len(stored) == 0 {
					return nil, []byte("not found"), errors.New("exit 1")
				}
				return []byte(`{"id":"item-1"}`), nil, nil
			}
			for _, a := range args {
				if k, v, ok := strings.Cut(a, "="); ok {
					fieldName, _, _ := strings.Cut(k, "[")
					stored[fieldName] = v
				}
			}
			return []byte(`{"id":"item-1"}`), nil, nil
		case "read":
			ref := args[len(args)-1]
			parts := strings.Split(strings.TrimPrefix(ref, "op://"), "/")
			if len(parts) == 3 {
				if val, ok := stored[parts[2]]; ok {
					return []byte(val), nil, nil
				}
			}
			return nil, []byte("missing"), errors.New("exit 1")
		}
		return nil, nil, errors.New("unexpected op args")
	}

	sum1, err := OnboardSecrets(context.Background(), stateDir, inst, OnboardOpts{
		Profile: "purplefish",
		Overrides: map[string]string{
			"app_token":  "xapp-pf",
			"user_token": "xoxp-pf",
			"bot_token":  "xoxb-pf",
		},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("OnboardSecrets purplefish failed: %v", err)
	}
	if sum1.Profile != "purplefish" || stored["purplefish__app_token"] != "xapp-pf" {
		t.Fatalf("unexpected purplefish onboard: sum=%+v stored=%+v", sum1, stored)
	}

	_, err = OnboardSecrets(context.Background(), stateDir, inst, OnboardOpts{
		Profile: "personal",
		Overrides: map[string]string{
			"APP_TOKEN":  "xapp-me",
			"USER_TOKEN": "xoxp-me",
		},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("OnboardSecrets personal failed: %v", err)
	}

	env, err := ResolveServiceEnv(context.Background(), stateDir, inst, runner)
	if err != nil {
		t.Fatalf("ResolveServiceEnv failed: %v", err)
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"FLEET_SECRET_PROFILES=purplefish,personal",
		"PURPLEFISH_APP_TOKEN=xapp-pf",
		"PURPLEFISH_USER_TOKEN=xoxp-pf",
		"PURPLEFISH_BOT_TOKEN=xoxb-pf",
		"PERSONAL_APP_TOKEN=xapp-me",
		"PERSONAL_USER_TOKEN=xoxp-me",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in resolved env:\n%s", want, joined)
		}
	}
}
