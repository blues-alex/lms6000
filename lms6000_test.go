package lms6000

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"testing"
	"time"
)

type measureExchange struct {
	command []byte
	frame   []byte
}

type measureDevice struct {
	t         *testing.T
	exchanges []measureExchange
	response  []byte
	notBefore time.Time
}

func (d *measureDevice) Write(command []byte) (int, error) {
	d.t.Helper()
	if time.Now().Before(d.notBefore) {
		d.t.Fatalf("sent command % x before startup guard expired", command)
	}
	if len(d.exchanges) == 0 || !bytes.Equal(command, d.exchanges[0].command) {
		d.t.Fatalf("unexpected command % x", command)
	}
	d.response = d.exchanges[0].frame
	d.exchanges = d.exchanges[1:]
	return len(command), nil
}

func (d *measureDevice) ReadMessage() ([]byte, error) {
	if d.response == nil {
		return nil, io.ErrUnexpectedEOF
	}
	frame := d.response
	d.response = nil
	return frame, nil
}

func (d *measureDevice) Read([]byte) (int, error) { return 0, io.EOF }
func (d *measureDevice) Close() error             { return nil }

func testMeasureFrame(timestamp string, illuminance float32) []byte {
	frame := make([]byte, MEASURE_LENGHT)
	copy(frame, GET_DATA)
	binary.BigEndian.PutUint16(frame[2:4], uint16(len(frame)-4))
	copy(frame[measureTimestampOfs:], timestamp)
	offset := DATA_OFS + 8*4
	binary.LittleEndian.PutUint32(frame[offset:offset+4], math.Float32bits(illuminance))
	return frame
}

func TestGetMeasureWaitsForNewTimestamp(t *testing.T) {
	const previous = "2026-12-04\x0018:35:45\x00"
	device := &measureDevice{t: t, exchanges: []measureExchange{
		{GET_DATA, testMeasureFrame(previous, 100)},
		{START_MEASURE, START_MEASURE[:2]},
		{GET_DATA, testMeasureFrame(previous, 200)},
		{GET_DATA, testMeasureFrame("2026-12-04\x0018:35:44\x00", 300)},
		{GET_DATA, testMeasureFrame("2026-12-04\x0018:35:47\x00", 100)},
	}}
	device.notBefore = time.Now().Add(50 * time.Millisecond)
	lms := &LMS6000{device: device, readyAt: device.notBefore}
	measure, err := lms.GetMeasure()
	if err != nil {
		t.Fatal(err)
	}
	if len(device.exchanges) != 0 || measure.Values["E(lx)"] != 100 {
		t.Fatalf("returned unconfirmed frame: E(lx) = %v, remaining exchanges = %d", measure.Values["E(lx)"], len(device.exchanges))
	}
}

func TestFreshnessTimeoutKeepsPendingStart(t *testing.T) {
	baseline := time.Now()
	lms := &LMS6000{pending: &baseline}
	if frame, err := lms.awaitMeasure(time.Now()); frame != nil || !errors.Is(err, ErrFreshnessTimeout) || lms.pending == nil {
		t.Fatalf("timeout returned frame = %v, error = %v, pending = %v", frame, err, lms.pending)
	}
}

func TestReadStoredMeasureDoesNotStartAcquisition(t *testing.T) {
	device := &measureDevice{t: t, exchanges: []measureExchange{
		{GET_DATA, testMeasureFrame("2026-12-04\x0018:35:45\x00", 100)},
	}}
	lms := &LMS6000{device: device}
	m, err := lms.ReadStoredMeasure()
	if err != nil {
		t.Fatal(err)
	}
	if m.Values["E(lx)"] != 100 || m.DeviceTime.Format(time.TimeOnly) != "18:35:45" || len(device.exchanges) != 0 {
		t.Fatalf("unexpected stored result: time=%s lux=%v", m.DeviceTime, m.Values["E(lx)"])
	}
}

func TestGetMeasureRequiresReopenAfterReadError(t *testing.T) {
	const previous = "2026-12-04\x0018:35:45\x00"
	device := &measureDevice{t: t, exchanges: []measureExchange{
		{GET_DATA, testMeasureFrame(previous, 100)},
		{START_MEASURE, START_MEASURE[:2]},
		{GET_DATA, nil},
	}}
	lms := &LMS6000{device: device}
	if measure, err := lms.GetMeasure(); !errors.Is(err, ErrConnectionLost) || !errors.Is(err, io.ErrUnexpectedEOF) || measure != nil {
		t.Fatalf("first acquisition = %v, %v; want a read error", measure, err)
	}
	if measure, err := lms.GetMeasure(); !errors.Is(err, ErrConnectionLost) || measure != nil {
		t.Fatalf("second acquisition = %v, %v; want reopen error", measure, err)
	}
}

func TestSetTimeAverageVerifiesReadback(t *testing.T) {
	device := &measureDevice{t: t, exchanges: []measureExchange{
		{[]byte{0x8c, 0x01, 0x40, 0x42, 0x0f, 0}, []byte{0x8c, 0x01}},
		{[]byte{0x8c, 0x05}, []byte{0x8c, 0x05, 0x20, 0xa1, 0x07, 0, 0}},
	}}
	lms := &LMS6000{device: device}
	if err := lms.SetTimeAverage(1500 * time.Nanosecond); err == nil {
		t.Fatal("accepted a fractional microsecond")
	}
	if err := lms.SetTimeAverage(time.Second); err == nil || lms.TimeAverage != 500*time.Millisecond {
		t.Fatalf("SetTimeAverage = %v, time = %v; want mismatch and verified 500 ms", err, lms.TimeAverage)
	}
}

func TestBytesToFloats(t *testing.T) {
	if len(bytesToFloats(nil)) != 0 {
		t.Fatal("unexpected values for empty input")
	}
	got := bytesToFloats([]byte{0, 0, 0, 0, 0, 0, 128, 63, 0, 0, 0, 64, 0, 0, 0, 0})
	if len(got) != 4 || got[0] != 0 || got[1] != 1 || got[2] != 2 || got[3] != 0 {
		t.Fatalf("unexpected float values: %v", got)
	}
}

func TestParseMeasureTooShort(t *testing.T) {
	if m, err := parseMeasure(make([]byte, MEASURE_LENGHT-1)); err == nil || m != nil {
		t.Fatal("accepted truncated measurement")
	}
}

func TestMeasureJSON(t *testing.T) {
	m := newMeasure()
	m.Values["CCT(K)"] = 5000
	m.Spectrum["550"] = 0.5
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		CCT      float64            `json:"CCT(K)"`
		Spectrum map[string]float64 `json:"spectrum"`
	}
	if err := json.Unmarshal(data, &got); err != nil || got.CCT != 5000 || got.Spectrum["550"] != 0.5 {
		t.Fatalf("unexpected measurement JSON %s: %v", data, err)
	}
}

func TestDecodeCapturedMeasure(t *testing.T) {
	frame, err := os.ReadFile("testdata/lms6000p-frame.bin")
	if err != nil {
		t.Fatal(err)
	}
	lms := &LMS6000{device: &measureDevice{t: t, exchanges: []measureExchange{{[]byte{0x8c, 0x13}, frame}}}}
	frame, err = lms.readMeasureFrame()
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseMeasure(frame)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Values) != 53 || len(m.Spectrum) != 451 || m.DeviceTime.Format(time.DateTime) != "2026-12-04 18:46:01" {
		t.Fatalf("unexpected decoded frame: %d metrics, %d spectral points, time %s", len(m.Values), len(m.Spectrum), m.DeviceTime)
	}
	if m.Values["E(lx)"] != 96.06836700439453 || m.Values["CCT(K)"] != 6033.9306640625 || m.Spectrum["350"] != 0.0005173998069949448 || m.Spectrum["800"] != 0 {
		t.Fatal("decoded values differ from the captured frame")
	}
	// The front-panel comparison confirmed that PPFD is the float32 at 0x2c.
	if got := m.Values["PPFD"]; got != 1.3240749835968018 {
		t.Fatalf("decoded PPFD = %g, want 1.3240749835968018", got)
	}
	binary.LittleEndian.PutUint32(frame[272:276], math.Float32bits(float32(math.Inf(1))))
	if m, err := parseMeasure(frame); m != nil || err == nil {
		t.Fatal("accepted non-finite spectrum")
	}
}
