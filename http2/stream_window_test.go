package http2

import (
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	http "github.com/bogdanfinn/fhttp"
)

func TestTransportRequestStreamWindow(t *testing.T) {
	ct := newClientTester(t)
	ct.tr.Settings = map[SettingID]uint32{SettingInitialWindowSize: 131072}
	ct.tr.SettingsOrder = []SettingID{SettingInitialWindowSize}
	windows := []uint32{12582912, 0, 131072, 12582912, math.MaxInt32}
	ct.client = func() error {
		for _, window := range windows {
			req, _ := http.NewRequest("GET", "https://dummy.tld/", nil)
			req.HTTP2StreamWindow = window
			resp, err := ct.tr.RoundTrip(req)
			if err != nil {
				return err
			}
			_, err = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	ct.server = func() error {
		ct.greet()
		for _, window := range windows {
			headers, err := streamWindowHeaders(ct)
			if err != nil {
				return err
			}
			if window > 131072 {
				for {
					frame, err := ct.readFrame()
					if err != nil {
						return fmt.Errorf("missing initial stream WINDOW_UPDATE: %w", err)
					}
					if _, ok := frame.(*SettingsFrame); ok {
						continue
					}
					update, ok := frame.(*WindowUpdateFrame)
					if !ok || update.StreamID != headers.StreamID || update.Increment != window-131072 {
						return fmt.Errorf("initial stream update = %v; want stream %d +%d", frame, headers.StreamID, window-131072)
					}
					break
				}
			}
			if err := ct.fr.WriteHeaders(HeadersFrameParam{StreamID: headers.StreamID, EndHeaders: true, EndStream: true, BlockFragment: []byte{0x88}}); err != nil {
				return err
			}
		}
		return nil
	}
	ct.run()
}

// Unlike firstHeaders, this rejects an unsolicited stream update left behind by
// a request using the zero/default or already-advertised target.
func streamWindowHeaders(ct *clientTester) (*HeadersFrame, error) {
	for {
		frame, err := ct.readFrame()
		if err != nil {
			return nil, err
		}
		switch frame := frame.(type) {
		case *SettingsFrame:
			continue
		case *WindowUpdateFrame:
			if frame.StreamID == 0 {
				continue
			}
		case *HeadersFrame:
			return frame, nil
		}
		return nil, fmt.Errorf("unexpected frame before request HEADERS: %v", frame)
	}
}

type streamWindowBody struct {
	*strings.Reader
	closed bool
}

func (b *streamWindowBody) Close() error { b.closed = true; return nil }

func TestTransportRejectsInvalidRequestStreamWindow(t *testing.T) {
	ct := newClientTester(t)
	ct.tr.Settings = map[SettingID]uint32{SettingInitialWindowSize: 131072}
	ct.tr.SettingsOrder = []SettingID{SettingInitialWindowSize}
	ct.client = func() error {
		for _, window := range []uint32{131071, math.MaxInt32 + 1, math.MaxUint32} {
			body := &streamWindowBody{Reader: strings.NewReader("invalid")}
			req, _ := http.NewRequest("POST", "https://dummy.tld/", body)
			req.HTTP2StreamWindow = window
			resp, err := ct.tr.RoundTrip(req)
			if err == nil || resp != nil || !body.closed {
				return fmt.Errorf("invalid window %d: response=%v, error=%v, body closed=%t", window, resp, err, body.closed)
			}
		}
		req, _ := http.NewRequest("GET", "https://dummy.tld/", nil)
		resp, err := ct.tr.RoundTrip(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	ct.server = func() error {
		ct.greet()
		headers, err := streamWindowHeaders(ct)
		if err != nil {
			return err
		}
		if headers.StreamID != 1 {
			return fmt.Errorf("invalid requests opened streams: first valid stream=%d", headers.StreamID)
		}
		return ct.fr.WriteHeaders(HeadersFrameParam{StreamID: headers.StreamID, EndHeaders: true, EndStream: true, BlockFragment: []byte{0x88}})
	}
	ct.run()
}

func TestTransportRequestStreamWindowBeforeBodyWithoutTrailerUpdate(t *testing.T) {
	ct := newClientTester(t)
	ct.tr.Settings = map[SettingID]uint32{SettingInitialWindowSize: 131072}
	ct.tr.SettingsOrder = []SettingID{SettingInitialWindowSize}
	ct.client = func() error {
		req, _ := http.NewRequest("POST", "https://dummy.tld/", strings.NewReader("payload"))
		req.HTTP2StreamWindow = 12582912
		req.Trailer = http.Header{"X-Trailer": {"done"}}
		resp, err := ct.tr.RoundTrip(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		req, _ = http.NewRequest("GET", "https://dummy.tld/next", nil)
		resp, err = ct.tr.RoundTrip(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	ct.server = func() error {
		ct.greet()
		headers, err := streamWindowHeaders(ct)
		if err != nil {
			return err
		}
		updated, body, finished := false, "", false
		for !finished {
			frame, err := ct.readFrame()
			if err != nil {
				return err
			}
			switch frame := frame.(type) {
			case *SettingsFrame:
				continue
			case *WindowUpdateFrame:
				if updated || body != "" || frame.StreamID != headers.StreamID || frame.Increment != 12451840 {
					return fmt.Errorf("incorrect stream credit before POST body: %v", frame)
				}
				updated = true
			case *DataFrame:
				if !updated || frame.StreamID != headers.StreamID || frame.StreamEnded() {
					return fmt.Errorf("POST DATA before credit or without trailers: %v", frame)
				}
				body += string(frame.Data())
			case *HeadersFrame:
				if !updated || body != "payload" || frame.StreamID != headers.StreamID || !frame.StreamEnded() {
					return fmt.Errorf("incorrect POST trailers: %v", frame)
				}
				finished = true
			default:
				return fmt.Errorf("unexpected POST frame: %v", frame)
			}
		}
		if err := ct.fr.WriteHeaders(HeadersFrameParam{StreamID: headers.StreamID, EndHeaders: true, EndStream: true, BlockFragment: []byte{0x88}}); err != nil {
			return err
		}
		// A stray update after the trailers is rejected while awaiting the next
		// request, which also proves the connection remains usable.
		next, err := streamWindowHeaders(ct)
		if err != nil {
			return err
		}
		if next.StreamID != headers.StreamID+2 {
			return fmt.Errorf("connection was not reused after POST")
		}
		return ct.fr.WriteHeaders(HeadersFrameParam{StreamID: next.StreamID, EndHeaders: true, EndStream: true, BlockFragment: []byte{0x88}})
	}
	ct.run()
}

func TestTransportRequestStreamWindowCloseThenReuse(t *testing.T) {
	testRequestStreamWindowCloseThenReuse(t, false)
}

func TestFirefoxCloseThenReuse(t *testing.T) {
	testRequestStreamWindowCloseThenReuse(t, true)
}

func testRequestStreamWindowCloseThenReuse(t *testing.T, firefox bool) {
	ct := newClientTester(t)
	ct.tr.Settings = map[SettingID]uint32{SettingInitialWindowSize: 131072}
	ct.tr.SettingsOrder = []SettingID{SettingInitialWindowSize}
	ct.client = func() error {
		req, _ := http.NewRequest("GET", "https://dummy.tld/", nil)
		req.HTTP2StreamWindow = 12582912
		req.UseFirefoxFlowControl = firefox
		resp, err := ct.tr.RoundTrip(req)
		if err != nil {
			return err
		}
		var first [1]byte
		_, err = io.ReadFull(resp.Body, first[:])
		resp.Body.Close()
		if err != nil {
			return err
		}
		req, _ = http.NewRequest("GET", "https://dummy.tld/next", nil)
		req.UseFirefoxFlowControl = firefox
		resp, err = ct.tr.RoundTrip(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	ct.server = func() error {
		ct.greet()
		headers, err := streamWindowHeaders(ct)
		if err != nil {
			return err
		}
		if err := ct.fr.WriteHeaders(HeadersFrameParam{StreamID: headers.StreamID, EndHeaders: true, BlockFragment: []byte{0x88}}); err != nil {
			return err
		}
		if err := ct.fr.WriteData(headers.StreamID, false, make([]byte, 1024)); err != nil {
			return err
		}
		reset := false
		for {
			frame, err := ct.readFrame()
			if err != nil {
				return err
			}
			switch frame := frame.(type) {
			case *SettingsFrame:
				continue
			case *WindowUpdateFrame:
				if firefox && frame.StreamID == 0 {
					return fmt.Errorf("close refunded receipt-based connection credit twice: %v", frame)
				}
			case *RSTStreamFrame:
				if frame.StreamID != headers.StreamID || frame.ErrCode != ErrCodeCancel {
					return fmt.Errorf("unexpected closed-body reset: %v", frame)
				}
				reset = true
			case *HeadersFrame:
				if !reset || frame.StreamID != headers.StreamID+2 {
					return fmt.Errorf("closed stream was not retired before reuse: %v", frame)
				}
				return ct.fr.WriteHeaders(HeadersFrameParam{StreamID: frame.StreamID, EndHeaders: true, EndStream: true, BlockFragment: []byte{0x88}})
			default:
				return fmt.Errorf("unexpected frame after closed body: %v", frame)
			}
		}
	}
	ct.run()
}
