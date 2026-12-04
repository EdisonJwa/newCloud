// Package av scans content for malware through a ClamAV clamd daemon.
//
// The INSTREAM protocol is the whole integration: open a TCP connection, say "zINSTREAM",
// stream length-prefixed chunks, end with a zero-length chunk, read one line — "stream: OK" or
// "stream: <SIGNATURE> FOUND". No library, no daemon management: a self-hosted deployment
// already has clamd or it does not, and this package talks to it when it does.
//
// The verdict is a value, not an action. What a detection means — quarantine, notify, audit —
// is the worker's decision, because that is where the transaction that makes those three
// changes atomically lives.
package av

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Verdict is the outcome of one scan.
type Verdict string

const (
	// Clean means the scanner saw the whole stream and found nothing.
	Clean Verdict = "clean"
	// Infected carries the signature the scanner named.
	Infected Verdict = "infected"
)

// ErrScannerUnavailable wraps every transport failure: a daemon that is down, a
// connection that dropped mid-stream, a response that is not the protocol. Callers treat it as
// "could not scan", which is a different decision from "scanned and clean" — conflating the
// two is how a broken daemon silently becomes an allow-all.
var ErrScannerUnavailable = errors.New("av: scanner unavailable")

// ErrStreamTooLarge says the daemon refused the stream because it exceeds its StreamMaxLength.
// It is a distinct outcome from ErrScannerUnavailable: retrying the same bytes will fail the same
// way, and calling it "unavailable" would put the job in an endless backoff while the file sits
// unscanned. The worker records it as skipped, never as clean.
var ErrStreamTooLarge = errors.New("av: stream exceeds the scanner's size limit")

// Scanner scans one stream. The worker's job handler is written against this interface, so a
// test speaks the verdicts without a daemon.
type Scanner interface {
	Scan(ctx context.Context, r io.Reader) (Verdict, string, error)
}

// Clamd is a clamd client over TCP.
type Clamd struct {
	addr    string
	timeout time.Duration
}

// NewClamd builds a client for host:port (default 127.0.0.1:3310 — the loopback daemon a
// self-hosted deployment runs beside the binary).
func NewClamd(addr string, timeout time.Duration) *Clamd {
	if addr == "" {
		addr = "127.0.0.1:3310"
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Clamd{addr: addr, timeout: timeout}
}

// chunkSize is the INSTREAM block. 32 KiB is clamd's documented maximum; larger must be
// split by the client, so this is a protocol constant rather than a tuning knob.
const chunkSize = 32 * 1024

// salvageTimeout bounds the read that recovers a daemon's answer after a mid-stream write
// failure. The daemon has already answered, so the bytes are in the socket buffer; this only
// stops a broken connection from holding the worker for the full scan timeout.
const salvageTimeout = 2 * time.Second

// Scan streams r to the daemon in one session and returns the verdict plus the signature
// when the verdict is Infected.
func (c *Clamd) Scan(ctx context.Context, r io.Reader) (Verdict, string, error) {
	d := &net.Dialer{Timeout: c.timeout}
	conn, err := d.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return "", "", fmt.Errorf("%w: dial %s: %v", ErrScannerUnavailable, c.addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(c.timeout))

	if _, err := conn.Write([]byte("zINSTREAM\x00")); err != nil {
		return "", "", fmt.Errorf("%w: greeting: %v", ErrScannerUnavailable, err)
	}

	if err := streamChunks(conn, r); err != nil {
		// Only a WRITE failure means the daemon may have answered and closed. A failure to read the
		// source means the daemon is still waiting for chunks, so there is no answer to recover and
		// waiting for one would just add the salvage timeout to every storage error.
		var wf *writeFailure
		if errors.As(err, &wf) {
			return salvage(conn, err)
		}
		return "", "", fmt.Errorf("%w: %v", ErrScannerUnavailable, err)
	}
	// The zero-length chunk ends the stream; the daemon answers once, on one line.
	var end [4]byte
	if _, err := conn.Write(end[:]); err != nil {
		return salvage(conn, fmt.Errorf("end marker: %v", err))
	}
	return readVerdict(conn)
}

// writeFailure marks a failure to send bytes to the daemon, as opposed to a failure to read the
// source. The difference decides whether a daemon answer may be pending.
type writeFailure struct{ err error }

func (w *writeFailure) Error() string { return w.err.Error() }
func (w *writeFailure) Unwrap() error { return w.err }

// streamChunks sends r as INSTREAM chunks. It reports transport and source failures only; the
// daemon's answer is the caller's to read.
func streamChunks(conn net.Conn, r io.Reader) error {
	buf := make([]byte, chunkSize)
	header := make([]byte, 4)
	for {
		n, rerr := io.ReadFull(r, buf)
		if n > 0 {
			binary.BigEndian.PutUint32(header, uint32(n))
			if _, err := conn.Write(header); err != nil {
				return &writeFailure{fmt.Errorf("chunk header: %v", err)}
			}
			if _, err := conn.Write(buf[:n]); err != nil {
				return &writeFailure{fmt.Errorf("chunk body: %v", err)}
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			// ErrUnexpectedEOF is the FINAL short chunk: ReadFull still delivered the n
			// bytes above, so the partial tail has been sent and the stream is done.
			return nil
		}
		if rerr != nil {
			return fmt.Errorf("read input: %v", rerr)
		}
	}
}

// salvage recovers the answer a refusing daemon already sent before the write failed.
//
// clamd answers "INSTREAM size limit exceeded. ERROR" and closes as soon as a chunk would cross
// StreamMaxLength, so the next write fails while the refusal is still unread. Reporting that as
// ErrScannerUnavailable would retry content that can never be scanned; the refusal is a definite
// outcome, so it wins over the transport error. Anything that is not a definite answer keeps the
// transport error, which the worker does retry.
func salvage(conn net.Conn, cause error) (Verdict, string, error) {
	_ = conn.SetReadDeadline(time.Now().Add(salvageTimeout))
	v, sig, perr := readVerdict(conn)
	if perr == nil || errors.Is(perr, ErrStreamTooLarge) {
		return v, sig, perr
	}
	return "", "", fmt.Errorf("%w: %v", ErrScannerUnavailable, cause)
}

// readVerdict reads the daemon's one-line answer.
//
// The greeting is "zINSTREAM", and clamd's `z` prefix selects a NUL-terminated reply
// (server-th.c sets term='\0' for that prefix). Tools and fakes often use '\n' anyway, so both
// terminators end the line; relying on the daemon closing the socket instead would turn a kept-alive
// session into a stalled read.
func readVerdict(conn net.Conn) (Verdict, string, error) {
	var line []byte
	one := make([]byte, 1)
	for {
		n, err := conn.Read(one)
		if n == 1 {
			if one[0] == 0 || one[0] == '\n' {
				break
			}
			line = append(line, one[0])
			continue
		}
		if err != nil {
			if len(line) == 0 {
				return "", "", fmt.Errorf("%w: read verdict: %v", ErrScannerUnavailable, err)
			}
			break // EOF after a full answer: accept it and parse below.
		}
	}
	return parseVerdict(string(line))
}

// parseVerdict maps clamd's one-line answers onto the two-value verdict. Anything the daemon
// says that is not one of the two known answers is an error, not a guess: "INSTREAM size limit
// exceeded" means the scan did not happen, and treating it as clean would be the allow-all
// this package exists to avoid.
func parseVerdict(line string) (Verdict, string, error) {
	s := trimSpace(line)
	switch {
	case s == "stream: OK":
		return Clean, "", nil
	case hasSuffix(s, " FOUND"):
		// A daemon that says "x FOUND" is not speaking the protocol. Slicing at the fixed
		// prefix without checking it would panic the worker on a short line — a crash caused by
		// the scanner's answer, which the scanner controls.
		if !hasPrefix(s, "stream: ") {
			return "", "", fmt.Errorf("%w: daemon said %q", ErrScannerUnavailable, s)
		}
		sig := s[len("stream: "):]
		sig = trimSpace(sig[:len(sig)-len(" FOUND")])
		return Infected, sig, nil
	case contains(s, "size limit exceeded"):
		// clamd's answer when StreamMaxLength is reached. It did NOT scan the tail; treating it
		// as clean was the defect that let an oversized file carry a signature past the scanner.
		return "", "", fmt.Errorf("%w: daemon said %q", ErrStreamTooLarge, s)
	default:
		return "", "", fmt.Errorf("%w: daemon said %q", ErrScannerUnavailable, s)
	}
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r' || s[len(s)-1] == ' ' || s[len(s)-1] == 0) {
		s = s[:len(s)-1]
	}
	for len(s) > 0 && (s[0] == ' ' || s[0] == 0) {
		s = s[1:]
	}
	return s
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
