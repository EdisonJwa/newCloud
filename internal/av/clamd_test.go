package av

// Protocol tests against a real TCP listener speaking the INSTREAM protocol, because the
// protocol framing — the z-command, the big-endian length prefix, the zero terminator — is
// exactly the part a fake interface cannot check. The listener is clamd's half of the
// conversation, not a stub of this package's own interface.

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeClamd accepts one session, reads the stream to the terminator, and answers with the
// canned verdict line.
type fakeClamd struct {
	listen net.Listener
	answer string
	got    strings.Builder
}

func newFakeClamd(t *testing.T, answer string) *fakeClamd {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeClamd{listen: l, answer: answer}
	go f.serve()
	t.Cleanup(func() { l.Close() })
	return f
}

func (f *fakeClamd) serve() {
	conn, err := f.listen.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	// Read the greeting: "zINSTREAM\0".
	head := make([]byte, 10)
	if _, err := io.ReadFull(conn, head); err != nil {
		return
	}
	// Chunks until the zero-length terminator, echoing the bytes for the test's assertions.
	for {
		var n uint32
		if err := binary.Read(conn, binary.BigEndian, &n); err != nil {
			return
		}
		if n == 0 {
			_, _ = conn.Write([]byte(f.answer))
			return
		}
		if _, err := io.CopyN(&f.got, conn, int64(n)); err != nil {
			return
		}
	}
}

func (f *fakeClamd) addr() string { return f.listen.Addr().String() }

func TestClamdStreamsTheWholeInputAndParsesClean(t *testing.T) {
	f := newFakeClamd(t, "stream: OK\n")
	c := NewClamd(f.addr(), 2*time.Second)

	verdict, sig, err := c.Scan(context.Background(), strings.NewReader(strings.Repeat("a", 100_000)))
	if err != nil {
		t.Fatal(err)
	}
	if verdict != Clean || sig != "" {
		t.Fatalf("verdict=%q sig=%q, want clean", verdict, sig)
	}
	// 100 000 bytes must arrive complete: a client that drops the tail of the final chunk
	// would scan a different file than the one the user uploaded.
	if f.got.Len() != 100_000 {
		t.Fatalf("daemon received %d bytes, want 100000", f.got.Len())
	}
}

func TestClamdParsesTheSignature(t *testing.T) {
	f := newFakeClamd(t, "stream: Win.Test.EICAR.HSTR-1 FOUND\n")
	c := NewClamd(f.addr(), 2*time.Second)

	verdict, sig, err := c.Scan(context.Background(), strings.NewReader("X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR"))
	if err != nil {
		t.Fatal(err)
	}
	if verdict != Infected || sig != "Win.Test.EICAR.HSTR-1" {
		t.Fatalf("verdict=%q sig=%q, want infected with the signature", verdict, sig)
	}
}

func TestClamdClassifiesASizeLimitAsTooLarge(t *testing.T) {
	// The daemon did not see the tail. This is its own outcome now, not "unavailable": retrying
	// the same bytes cannot succeed, and the worker records it as skipped rather than letting it
	// back off forever or - the defect this replaces - calling the prefix clean.
	f := newFakeClamd(t, "INSTREAM size limit exceeded. ERROR\n")
	c := NewClamd(f.addr(), 2*time.Second)

	_, _, err := c.Scan(context.Background(), strings.NewReader("bytes"))
	if err == nil || !errors.Is(err, ErrStreamTooLarge) {
		t.Fatalf("a size-limit refusal became %v, want ErrStreamTooLarge", err)
	}
}

func TestClamdRefusesToGuessAnUnknownAnswer(t *testing.T) {
	f := newFakeClamd(t, "stream: something new\n")
	c := NewClamd(f.addr(), 2*time.Second)

	_, _, err := c.Scan(context.Background(), strings.NewReader("bytes"))
	if err == nil || !strings.Contains(err.Error(), "scanner unavailable") {
		t.Fatalf("a daemon refusal became %v; it must be an error, never a clean verdict", err)
	}
}

// answeringClamd writes one answer and then closes, without reading anything the client still has
// in flight. This is the recoverable half of the mid-stream refusal: the answer is on the wire
// before the hang-up.
type answeringClamd struct {
	listen net.Listener
	answer string
	got    chan struct{}
}

func newAnsweringClamd(t *testing.T, answer string) *answeringClamd {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &answeringClamd{listen: l, answer: answer, got: make(chan struct{})}
	go func() {
		conn, aerr := l.Accept()
		if aerr != nil {
			return
		}
		defer conn.Close()
		if _, rerr := conn.Write([]byte(f.answer)); rerr != nil {
			return
		}
		close(f.got)
		// Give the client a moment to read before the FIN, so this models "answered, then hung up"
		// rather than "hung up and the answer was lost to a reset".
		time.Sleep(50 * time.Millisecond)
	}()
	t.Cleanup(func() { l.Close() })
	return f
}

func (f *answeringClamd) addr() string { return f.listen.Addr().String() }

// TestSalvageRecoversARefusalAfterAWriteFailure is the regression for a real defect: clamd answers
// "INSTREAM size limit exceeded." and hangs up as soon as a chunk would cross StreamMaxLength, so
// the client's next write fails. That failure used to become ErrScannerUnavailable — a retryable
// verdict for content no retry can ever scan. The answer already on the wire must win.
func TestSalvageRecoversARefusalAfterAWriteFailure(t *testing.T) {
	f := newAnsweringClamd(t, "INSTREAM size limit exceeded. ERROR\n")
	conn, err := net.Dial("tcp", f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-f.got

	_, _, serr := salvage(conn, errors.New("chunk body: broken pipe"))
	if !errors.Is(serr, ErrStreamTooLarge) {
		t.Fatalf("a refusal already on the wire became %v, want ErrStreamTooLarge", serr)
	}
}

// TestSalvageWithoutAnAnswerStaysRetryable: only a definite answer may override the transport
// error. A daemon that says nothing is still an outage.
func TestSalvageWithoutAnAnswerStaysRetryable(t *testing.T) {
	f := newAnsweringClamd(t, "")
	conn, err := net.Dial("tcp", f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-f.got

	_, _, serr := salvage(conn, errors.New("chunk body: broken pipe"))
	if !errors.Is(serr, ErrScannerUnavailable) {
		t.Fatalf("a silent hang-up became %v, want ErrScannerUnavailable", serr)
	}
}

func TestClamdReportsADownDaemonAsUnavailable(t *testing.T) {
	// Port 1 on loopback: nothing legitimate listens there.
	c := NewClamd("127.0.0.1:1", 500*time.Millisecond)
	_, _, err := c.Scan(context.Background(), strings.NewReader("bytes"))
	if err == nil || !strings.Contains(err.Error(), "scanner unavailable") {
		t.Fatalf("a down daemon became %v", err)
	}
}

// TestClamdAcceptsTheNULTerminatorItAskedFor: the greeting is "zINSTREAM", and clamd's `z` prefix
// selects a NUL-terminated reply (upstream server-th.c sets term='\0' for that prefix). Accepting
// only '\n' works against a daemon that closes the socket but stalls against one that does not.
func TestClamdAcceptsTheNULTerminatorItAskedFor(t *testing.T) {
	f := newFakeClamd(t, "stream: OK\x00")
	c := NewClamd(f.addr(), 2*time.Second)

	verdict, _, err := c.Scan(context.Background(), strings.NewReader("bytes"))
	if err != nil {
		t.Fatalf("a NUL-terminated reply failed: %v", err)
	}
	if verdict != Clean {
		t.Fatalf("verdict = %q, want clean", verdict)
	}
}

func TestParseVerdictToleratesLineEndings(t *testing.T) {
	v, _, err := parseVerdict("stream: OK\r\n\x00")
	if err != nil || v != Clean {
		t.Fatalf("CRLF+NUL answer: %v %v", v, err)
	}
}

func TestParseVerdictDoesNotPanicOnAShortFoundLine(t *testing.T) {
	// The daemon's reply is attacker-influenced input to this process. A line that ends in
	// " FOUND" but does not carry the "stream: " prefix used to slice past the end of the string.
	if _, _, err := parseVerdict("x FOUND\r\n"); err == nil {
		t.Fatal("a malformed FOUND line was accepted")
	}
}
