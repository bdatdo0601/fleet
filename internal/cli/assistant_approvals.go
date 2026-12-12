package cli

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
)

func cmdAssistantApprovals(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant approvals", flag.ContinueOnError)
	status := fs.String("status", "pending", "filter status")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out struct {
		Approvals []assistant.Approval `json:"approvals"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/approvals?status="+url.QueryEscape(*status), nil, 15*time.Second, nil, &out); err != nil {
		return err
	}
	if len(out.Approvals) == 0 {
		cio.printf("no approvals (%s)\n", *status)
		return nil
	}
	for _, a := range out.Approvals {
		extra := ""
		if a.UntrustedTurn && len(a.UntrustedEvents) > 0 {
			extra = " [untrusted: " + assistant.FormatUntrustedEventRefs(a.UntrustedEvents) + "]"
		}
		cio.printf("%s  %-8s  %-14s  #%s  %s%s\n", a.ID, a.Status, a.ToolName, a.ChannelID, a.Summary, extra)
	}
	return nil
}

func cmdAssistantDecide(args []string, approve bool, cio *IO) error {
	fs := flag.NewFlagSet("assistant decide", flag.ContinueOnError)
	note := fs.String("note", "", "optional decision note")
	scope := fs.String("scope", "", "approval scope for frontier escalations (once|topic)")
	trustEvent := fs.Bool("trust-event", false, "also trust the untrusted event that triggered this approval")
	trustEventScope := fs.String("trust-event-scope", "", "trust rule scope when --trust-event is set (actor|category)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet assistant approve|deny [--note NOTE] [--scope once|topic] [--trust-event] [--trust-event-scope actor|category] ID")
	}
	if *trustEvent && !approve {
		return errors.New("--trust-event cannot be combined with deny")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	dec := "deny"
	if approve {
		dec = "approve"
	}
	reqBody := map[string]any{
		"decision": dec,
		"scope":    *scope,
		"note":     *note,
	}
	if *trustEvent {
		reqBody["trust_event"] = true
		if ts := strings.TrimSpace(*trustEventScope); ts != "" {
			reqBody["trust_event_scope"] = ts
		}
	}
	var out struct {
		Approval     assistant.Approval         `json:"approval"`
		TrustedRules []assistant.EventTrustRule `json:"trusted_rules"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/approvals/"+url.PathEscape(pos[0])+"/decide", reqBody, 15*time.Second, nil, &out); err != nil {
		return err
	}
	cio.printf("%s -> %s\n", out.Approval.ID, out.Approval.Status)
	for _, r := range out.TrustedRules {
		if r.Actor != "" {
			cio.printf("trusted event: %s · %s (actor: %s)\n", r.Source, r.Type, r.Actor)
		} else {
			cio.printf("trusted event: %s · %s\n", r.Source, r.Type)
		}
	}
	return nil
}
