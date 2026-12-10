// SPDX-License-Identifier: Apache-2.0
// Windows local named-pipe IPC listener for `--serve-native --listen=\\.\pipe\...`.
//go:build windows

package daemon

import (
	"fmt"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"
)

func listenLocalIPC(addr string) (net.Listener, func(), error) {
	if !strings.HasPrefix(addr, `\\.\pipe\`) {
		return nil, nil, fmt.Errorf("windows local IPC address must start with \\\\.\\pipe\\, got %q", addr)
	}
	ln, err := winio.ListenPipe(addr, &winio.PipeConfig{
		InputBufferSize:  64 * 1024,
		OutputBufferSize: 64 * 1024,
	})
	if err != nil {
		return nil, nil, err
	}
	return ln, func() { _ = ln.Close() }, nil
}
