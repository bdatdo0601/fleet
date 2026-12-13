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
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func mockOPItemGetJSON(stored map[string]string) []byte {
	type field struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		Value string `json:"value"`
	}
	fields := make([]field, 0, len(stored))
	for k, v := range stored {
		fields = append(fields, field{ID: k, Label: k, Value: v})
	}
	b, _ := json.Marshal(map[string]any{
		"id":     "item-1",
		"fields": fields,
	})
	return b
}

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
	var itemGetCalls atomic.Int32
	var readCalls atomic.Int32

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
					itemGetCalls.Add(1)
					if len(stored) == 0 {
						return nil, []byte("not found"), errors.New("exit 1")
					}
					return mockOPItemGetJSON(stored), nil, nil
				}
				for _, a := range args {
					if k, v, ok := strings.Cut(a, "="); ok {
						fieldName, _, _ := strings.Cut(k, "[")
						stored[fieldName] = v
					}
				}
				return []byte(`{"id":"item-1"}`), nil, nil
			case "read":
				readCalls.Add(1)
				return nil, []byte("unexpected op read call"), errors.New("unexpected op read")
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

	itemGetCalls.Store(0)
	readCalls.Store(0)
	resolvedEnv, err := ResolveServiceEnv(context.Background(), stateDir, inst, runner)
	if err != nil {
		t.Fatalf("ResolveServiceEnv failed: %v", err)
	}
	if itemGetCalls.Load() != 1 || readCalls.Load() != 0 {
		t.Fatalf("expected 1 op item get and 0 op read calls in ResolveServiceEnv, got itemGet=%d read=%d", itemGetCalls.Load(), readCalls.Load())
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
	var itemGetCalls atomic.Int32
	var readCalls atomic.Int32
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
				itemGetCalls.Add(1)
				if len(stored) == 0 {
					return nil, []byte("not found"), errors.New("exit 1")
				}
				return mockOPItemGetJSON(stored), nil, nil
			}
			for _, a := range args {
				if k, v, ok := strings.Cut(a, "="); ok {
					fieldName, _, _ := strings.Cut(k, "[")
					stored[fieldName] = v
				}
			}
			return []byte(`{"id":"item-1"}`), nil, nil
		case "read":
			readCalls.Add(1)
			return nil, []byte("unexpected op read call"), errors.New("unexpected op read")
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

	itemGetCalls.Store(0)
	readCalls.Store(0)
	env, err := ResolveServiceEnv(context.Background(), stateDir, inst, runner)
	if err != nil {
		t.Fatalf("ResolveServiceEnv failed: %v", err)
	}
	if itemGetCalls.Load() != 1 || readCalls.Load() != 0 {
		t.Fatalf("expected single op item get across all profiles and 0 op read calls, got itemGet=%d read=%d", itemGetCalls.Load(), readCalls.Load())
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

func TestParseOPItemFields(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
		"id": "item-1",
		"fields": [
			{"id": "rand123", "label": "api_key", "value": "top-secret\r\n"},
			{"id": "empty", "label": "blank_field", "value": "\n"},
			{"id": "sec1", "label": "api_key", "value": "sec-secret", "section": {"id": "s1", "label": "creds"}},
			{"id": "sec2", "label": "nested_only", "value": "nested-val", "section": {"id": "s1", "label": "creds"}},
			{"id": "id_only_field", "label": "", "value": "id-val"}
		]
	}`)
	got, err := parseOPItemFields(raw)
	if err != nil {
		t.Fatalf("parseOPItemFields failed: %v", err)
	}
	if got["api_key"] != "top-secret" {
		t.Fatalf("expected top-level field to take precedence, got %q", got["api_key"])
	}
	if got["creds/api_key"] != "sec-secret" || got["creds/nested_only"] != "nested-val" {
		t.Fatalf("unexpected sectioned field mapping: %+v", got)
	}
	if got["nested_only"] != "nested-val" {
		t.Fatalf("expected sectioned bare fallback, got %+v", got)
	}
	if got["rand123"] != "top-secret" || got["id_only_field"] != "id-val" {
		t.Fatalf("expected ID fallback mapping, got %+v", got)
	}
	if _, exists := got["blank_field"]; exists {
		t.Fatalf("expected blank trimmed field to be omitted, got %+v", got)
	}
	if _, err := parseOPItemFields([]byte(`not-json`)); err == nil {
		t.Fatal("expected error on invalid JSON")
	}
}

func TestOnboardSecretsNoOpAndPartialEdit(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	inst := InstalledPlugin{
		Manifest: Manifest{
			Name:    "big-boi",
			Version: "2.0.0",
			Secrets: &SecretsConfig{
				Vault: "FleetAgent",
				Item:  "plugin-big-boi",
				Fields: []SecretFieldSpec{
					{Env: "SESSION_SECRET", Field: "session_secret", Required: true, Generate: "hex32"},
					{Env: "X_CLIENT_ID", Field: "x_client_id", Required: false},
					{Env: "X_HANDLE", Field: "x_handle", Required: false},
				},
			},
		},
	}
	stored := map[string]string{
		"session_secret": "existing-hex",
		"x_client_id":    "cid-1",
	}
	var calls [][]string
	runner := func(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if name == "op" && len(args) >= 2 && args[0] == "item" && args[1] == "get" {
			return mockOPItemGetJSON(stored), nil, nil
		}
		if name == "op" && len(args) >= 2 && args[0] == "item" && args[1] == "edit" {
			for _, a := range args {
				if k, v, ok := strings.Cut(a, "="); ok {
					fieldName, _, _ := strings.Cut(k, "[")
					stored[fieldName] = v
				}
			}
			return []byte(`{"id":"item-1"}`), nil, nil
		}
		return nil, []byte("unexpected op call"), errors.New("unexpected op call")
	}

	// 1. No-op run performs strictly 1 `op item get` call (no whoami/vault/read/edit).
	sum, err := OnboardSecrets(context.Background(), stateDir, inst, OnboardOpts{Runner: runner})
	if err != nil {
		t.Fatalf("no-op OnboardSecrets failed: %v", err)
	}
	if len(calls) != 1 || calls[0][1] != "item" || calls[0][2] != "get" {
		t.Fatalf("expected exactly 1 op item get call, got %+v", calls)
	}
	if len(sum.WrittenFields) != 0 || len(sum.PreservedFields) != 2 {
		t.Fatalf("unexpected no-op summary: %+v", sum)
	}

	// 2. Partial override writes only the changed field.
	calls = nil
	sum2, err := OnboardSecrets(context.Background(), stateDir, inst, OnboardOpts{
		Overrides: map[string]string{"x_handle": "alice"},
		Runner:    runner,
	})
	if err != nil {
		t.Fatalf("partial OnboardSecrets failed: %v", err)
	}
	if len(calls) != 2 || calls[1][1] != "item" || calls[1][2] != "edit" {
		t.Fatalf("expected item get + item edit calls, got %+v", calls)
	}
	if len(sum2.WrittenFields) != 1 || sum2.WrittenFields[0] != "x_handle" {
		t.Fatalf("expected only x_handle to be written, got %+v", sum2.WrittenFields)
	}
}

func TestOnboardSecretsAuthCheckOnMissingItem(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	inst := InstalledPlugin{
		Manifest: Manifest{
			Name:    "auth-check",
			Version: "1.0.0",
			Secrets: &SecretsConfig{
				Vault:  "FleetAgent",
				Item:   "plugin-auth-check",
				Fields: []SecretFieldSpec{{Env: "API_KEY", Field: "api_key", Required: true}},
			},
		},
	}
	runner := func(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
		if name == "op" && args[0] == "whoami" {
			return nil, []byte("not signed in"), errors.New("exit 1")
		}
		return nil, []byte("not found"), errors.New("exit 1")
	}
	_, err := OnboardSecrets(context.Background(), stateDir, inst, OnboardOpts{Runner: runner})
	if err == nil || !strings.Contains(err.Error(), "1Password CLI auth check failed") {
		t.Fatalf("expected whoami auth failure, got %v", err)
	}
}

func TestResolveServiceEnvMissingItemOptionalVsRequired(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	runner := func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, []byte, error) {
		return nil, []byte("item not found"), errors.New("exit 1")
	}

	optPlugin := InstalledPlugin{
		Dir: filepath.Join(stateDir, "plugins", "opt"),
		Manifest: Manifest{
			Name:    "opt",
			Version: "1.0.0",
			Secrets: &SecretsConfig{
				Vault:  "FleetAgent",
				Item:   "plugin-opt",
				Fields: []SecretFieldSpec{{Env: "OPT_KEY", Field: "opt_key", Required: false}},
			},
		},
	}
	if _, err := ResolveServiceEnv(context.Background(), stateDir, optPlugin, runner); err != nil {
		t.Fatalf("expected optional-only plugin without 1Password item to succeed, got %v", err)
	}

	reqPlugin := InstalledPlugin{
		Dir: filepath.Join(stateDir, "plugins", "req"),
		Manifest: Manifest{
			Name:    "req",
			Version: "1.0.0",
			Secrets: &SecretsConfig{
				Vault:  "FleetAgent",
				Item:   "plugin-req",
				Fields: []SecretFieldSpec{{Env: "REQ_KEY", Field: "req_key", Required: true}},
			},
		},
	}
	_, err := ResolveServiceEnv(context.Background(), stateDir, reqPlugin, runner)
	if err == nil || !strings.Contains(err.Error(), "fleet plugin setup req") {
		t.Fatalf("expected helpful setup error for missing required item, got %v", err)
	}
}

func TestResolveServiceEnvFleetDomainExpansion(t *testing.T) {
	stateDir := t.TempDir()
	inst := InstalledPlugin{
		Dir: filepath.Join(stateDir, "plugins", "demo"),
		Manifest: Manifest{
			Name:    "demo",
			Version: "1.0.0",
			Service: &ServiceConfig{
				Upstream: "http://127.0.0.1:7810",
				Env: map[string]string{
					"POCKET_ID_ISSUER":       "https://auth.${FLEET_DOMAIN}",
					"POCKET_ID_REDIRECT_URI": "${PLUGIN_URL}/auth/callback",
					"FLEET_UI_URL":           "${FLEET_UI_URL}",
					"PLUGIN_SUB":             "${PLUGIN_SUBDOMAIN}",
					"PLUGIN_DATA":            "${DATA_DIR}",
				},
			},
			Edge: &EdgeConfig{Subdomain: "bigboi"},
		},
	}

	t.Setenv("FLEET_DOMAIN", "fleet.alice.dev")
	envList, err := ResolveServiceEnv(context.Background(), stateDir, inst, nil)
	if err != nil {
		t.Fatalf("ResolveServiceEnv failed: %v", err)
	}
	envMap := make(map[string]string, len(envList))
	for _, kv := range envList {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if envMap["FLEET_DOMAIN"] != "fleet.alice.dev" {
		t.Fatalf("FLEET_DOMAIN = %q, want fleet.alice.dev", envMap["FLEET_DOMAIN"])
	}
	if envMap["POCKET_ID_ISSUER"] != "https://auth.fleet.alice.dev" {
		t.Fatalf("POCKET_ID_ISSUER = %q", envMap["POCKET_ID_ISSUER"])
	}
	if envMap["POCKET_ID_REDIRECT_URI"] != "https://bigboi.fleet.alice.dev/auth/callback" {
		t.Fatalf("POCKET_ID_REDIRECT_URI = %q", envMap["POCKET_ID_REDIRECT_URI"])
	}
	if envMap["FLEET_UI_URL"] != "https://fleet.alice.dev" {
		t.Fatalf("FLEET_UI_URL = %q", envMap["FLEET_UI_URL"])
	}
	if envMap["PLUGIN_SUB"] != "bigboi" {
		t.Fatalf("PLUGIN_SUB = %q", envMap["PLUGIN_SUB"])
	}

	// When FLEET_DOMAIN is empty, keys referencing ${FLEET_DOMAIN}/${PLUGIN_URL}/${FLEET_UI_URL} must not expand to broken literals.
	t.Setenv("FLEET_DOMAIN", "")
	envListEmpty, err := ResolveServiceEnv(context.Background(), stateDir, inst, nil)
	if err != nil {
		t.Fatalf("ResolveServiceEnv empty domain failed: %v", err)
	}
	emptyMap := make(map[string]string, len(envListEmpty))
	for _, kv := range envListEmpty {
		if k, v, ok := strings.Cut(kv, "="); ok {
			emptyMap[k] = v
		}
	}
	for _, k := range []string{"POCKET_ID_ISSUER", "POCKET_ID_REDIRECT_URI", "FLEET_UI_URL"} {
		if v, ok := emptyMap[k]; ok {
			t.Fatalf("expected %s to be omitted when FLEET_DOMAIN is empty, got %q", k, v)
		}
	}
	if emptyMap["PLUGIN_SUB"] != "bigboi" {
		t.Fatalf("PLUGIN_SUB = %q, want bigboi", emptyMap["PLUGIN_SUB"])
	}
}
