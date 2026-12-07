package lms6000

import (
	"bytes"
	"os"
	"testing"
	"time"

	"go.bug.st/serial"
)

type fragmentedPort struct {
	serial.Port
	input *bytes.Reader
}

func (p fragmentedPort) SetReadTimeout(time.Duration) error { return nil }

func (p fragmentedPort) Read(buffer []byte) (int, error) {
	if p.input.Len() == 0 {
		return 0, nil // go.bug.st/serial reports a timeout this way.
	}
	return p.input.Read(buffer[:min(len(buffer), 7)])
}

func TestReadFragmentedMeasurement(t *testing.T) {
	frame, err := os.ReadFile("testdata/lms6000p-frame.bin")
	if err != nil {
		t.Fatal(err)
	}
	device := &usbDevice{Port: fragmentedPort{input: bytes.NewReader(frame)}}
	got, err := device.ReadMessage()
	if err != nil || !bytes.Equal(frame, got) {
		t.Fatalf("decoding fragmented frame returned %d bytes, %v", len(got), err)
	}
	device = &usbDevice{Port: fragmentedPort{input: bytes.NewReader(frame[:100])}}
	if _, err := device.ReadMessage(); err == nil {
		t.Fatal("accepted a partial measurement frame")
	}
}
