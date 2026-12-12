//go:build !darwin && !linux

package telemetry

import (
	"context"
	"runtime"
	"time"
)

func collectOSMetrics(
	_ context.Context,
	_ func(ctx context.Context, name string, args ...string) (string, error),
	_ time.Time,
) (osMetricsSnapshot, error) {
	return osMetricsSnapshot{
		CPUCores: max(runtime.NumCPU(), 1),
	}, nil
}
