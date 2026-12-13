package cli

import (
	"context"
	"time"

	"github.com/bdatdo0601/fleet/internal/session"
)

const sessionProviderSyncTimeout = 10 * time.Minute

func syncSessionProviders(cio *IO, stamp string) {
	syncSessionProvidersWithOpts(cio, stamp, session.ProviderUpdateOpts{})
}

func syncSessionProvidersWithOpts(cio *IO, stamp string, opts session.ProviderUpdateOpts) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionProviderSyncTimeout)
	defer cancel()
	results, err := session.SyncProviderUpdates(ctx, opts)
	if err != nil {
		cio.printf("%s session provider update warning: %v\n", stamp, err)
		return
	}
	for _, r := range results {
		if r.Err != nil {
			cio.printf("%s session provider %s update warning: %v\n", stamp, r.Name, r.Err)
			continue
		}
		if r.SkippedReason != "" {
			if r.LogSkipped {
				cio.printf("%s skipped session provider %s: %s\n", stamp, r.Name, r.SkippedReason)
			}
			continue
		}
		if !r.Updated {
			continue
		}
		if r.OldVersion != "" && r.NewVersion != "" {
			cio.printf("%s updated session provider %s (%s -> %s)\n", stamp, r.Name, r.OldVersion, r.NewVersion)
		} else {
			cio.printf("%s updated session provider %s\n", stamp, r.Name)
		}
	}
}
