//go:build linux

package telemetry

import "testing"

func TestParseLinuxProcNetDev(t *testing.T) {
	raw := `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:   10000       1    0    0    0     0          0         0    10000       1    0    0    0     0       0          0
  eth0:  500000      50    0    0    0     0          0         0   200000      40    0    0    0     0       0          0
nebula1:  30000      10    0    0    0     0          0         0    15000      10    0    0    0     0       0          0`

	rx, tx, meshRx, meshTx := parseLinuxProcNetDev(raw)
	if rx != 530000 || tx != 215000 {
		t.Fatalf("got rx=%d tx=%d, want 530000/215000", rx, tx)
	}
	if meshRx != 30000 || meshTx != 15000 {
		t.Fatalf("got meshRx=%d meshTx=%d, want 30000/15000", meshRx, meshTx)
	}
}
