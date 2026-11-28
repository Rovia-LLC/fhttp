package http2

const (
	firefoxMinimumAck      = 4 << 20
	firefoxEmergencyWindow = 96 << 10
)

// writeFirefoxCreditLocked separates receipt-based connection credit from
// stream credit that protects unread buffers. The caller holds cc.mu. The
// connection target includes the RFC's initial 65535 bytes, not just our grant.
func (cc *ClientConn) writeFirefoxCreditLocked(cs *clientStream, received bool) error {
	var streamAdd, connAdd int32
	if cs != nil && !cs.didReset && !cs.gotEndStream && cc.streams[cs.ID] == cs && cs.bufPipe.Err() == nil {
		target := cc.streamFlow
		if cs.inflowWindow != 0 {
			target = cs.inflowWindow
		}
		consumed := int64(target) - int64(cs.inflow.n) - int64(cs.bufPipe.Len())
		if consumed > 0 && (consumed >= firefoxMinimumAck || cs.inflow.n <= firefoxEmergencyWindow) {
			streamAdd = int32(consumed)
			cs.inflow.add(streamAdd)
		}
	}
	if received {
		target := int64(cc.connFlow) + initialWindowSize
		consumed := target - int64(cc.inflow.n)
		if consumed > 0 && (consumed >= firefoxMinimumAck || cc.inflow.n <= firefoxEmergencyWindow) {
			connAdd = int32(consumed)
			cc.inflow.add(connAdd)
		}
	}
	if streamAdd == 0 && connAdd == 0 {
		return nil
	}
	cc.wmu.Lock()
	defer cc.wmu.Unlock()
	if streamAdd > 0 {
		if err := cc.fr.WriteWindowUpdate(cs.ID, uint32(streamAdd)); err != nil {
			return err
		}
	}
	if connAdd > 0 {
		if err := cc.fr.WriteWindowUpdate(0, uint32(connAdd)); err != nil {
			return err
		}
	}
	return cc.bw.Flush()
}

func (rl *clientConnReadLoop) processFirefoxData(f *DataFrame) error {
	cc := rl.cc
	cs := cc.streamByID(f.StreamID, f.StreamEnded())
	data := f.Data()
	invalid := cs != nil && (!cs.firstByte || (cs.req.Method == "HEAD" && len(data) > 0))
	cc.mu.Lock()
	if cs == nil && f.StreamID >= cc.nextStreamID && f.StreamID%2 != 0 {
		cc.mu.Unlock()
		return ConnectionError(ErrCodeProtocol)
	}
	if cc.inflow.n < int32(f.Length) || (cs != nil && cs.inflow.n < int32(f.Length)) {
		cc.mu.Unlock()
		return ConnectionError(ErrCodeFlowControl)
	}
	if cs == nil {
		// In-flight DATA after cancellation still consumes connection credit.
		cc.inflow.take(int32(f.Length))
	} else {
		cs.gotEndStream = f.StreamEnded()
		cs.inflow.take(int32(f.Length))
		if len(data) > 0 && !cs.didReset && !invalid {
			// Publish bytes under the same lock used to calculate consumed credit;
			// otherwise a reader could credit bytes not yet in its buffer.
			if _, err := cs.bufPipe.Write(data); err != nil {
				cc.mu.Unlock()
				rl.endStreamError(cs, err)
				return err
			}
		}
	}
	creditStream := cs
	if invalid {
		creditStream = nil
	}
	err := cc.writeFirefoxCreditLocked(creditStream, true)
	cc.mu.Unlock()
	if invalid {
		rl.endStreamError(cs, StreamError{StreamID: f.StreamID, Code: ErrCodeProtocol})
	} else if cs != nil && f.StreamEnded() {
		rl.endStream(cs)
	}
	return err
}
