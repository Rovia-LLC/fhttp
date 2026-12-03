package hpack

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func TestChromium152CapturedBlocks(t *testing.T) {
	raw, err := os.ReadFile("testdata/chromium152-hpack.json")
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		Requests []struct {
			Fields []HeaderField
			HPACK  string `json:"hpack_hex"`
		}
	}
	if err := json.Unmarshal(raw, &capture); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	e := NewEncoder(&buf)
	e.SetChromiumEncoding(true)
	for i, r := range capture.Requests {
		buf.Reset()
		for _, f := range r.Fields {
			f.Sensitive = false
			if err := e.WriteField(f); err != nil {
				t.Fatal(err)
			}
		}
		want, err := hex.DecodeString(r.HPACK)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf.Bytes(), want) {
			t.Errorf("request %d compression differs\ngot %x\nwant %x", i, buf.Bytes(), want)
		}
	}
}
