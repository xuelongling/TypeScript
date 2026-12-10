// SPDX-License-Identifier: Apache-2.0
// Fixed 16-byte little-endian TSFGIPC1 binary frame codec with 128 MiB bounded streaming discard.
package daemon

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

const (
	// FrameMagic is the 8-byte ASCII magic header for TSFGIPC1 frames.
	FrameMagic = "TSFGIPC1"
	// FrameHeaderSize is the fixed 16-byte little-endian TSFGIPC1 header size.
	FrameHeaderSize = 16
	// MaxFramePayloadBytes caps single-frame payload memory at 128 MiB.
	MaxFramePayloadBytes uint32 = 128 * 1024 * 1024

	OpCompileHirBin   uint16 = 1
	OpCompileHirJson  uint16 = 2
	OpInvalidatePaths uint16 = 3
	OpPing            uint16 = 4
	OpShutdown        uint16 = 5

	FlagEmitTimings        uint16 = 1 << 0
	FlagIncludeModuleGraph uint16 = 1 << 1
	FlagStrictColdVerify   uint16 = 1 << 2
	// FlagError indicates the response frame payload is a UTF-8 JSON error Response (`r01-d-input`, etc.).
	FlagError uint16 = 1 << 15
)

var (
	ErrInvalidMagic   = errors.New("invalid TSFGIPC1 frame magic")
	ErrTruncatedFrame = errors.New("truncated TSFGIPC1 frame")
	ErrFrameTooLarge  = errors.New("TSFGIPC1 frame payload exceeds 128 MiB limit")
)

// Frame represents one decoded TSFGIPC1 binary frame.
type Frame struct {
	Op      uint16
	Flags   uint16
	Payload []byte
}

// ReadFrame reads a single TSFGIPC1 frame from r.
// Returns io.EOF only when zero bytes remain before a frame boundary.
// When payload_len exceeds MaxFramePayloadBytes, ReadFrame stream-discards the oversized body
// without allocating RAM and returns ErrFrameTooLarge alongside the decoded Op/Flags.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [FrameHeaderSize]byte
	n, err := io.ReadFull(r, hdr[:])
	if err != nil {
		if errors.Is(err, io.EOF) && n == 0 {
			return Frame{}, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return Frame{}, fmt.Errorf("%w: got %d header bytes", ErrTruncatedFrame, n)
		}
		return Frame{}, err
	}
	if string(hdr[0:8]) != FrameMagic {
		return Frame{}, fmt.Errorf("%w: %q", ErrInvalidMagic, string(hdr[0:8]))
	}
	op := binary.LittleEndian.Uint16(hdr[8:10])
	flags := binary.LittleEndian.Uint16(hdr[10:12])
	payloadLen := binary.LittleEndian.Uint32(hdr[12:16])

	if payloadLen > MaxFramePayloadBytes {
		// Stream-discard the oversized payload without heap growth so the stream stays synchronized.
		if _, dErr := io.CopyN(io.Discard, r, int64(payloadLen)); dErr != nil {
			if errors.Is(dErr, io.EOF) || errors.Is(dErr, io.ErrUnexpectedEOF) {
				return Frame{Op: op, Flags: flags}, fmt.Errorf("%w (truncated during discard)", ErrFrameTooLarge)
			}
			return Frame{Op: op, Flags: flags}, dErr
		}
		return Frame{Op: op, Flags: flags}, fmt.Errorf("%w: %d bytes > %d bytes", ErrFrameTooLarge, payloadLen, MaxFramePayloadBytes)
	}

	var payload []byte
	if payloadLen > 0 {
		payload = make([]byte, payloadLen)
		if _, err := io.ReadFull(r, payload); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return Frame{Op: op, Flags: flags}, fmt.Errorf("%w: incomplete payload", ErrTruncatedFrame)
			}
			return Frame{Op: op, Flags: flags}, err
		}
	}
	return Frame{
		Op:      op,
		Flags:   flags,
		Payload: payload,
	}, nil
}

// WriteFrame writes a single TSFGIPC1 frame to w and flushes if w is a *bufio.Writer.
func WriteFrame(w io.Writer, op uint16, flags uint16, payload []byte) error {
	if uint64(len(payload)) > uint64(MaxFramePayloadBytes) {
		return fmt.Errorf("%w: response payload %d bytes", ErrFrameTooLarge, len(payload))
	}
	var hdr [FrameHeaderSize]byte
	copy(hdr[0:8], FrameMagic)
	binary.LittleEndian.PutUint16(hdr[8:10], op)
	binary.LittleEndian.PutUint16(hdr[10:12], flags)
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(len(payload)))
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if err := writeAll(w, payload); err != nil {
			return err
		}
	}
	if bw, ok := w.(*bufio.Writer); ok {
		return bw.Flush()
	}
	return nil
}

// WriteErrorFrame encodes a structured tsfg diagnostic error response with FlagError set.
func WriteErrorFrame(w io.Writer, op uint16, code, ruleID, phase, message string) error {
	resp := schema.Response{
		Status: "error",
		Diagnostics: []schema.Diagnostic{{
			Code:     code,
			RuleID:   ruleID,
			Phase:    phase,
			Severity: "error",
			Message:  message,
		}},
	}
	encoded, err := json.Marshal(resp, json.Deterministic(true))
	if err != nil {
		return err
	}
	return WriteFrame(w, op, FlagError, encoded)
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
