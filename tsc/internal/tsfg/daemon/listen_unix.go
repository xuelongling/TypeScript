// SPDX-License-Identifier: Apache-2.0
// Unix domain socket local IPC listener for `--serve-native --listen=<socket-path>`.
//go:build !windows

package daemon

import (
	"net"
	"os"
)

func listenLocalIPC(addr string) (net.Listener, func(), error) {
	_ = os.Remove(addr)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, nil, err
	}
	return ln, func() {
		_ = ln.Close()
		_ = os.Remove(addr)
	}, nil
}
