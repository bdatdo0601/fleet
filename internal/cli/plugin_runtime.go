package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/bdatdo0601/fleet/internal/obsplugin"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/slackerplugin"
)

func cmdPluginRuntime(args []string, _ *IO) error {
	if len(args) == 0 {
		return errors.New("usage: fleet plugin-runtime <name>")
	}
	name := strings.ToLower(strings.TrimSpace(args[0]))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch name {
	case plugins.SlackerPluginName:
		return slackerplugin.Run(ctx)
	case plugins.ObservabilityPluginName:
		return obsplugin.Run(ctx)
	default:
		return fmt.Errorf("unknown built-in plugin runtime %q", args[0])
	}
}
