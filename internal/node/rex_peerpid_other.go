//go:build !darwin

package node

import (
	"errors"
	"net"
)

func checkRexAppPeer(_ net.Conn) error {
	return errors.New("daemon-hosted Rex desktop app socket is only supported on macOS")
}
