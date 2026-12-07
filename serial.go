package lms6000

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"time"

	"go.bug.st/serial"
)

type usbDevice struct {
	serial.Port
	readDeadline time.Time
}

// A serial read can return only part of a response, even on USB.
func (d *usbDevice) ReadMessage() ([]byte, error) {
	d.readDeadline = time.Now().Add(2 * time.Second)
	header := make([]byte, 2)
	if _, err := io.ReadFull(d, header); err != nil {
		return nil, err
	}
	if header[0] != 0x8c {
		return nil, fmt.Errorf("unexpected LMS6000 response header % x", header)
	}
	var size int
	switch header[1] {
	case 0x00:
		size = 16
	case 0x05:
		size = 7
	case 0x01, 0x0e:
		return header, nil
	case 0x13:
		length := make([]byte, 2)
		if _, err := io.ReadFull(d, length); err != nil {
			return nil, err
		}
		header = append(header, length...)
		size = int(binary.BigEndian.Uint16(length)) + len(header)
		if size != MEASURE_LENGHT {
			return nil, fmt.Errorf("unexpected LMS6000 measurement frame size %d", size)
		}
	default:
		return nil, fmt.Errorf("unexpected LMS6000 response command %02x", header[1])
	}
	frame := make([]byte, size)
	copy(frame, header)
	_, err := io.ReadFull(d, frame[len(header):])
	return frame, err
}

func (d *usbDevice) Read(p []byte) (int, error) {
	remaining := time.Until(d.readDeadline)
	if remaining <= 0 {
		return 0, fmt.Errorf("LMS6000 serial read timed out")
	}
	if err := d.Port.SetReadTimeout(remaining); err != nil {
		return 0, err
	}
	n, err := d.Port.Read(p)
	if n == 0 && err == nil {
		return 0, fmt.Errorf("LMS6000 serial read timed out")
	}
	return n, err
}

// OpenSerial opens an LMS-6000P on the given serial port. Call Close when done.
// The first acquisition waits out the previous acquisition window before taking
// its baseline. Keep the connection open for a series of measurements.
func OpenSerial(path string, calibrationFile ...string) (_ *LMS6000, err error) {
	calibration, err := optionalCalibration(calibrationFile)
	if err != nil {
		return nil, err
	}
	port, err := serial.Open(path, &serial.Mode{BaudRate: 115200, DataBits: 8})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			port.Close()
		}
	}()
	if err := port.ResetInputBuffer(); err != nil {
		return nil, err
	}
	device := &usbDevice{Port: port}
	// A start is acknowledged even when the instrument is still busy with a
	// previous start. There is no acquisition ID in either reply.
	const startupGuard = 30 * time.Second
	instrument := &LMS6000{device: device, calibration: calibration, readyAt: time.Now().Add(startupGuard)}
	hello, err := instrument.exchange([]byte(helloCommand), helloCommand, 16)
	if err != nil {
		return nil, err
	}
	model := string(bytes.TrimRight(hello[2:12], "\x00 "))
	if model != "LMS-6000P" {
		return nil, fmt.Errorf("unsupported model %q", model)
	}
	if _, _, err := instrument.getTimeAverage(); err != nil {
		return nil, err
	}
	return instrument, nil
}
