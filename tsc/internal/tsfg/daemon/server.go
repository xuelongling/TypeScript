// SPDX-License-Identifier: Apache-2.0
// Persistent `--serve-native` TSFGIPC1 binary-framed daemon server loop (stdio and local IPC listener).
package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"

	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/binhir"
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

// BinHirEncoder encodes a schema.Response into TSFGHIR2 binary bytes (wired by N4).
type BinHirEncoder func(resp schema.Response) ([]byte, error)

// Server handles TSFGIPC1 framed requests over stdio pipes or local IPC sockets/named pipes.
type Server struct {
	Engine        *Engine
	BinHirEncoder BinHirEncoder
}

// NewServer constructs a native daemon Server backed by the process-default Engine and TSFGHIR2 encoder.
func NewServer() *Server {
	return &Server{
		Engine:        NewEngine(),
		BinHirEncoder: binhir.EncodeResponse,
	}
}

// RunHirBinV2 runs the one-shot `--tsfg-hir-bin-v2` CLI mode: reads a JSON CompileRequest (or schema.Request)
// from input, compiles via the unified cached engine, and writes raw TSFGHIR2 binary bytes to output.
func RunHirBinV2(ctx context.Context, input io.Reader, output io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(input, int64(hir.MaxHirRequestBytes)+1))
	if err != nil {
		return writeBinHirError(output, "r01-d-input", "r01-input-boundary", "input", fmt.Sprintf("failed to read stdin: %v", err))
	}
	if len(raw) > hir.MaxHirRequestBytes {
		return writeBinHirError(output, "r01-d-input", "r01-input-boundary", "input", fmt.Sprintf("request exceeds maximum size of %d bytes", hir.MaxHirRequestBytes))
	}
	var req CompileRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return writeBinHirError(output, "r01-d-input", "r01-input-boundary", "input", fmt.Sprintf("invalid JSON request: %v", err))
	}
	eng := NewEngine()
	resp := eng.CompileUnified(ctx, req, 0)
	encoded, err := binhir.EncodeResponse(schema.Response{
		Status:      resp.Status,
		Program:     resp.Program,
		Diagnostics: resp.Diagnostics,
	})
	if err != nil {
		return err
	}
	return writeAll(output, encoded)
}

func writeBinHirError(output io.Writer, code, ruleID, phase, message string) error {
	encoded, err := binhir.EncodeResponse(schema.Response{
		Status: "error",
		Diagnostics: []schema.Diagnostic{{
			Code:     code,
			RuleID:   ruleID,
			Phase:    phase,
			Severity: "error",
			Message:  message,
		}},
	})
	if err != nil {
		return err
	}
	return writeAll(output, encoded)
}

// RunServeNative runs `--serve-native` over stdio (`listenAddr == ""`) or a local pipe/socket (`listenAddr != ""`).
func RunServeNative(ctx context.Context, listenAddr string, input io.Reader, output io.Writer) error {
	srv := NewServer()
	if listenAddr != "" {
		return srv.ServeListen(ctx, listenAddr)
	}
	return srv.ServeStream(ctx, input, output)
}

// ServeStream processes framed TSFGIPC1 requests sequentially on one full-duplex stream until EOF, Shutdown, or ctx cancellation.
func (s *Server) ServeStream(ctx context.Context, input io.Reader, output io.Writer) error {
	_, err := s.serveStreamInternal(ctx, input, output)
	return err
}

func (s *Server) serveStreamInternal(ctx context.Context, input io.Reader, output io.Writer) (shutdownRequested bool, err error) {
	if s.Engine == nil {
		s.Engine = NewEngine()
	}
	br := bufio.NewReaderSize(input, 64*1024)
	bw := bufio.NewWriterSize(output, 64*1024)

	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		frame, rErr := ReadFrame(br)
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return false, nil
			}
			if errors.Is(rErr, ErrFrameTooLarge) {
				if wErr := WriteErrorFrame(bw, frame.Op, "r01-d-input", "r01-input-boundary", "input", rErr.Error()); wErr != nil {
					return false, wErr
				}
				continue
			}
			// Invalid magic or truncated frame breaks stream synchronization; report error frame and close cleanly.
			_ = WriteErrorFrame(bw, frame.Op, "r01-d-input", "r01-input-boundary", "input", rErr.Error())
			return false, nil
		}

		switch frame.Op {
		case OpCompileHirJson:
			var req CompileRequest
			if jErr := json.Unmarshal(frame.Payload, &req); jErr != nil {
				if wErr := WriteErrorFrame(bw, OpCompileHirJson, "r01-d-input", "r01-input-boundary", "input", fmt.Sprintf("invalid JSON request: %v", jErr)); wErr != nil {
					return false, wErr
				}
				continue
			}
			resp := s.Engine.CompileUnified(ctx, req, frame.Flags)
			encoded, mErr := json.Marshal(resp, json.Deterministic(true))
			if mErr != nil {
				if wErr := WriteErrorFrame(bw, OpCompileHirJson, "r01-d-input", "r01-internal", "emit", fmt.Sprintf("failed to encode response: %v", mErr)); wErr != nil {
					return false, wErr
				}
				continue
			}
			if wErr := WriteFrame(bw, OpCompileHirJson, 0, encoded); wErr != nil {
				return false, wErr
			}

		case OpCompileHirBin:
			var req CompileRequest
			if jErr := json.Unmarshal(frame.Payload, &req); jErr != nil {
				if wErr := WriteErrorFrame(bw, OpCompileHirBin, "r01-d-input", "r01-input-boundary", "input", fmt.Sprintf("invalid JSON request: %v", jErr)); wErr != nil {
					return false, wErr
				}
				continue
			}
			if s.BinHirEncoder == nil {
				if wErr := WriteErrorFrame(bw, OpCompileHirBin, "r01-d-input", "r01-input-boundary", "input", "TSFGHIR2 binary encoder is not enabled in this build"); wErr != nil {
					return false, wErr
				}
				continue
			}
			resp := s.Engine.CompileUnified(ctx, req, frame.Flags)
			binPayload, bErr := s.BinHirEncoder(schema.Response{
				Status:      resp.Status,
				Program:     resp.Program,
				Diagnostics: resp.Diagnostics,
			})
			if bErr != nil {
				if wErr := WriteErrorFrame(bw, OpCompileHirBin, "r01-d-input", "r01-internal", "emit", fmt.Sprintf("failed to encode TSFGHIR2: %v", bErr)); wErr != nil {
					return false, wErr
				}
				continue
			}
			if wErr := WriteFrame(bw, OpCompileHirBin, 0, binPayload); wErr != nil {
				return false, wErr
			}

		case OpInvalidatePaths:
			var req InvalidateRequest
			if len(frame.Payload) > 0 {
				if jErr := json.Unmarshal(frame.Payload, &req); jErr != nil {
					if wErr := WriteErrorFrame(bw, OpInvalidatePaths, "r01-d-input", "r01-input-boundary", "input", fmt.Sprintf("invalid invalidate JSON: %v", jErr)); wErr != nil {
						return false, wErr
					}
					continue
				}
			}
			n := s.Engine.Invalidate(req)
			encoded, _ := json.Marshal(InvalidateResponse{Status: "ok", Invalidated: n}, json.Deterministic(true))
			if wErr := WriteFrame(bw, OpInvalidatePaths, 0, encoded); wErr != nil {
				return false, wErr
			}

		case OpPing:
			stats := s.Engine.ParseCache.Stats()
			encoded, _ := json.Marshal(PingResponse{
				Status:           "ok",
				Protocol:         FrameMagic,
				PID:              os.Getpid(),
				CacheEntries:     stats.Entries,
				CacheWeightBytes: stats.WeightBytes,
				CacheHits:        stats.Hits,
				CacheMisses:      stats.Misses,
			}, json.Deterministic(true))
			if wErr := WriteFrame(bw, OpPing, 0, encoded); wErr != nil {
				return false, wErr
			}

		case OpShutdown:
			encoded := []byte(`{"status":"ok"}`)
			if wErr := WriteFrame(bw, OpShutdown, 0, encoded); wErr != nil {
				return true, wErr
			}
			return true, nil

		default:
			if wErr := WriteErrorFrame(bw, frame.Op, "r01-d-input", "r01-input-boundary", "input", fmt.Sprintf("unknown TSFGIPC1 op %d", frame.Op)); wErr != nil {
				return false, wErr
			}
		}
	}
}

// ServeListen binds a local IPC endpoint (Windows named pipe or Unix domain socket) and serves concurrent clients
// cleanly until ctx is cancelled or a client sends OpShutdown, waiting for all active connections before returning.
func (s *Server) ServeListen(ctx context.Context, addr string) error {
	ln, cleanup, err := listenLocalIPC(addr)
	if err != nil {
		return err
	}
	defer cleanup()

	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		<-srvCtx.Done()
		_ = ln.Close()
	}()

	var wg sync.WaitGroup
	for {
		conn, aErr := ln.Accept()
		if aErr != nil {
			if srvCtx.Err() != nil || errors.Is(aErr, net.ErrClosed) {
				break
			}
			// Transient accept error after listener closure during shutdown.
			break
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer c.Close()
			if shutdown, _ := s.serveStreamInternal(srvCtx, c, c); shutdown {
				cancel()
			}
		}(conn)
	}
	wg.Wait()
	return nil
}
