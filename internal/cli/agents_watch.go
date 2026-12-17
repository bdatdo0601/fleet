package cli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
)

func cmdAgentsWatches(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents watches", flag.ContinueOnError)
	target := fs.String("target", "", "filter by target")
	sessionFlag := fs.String("session", "", "filter by watcher session")
	assistantOnly := fs.Bool("assistant", false, "show assistant watches")
	all := fs.Bool("all", false, "show all watches")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents watches [--target TARGET] [--session SID] [--assistant] [--all] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *target != "" {
		q.Set("target", *target)
	}
	if *assistantOnly {
		q.Set("watcher", "assistant")
	} else if !*all && *sessionFlag != "" {
		q.Set("watcher", *sessionFlag)
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var res struct {
		Watches []agents.Watch `json:"watches"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/sessions/watches"+qs, nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	if len(res.Watches) == 0 {
		cio.printf("no active watches\n")
		return nil
	}
	rows := [][]string{{"ID", "WATCHER", "TARGET", "EVENTS", "ONCE"}}
	for _, w := range res.Watches {
		tDesc := cmp.Or(w.TargetSession, strings.TrimPrefix(w.TargetDevice+"/"+w.TargetName, "/"))
		rows = append(rows, []string{
			w.ID, cmp.Or(w.WatcherSession, w.WatcherDevice, "-"), tDesc,
			strings.Join(w.Events, ","), fmt.Sprintf("%v", w.Once),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdAgentsUnwatch(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents unwatch", flag.ContinueOnError)
	sessionFlag := fs.String("session", "", "watcher session ID")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents unwatch WATCH_ID_OR_TARGET [--session SID] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *sessionFlag != "" {
		q.Set("watcher", *sessionFlag)
	}
	var res map[string]any
	idOrTarget := pos[0]
	u := "/v1/sessions/watches/" + url.PathEscape(idOrTarget)
	if !strings.HasPrefix(idOrTarget, "w-") {
		q.Set("target", idOrTarget)
		u = "/v1/sessions/watches/by-target"
	}
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	if err := client.Call(api, http.MethodDelete, u, nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("deleted=%v\n", res["deleted"])
	return nil
}

func cmdAgentsWatch(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "ls", "list":
			return cmdAgentsWatches(args[1:], cio)
		case "rm", "delete":
			return cmdAgentsUnwatch(args[1:], cio)
		}
	}
	fs := flag.NewFlagSet("agents watch", flag.ContinueOnError)
	sessionFlag := fs.String("session", "", "watcher session ID")
	onFlag := fs.String("on", "", "comma-separated events to watch")
	onceFlag := fs.Bool("once", false, "trigger only once")
	waitFlag := fs.Bool("wait", false, "block synchronously until matching state transition")
	includeCur := fs.Bool("include-current", false, "for --wait, match immediately if current state matches")
	timeoutSec := fs.Float64("timeout", 55.0, "for --wait, timeout in seconds")
	deviceFlag := fs.String("device", "", "target device for pending watch")
	pendingFlag := fs.Bool("pending", false, "allow pending session not yet online")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents watch TARGET [flags]")
	}
	var events []string
	if *onFlag != "" {
		events = strings.Split(*onFlag, ",")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if *waitFlag {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var res agents.WatchWaitResult
		httpTimeout := time.Duration(max(*timeoutSec+10.0, 15.0) * float64(time.Second))
		if err := client.CallContext(ctx, api, http.MethodPost, "/v1/sessions/watches/wait", map[string]any{
			"target":          pos[0],
			"target_device":   *deviceFlag,
			"events":          events,
			"timeout":         *timeoutSec,
			"include_current": *includeCur,
			"allow_pending":   *pendingFlag,
		}, httpTimeout, nil, &res); err != nil {
			return err
		}
		if *jsonOut {
			return writeJSONOut(cio.Stdout, res)
		}
		if res.TimedOut || res.Event == nil {
			cio.printf("timed out waiting for %s\n", pos[0])
			return nil
		}
		cio.printf("%s -> %s (%s)\n", res.Event.SessionID, res.Event.NewState, cmp.Or(res.Event.LastAssistant, res.Event.Summary, "-"))
		return nil
	}
	w, err := registerAgentWatch(api, *sessionFlag, pos[0], *deviceFlag, "", events, *onceFlag, *pendingFlag)
	if err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, map[string]any{"watch": w})
	}
	tDesc := cmp.Or(w.TargetSession, strings.TrimPrefix(w.TargetDevice+"/"+w.TargetName, "/"))
	cio.printf("watching %s -> %s (id=%s events=%s once=%v)\n", tDesc, w.WatcherSession, w.ID, strings.Join(w.Events, ","), w.Once)
	return nil
}
