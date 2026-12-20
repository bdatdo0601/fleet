package cli

import (
	"fmt"
	"net/http"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
)

func cmdAssistantMemory(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		cio.printf("usage: fleet assistant memory <migrate-legacy|extract>\n")
		return nil
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	switch args[0] {
	case "migrate-legacy":
		var out map[string]any
		if err := client.Call(api, http.MethodPost, "/v1/assistant/memory/migrate-legacy", map[string]any{}, 120*time.Second, nil, &out); err != nil {
			return err
		}
		cio.printf("Legacy memory cutover complete (extracted=%v).\n", out["extracted"])
		return nil
	case "extract":
		var out map[string]any
		if err := client.Call(api, http.MethodPost, "/v1/assistant/memory/extract", map[string]any{}, 120*time.Second, nil, &out); err != nil {
			return err
		}
		cio.printf("Processed %v extraction job(s); pending=%v.\n", out["processed"], out["pending"])
		return nil
	default:
		return fmt.Errorf("unknown assistant memory subcommand %q (expected migrate-legacy or extract)", args[0])
	}
}
