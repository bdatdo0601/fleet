package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
)

func cmdTools(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		cio.printf(`usage: fleet tools <command> [options]

Commands:
  packs                   list Cedar-filtered Skill Packs
  read <slug>             read a Skill Pack SKILL.md and authorized tools
  search [query]          search authorized tools across packs
  describe <id...>        fetch full schemas for 1-20 tool IDs
  call <tool_id>          invoke one tool (--args JSON, --grant ID, --wait-sec N)
  exec                    run Python or TypeScript in Tool Plane Code Mode
  resume <request_id>     resume a browser-approved request
  grants                  list named Session Grants
  accounts                list configured Provider Accounts
  policy                  list Cedar policies
  simulate                test Cedar decision for a principal and tool
  approvals               list unified HITL approvals
  migrate                 convert legacy _tools/ bundles into Tool Plane packs
`)
		return nil
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "packs":
		return toolsGET(rest, cio, "/v1/tools/packs")
	case "read":
		if len(rest) == 0 {
			return errors.New("usage: fleet tools read <slug>")
		}
		return toolsGET(rest[1:], cio, "/v1/tools/packs/"+url.PathEscape(rest[0]))
	case "grants":
		return toolsGET(rest, cio, "/v1/tools/admin/grants")
	case "accounts":
		return toolsGET(rest, cio, "/v1/tools/admin/accounts")
	case "policy":
		return toolsGET(rest, cio, "/v1/tools/admin/policies")
	case "approvals":
		return toolsGET(rest, cio, "/v1/tools/approvals")
	case "migrate":
		return toolsPost(cio, "/v1/tools/admin/migrate", map[string]any{})
	default:
		return cmdToolsMutate(sub, rest, cio)
	}
}

func cmdToolsMutate(sub string, rest []string, cio *IO) error {
	switch sub {
	case "search":
		fs := flag.NewFlagSet("tools search", flag.ContinueOnError)
		pack := fs.String("pack", "", "optional pack filter")
		grant := fs.String("grant", "", "optional Session Grant")
		pos, err := parseFlagsInterspersed(fs, rest)
		if err != nil {
			return err
		}
		return toolsPost(cio, "/v1/tools/search", map[string]any{"query": strings.Join(pos, " "), "pack": *pack, "grant": *grant})
	case "describe":
		if len(rest) == 0 {
			return errors.New("usage: fleet tools describe <tool_id...>")
		}
		return toolsPost(cio, "/v1/tools/describe", map[string]any{"ids": rest})
	case "call":
		fs := flag.NewFlagSet("tools call", flag.ContinueOnError)
		rawArgs := fs.String("args", "{}", "JSON arguments")
		grant := fs.String("grant", "", "optional Session Grant")
		waitSec := fs.Int("wait-sec", 0, "optional live approval wait seconds")
		pos, err := parseFlagsInterspersed(fs, rest)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return errors.New("usage: fleet tools call <tool_id> [--args '{}']")
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(*rawArgs), &parsed); err != nil {
			return fmt.Errorf("invalid --args JSON: %w", err)
		}
		return toolsPost(cio, "/v1/tools/call", map[string]any{"tool": pos[0], "arguments": parsed, "grant": *grant, "wait_sec": *waitSec})
	case "exec":
		fs := flag.NewFlagSet("tools exec", flag.ContinueOnError)
		lang := fs.String("lang", "python", "python or ts")
		code := fs.String("code", "", "inline source code")
		grant := fs.String("grant", "", "optional Session Grant")
		if _, err := parseFlagsInterspersed(fs, rest); err != nil {
			return err
		}
		if strings.TrimSpace(*code) == "" {
			return errors.New("--code is required")
		}
		return toolsPost(cio, "/v1/tools/exec", map[string]any{"lang": *lang, "code": *code, "grant": *grant})
	case "resume":
		if len(rest) != 1 {
			return errors.New("usage: fleet tools resume <request_id>")
		}
		return toolsPost(cio, "/v1/tools/resume/"+url.PathEscape(rest[0]), map[string]any{})
	case "simulate":
		fs := flag.NewFlagSet("tools simulate", flag.ContinueOnError)
		toolID := fs.String("tool", "", "tool ID")
		profile := fs.String("profile", "personal", "personal or work")
		grant := fs.String("grant", "", "optional Session Grant")
		if _, err := parseFlagsInterspersed(fs, rest); err != nil {
			return err
		}
		return toolsPost(cio, "/v1/tools/admin/simulate", map[string]any{
			"tool_id":   *toolID,
			"principal": map[string]any{"kind": "session", "id": "sim", "profile": *profile, "grant": *grant},
		})
	default:
		return fmt.Errorf("unknown tools subcommand %q", sub)
	}
}

func toolsGET(_ []string, cio *IO, path string) error {
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out any
	if err := client.Call(api, http.MethodGet, path, nil, 30*time.Second, nil, &out); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	cio.printf("%s\n", b)
	return nil
}

func toolsPost(cio *IO, path string, body any) error {
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out any
	if err := client.Call(api, http.MethodPost, path, body, 120*time.Second, nil, &out); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	cio.printf("%s\n", b)
	return nil
}
