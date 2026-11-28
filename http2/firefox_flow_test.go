package http2

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	http "github.com/bogdanfinn/fhttp"
)

// A stalled application reader must not hold connection credit belonging to
// other streams. Stream credit still bounds that unread response's buffer.
func TestFirefoxConnectionCreditBeforeBodyRead(t *testing.T) {
	ct := newClientTester(t)
	ct.tr.Settings = map[SettingID]uint32{SettingInitialWindowSize: 131072}
	ct.tr.SettingsOrder = []SettingID{SettingInitialWindowSize}
	ct.tr.ConnectionFlow = (12 << 20) - 65535
	credited := make(chan struct{})
	ct.client = func() error {
		req, _ := http.NewRequest("GET", "https://dummy.tld/", nil)
		req.HTTP2StreamWindow = 12 << 20
		req.UseFirefoxFlowControl = true
		resp, err := ct.tr.RoundTrip(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		select {
		case <-credited:
		case <-time.After(5 * time.Second):
			return fmt.Errorf("connection credit depends on application reads")
		}
		n, err := io.Copy(io.Discard, resp.Body)
		if err != nil || n != 4<<20 {
			return fmt.Errorf("body = %d bytes, %v; want 4 MiB", n, err)
		}
		return nil
	}
	ct.server = func() error {
		defer close(credited)
		ct.greet()
		headers, err := streamWindowHeaders(ct)
		if err != nil {
			return err
		}
		frame, err := ct.readNonSettingsFrame()
		if err != nil {
			return err
		}
		grant, ok := frame.(*WindowUpdateFrame)
		if !ok || grant.StreamID != headers.StreamID || grant.Increment != (12<<20)-131072 {
			return fmt.Errorf("initial stream grant = %v", frame)
		}
		if err := ct.fr.WriteHeaders(HeadersFrameParam{StreamID: headers.StreamID, EndHeaders: true, BlockFragment: []byte{0x88}}); err != nil {
			return err
		}
		chunk := make([]byte, 16384)
		for sent := 0; sent < 4<<20; sent += len(chunk) {
			if err := ct.fr.WriteData(headers.StreamID, false, chunk); err != nil {
				return err
			}
		}
		frame, err = firefoxFlowFrame(ct)
		if err != nil {
			return fmt.Errorf("no connection credit after receiving 4 MiB: %w", err)
		}
		update, ok := frame.(*WindowUpdateFrame)
		if !ok || update.StreamID != 0 || update.Increment != 4<<20 {
			return fmt.Errorf("received credit = %v; want connection +4 MiB", frame)
		}
		return ct.fr.WriteData(headers.StreamID, true, nil)
	}
	ct.run()
}

func firefoxFlowFrame(ct *clientTester) (Frame, error) {
	for {
		f, err := ct.readFrame()
		if err != nil {
			return nil, err
		}
		if _, ok := f.(*SettingsFrame); !ok {
			return f, nil
		}
	}
}

func firefoxFlowHarness() (*ClientConn, *clientStream, *bytes.Buffer) {
	output := new(bytes.Buffer)
	cc := &ClientConn{
		firefoxFlow: true, flowPolicySet: true,
		connFlow: (12 << 20) - 65535, streamFlow: 131072,
		nextStreamID: 1, streams: make(map[uint32]*clientStream),
	}
	cc.cond = sync.NewCond(&cc.mu)
	cc.inflow.add(12 << 20)
	cc.bw = bufio.NewWriter(output)
	cc.fr = NewFramer(cc.bw, nil)
	cs := cc.newStream()
	cs.inflowWindow = 12 << 20
	cs.inflow.add((12 << 20) - 131072)
	cs.firstByte = true
	cs.req, _ = http.NewRequest("GET", "https://dummy.tld/", nil)
	cs.bufPipe.b = new(bytes.Buffer)
	return cc, cs, output
}

func TestFirefoxStreamCreditBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name               string
		received, buffered int
		ended, reset       bool
		want               uint32
	}{
		{name: "below minimum", received: (4 << 20) - 1},
		{name: "minimum", received: 4 << 20, want: 4 << 20},
		{name: "unread bytes", received: 8 << 20, buffered: (4 << 20) + 1},
		{name: "consumed only", received: 8 << 20, buffered: 4 << 20, want: 4 << 20},
		{name: "above emergency", received: (12 << 20) - (96 << 10) - 1, buffered: (11 << 20) - (96 << 10) - 1},
		{name: "emergency", received: (12 << 20) - (96 << 10), buffered: (11 << 20) - (96 << 10), want: 1 << 20},
		{name: "entire buffer unread", received: 12 << 20, buffered: 12 << 20},
		{name: "ended", received: 4 << 20, ended: true},
		{name: "reset", received: 4 << 20, reset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cc, cs, output := firefoxFlowHarness()
			cs.inflow.n -= int32(tc.received)
			cs.bufPipe.b = bytes.NewBuffer(make([]byte, tc.buffered))
			cs.gotEndStream, cs.didReset = tc.ended, tc.reset
			cc.mu.Lock()
			err := cc.writeFirefoxCreditLocked(cs, false)
			cc.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if output.Len() != 0 {
					t.Fatalf("unexpected credit: %x", output.Bytes())
				}
				return
			}
			frame, err := NewFramer(nil, output).ReadFrame()
			update, ok := frame.(*WindowUpdateFrame)
			if err != nil || !ok || update.StreamID != cs.ID || update.Increment != tc.want || output.Len() != 0 {
				t.Fatalf("credit = %v, %v; want stream +%d only", frame, err, tc.want)
			}
		})
	}
}

func TestFirefoxPaddedAndCancelledDataCredit(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprint("cancelled=", cancelled), func(t *testing.T) {
			cc, cs, output := firefoxFlowHarness()
			if cancelled {
				cc.forgetStreamID(cs.ID)
			}
			var wire bytes.Buffer
			// Padding consumes flow credit but does not occupy the body buffer.
			if err := NewFramer(&wire, nil).WriteDataPadded(cs.ID, false, make([]byte, 16368), make([]byte, 15)); err != nil {
				t.Fatal(err)
			}
			frame, err := NewFramer(nil, &wire).ReadFrame()
			if err != nil {
				t.Fatal(err)
			}
			rl := clientConnReadLoop{cc: cc}
			for range 256 {
				if err := rl.processData(frame.(*DataFrame)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := NewFramer(nil, output).ReadFrame()
			update, ok := got.(*WindowUpdateFrame)
			if err != nil || !ok || update.StreamID != 0 || update.Increment != 4<<20 || output.Len() != 0 {
				t.Fatalf("padded credit = %v, %v; want connection +4 MiB only", got, err)
			}
			if cc.inflow.n != 12<<20 {
				t.Fatalf("connection credit drifted: %d", cc.inflow.n)
			}
			wantBuffered := 16368 * 256
			if cancelled {
				wantBuffered = 0
			}
			if cs.bufPipe.Len() != wantBuffered {
				t.Fatalf("buffered=%d, want %d", cs.bufPipe.Len(), wantBuffered)
			}
		})
	}
}

func TestFirefoxRejectsMixedConnectionPolicy(t *testing.T) {
	for _, initial := range []bool{false, true} {
		t.Run(fmt.Sprint("initial=", initial), func(t *testing.T) {
			ct := newClientTester(t)
			ct.client = func() error {
				for i, policy := range []bool{initial, !initial, initial} {
					body := &streamWindowBody{Reader: strings.NewReader("")}
					req, _ := http.NewRequest("GET", "https://dummy.tld/", nil)
					if i == 1 {
						req.Body = body
					}
					req.UseFirefoxFlowControl = policy
					resp, err := ct.tr.RoundTrip(req)
					if i == 1 {
						if err == nil || resp != nil || !body.closed {
							return fmt.Errorf("mixed policy accepted or body not closed: %v", err)
						}
						continue
					}
					if err != nil {
						return err
					}
					resp.Body.Close()
				}
				return nil
			}
			ct.server = func() error {
				ct.greet()
				for _, id := range []uint32{1, 3} {
					headers, err := streamWindowHeaders(ct)
					if err != nil {
						return err
					}
					if headers.StreamID != id {
						return fmt.Errorf("mixed request opened stream %d", headers.StreamID)
					}
					if err := ct.fr.WriteHeaders(HeadersFrameParam{StreamID: id, EndHeaders: true, EndStream: true, BlockFragment: []byte{0x88}}); err != nil {
						return err
					}
				}
				return nil
			}
			ct.run()
		})
	}
}
