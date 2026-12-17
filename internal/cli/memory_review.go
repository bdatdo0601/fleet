package cli

import (
	"cmp"
	"flag"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/memory"
)

func cmdMemoryReview(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory review", flag.ContinueOnError)
	all := fs.Bool("all", false, "include approved and rejected proposals")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: fleet memory review [ID] [--all]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		id, err := strconv.ParseInt(pos[0], 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("invalid proposal id %q", pos[0])
		}
		var resp struct {
			Proposal memory.Proposal `json:"proposal"`
		}
		if err := client.Call(api, http.MethodGet, "/v1/memory/proposals?id="+strconv.FormatInt(id, 10), nil, 15*time.Second, nil, &resp); err != nil {
			return err
		}
		p := resp.Proposal
		cio.printf("id:       #%d\naction:   %s\ntarget:   %s/%s\nkind:     %s\ntier:     %s\nstatus:   %s\nmodel:    %s\ncreated:  %s\nreason:   %s\nsummary:  %s\n\n%s\n",
			p.ID, p.Action, p.TargetScope, p.TargetKey, p.Kind, p.Tier, p.Status, cmp.Or(p.Model, "-"), p.CreatedAt, p.Reason, p.Summary, p.Body)
		return nil
	}
	qs := "?status=pending"
	if *all {
		qs = ""
	}
	var resp struct {
		Proposals []memory.Proposal `json:"proposals"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/memory/proposals"+qs, nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if len(resp.Proposals) == 0 {
		cio.printf("no pending proposals\n")
		return nil
	}
	rows := [][]string{{"ID", "ACTION", "TARGET", "TIER", "STATUS", "REASON", "SUMMARY"}}
	for _, p := range resp.Proposals {
		rows = append(rows, []string{
			strconv.FormatInt(p.ID, 10), p.Action, p.TargetScope + "/" + p.TargetKey,
			p.Tier, p.Status, memory.TruncateRunes(p.Reason, 32), memory.TruncateRunes(p.Summary, 48),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func fetchPendingProposalIDs(api string) ([]int64, error) {
	var resp struct {
		Proposals []memory.Proposal `json:"proposals"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/memory/proposals?status=pending&limit=200", nil, 15*time.Second, nil, &resp); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(resp.Proposals))
	for _, p := range resp.Proposals {
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	return ids, nil
}

func cmdMemoryResolve(args []string, decision string, cio *IO) error {
	fs := flag.NewFlagSet("memory "+decision, flag.ContinueOnError)
	all := fs.Bool("all", false, "resolve all pending proposals")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if (*all && len(pos) > 0) || (!*all && len(pos) == 0) {
		return fmt.Errorf("usage: fleet memory %s [--all | ID ...]", decision)
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var ids []int64
	if *all {
		if ids, err = fetchPendingProposalIDs(api); err != nil {
			return err
		}
		if len(ids) == 0 {
			cio.printf("no pending proposals\n")
			return nil
		}
	} else {
		ids = make([]int64, 0, len(pos))
		for _, raw := range pos {
			id, pErr := strconv.ParseInt(raw, 10, 64)
			if pErr != nil || id <= 0 {
				return fmt.Errorf("invalid proposal id %q", raw)
			}
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		var resp struct {
			Proposal memory.Proposal `json:"proposal"`
			Memory   *memory.Item    `json:"memory"`
		}
		if err := client.Call(api, http.MethodPost, "/v1/memory/proposals/resolve", map[string]any{
			"id": id, "decision": decision,
		}, 15*time.Second, nil, &resp); err != nil {
			return err
		}
		if resp.Memory != nil {
			cio.printf("%s #%d -> %s/%s (rev=%d)\n", resp.Proposal.Status, resp.Proposal.ID, resp.Memory.Scope, resp.Memory.Key, resp.Memory.Revision)
		} else {
			cio.printf("%s #%d\n", resp.Proposal.Status, resp.Proposal.ID)
		}
	}
	return nil
}
