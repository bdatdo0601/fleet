//go:build !darwin

package cli

import (
	"errors"
	"net"
)

func getUnixPeerPID(_ net.Conn) (int, error) {
	return 0, errors.New("LOCAL_PEERPID verification is only supported on darwin")
}

func extractPeerExePathDarwin(_ int) (string, error) {
	return "", errors.New("peer executable path inspection is only supported on darwin")
}
