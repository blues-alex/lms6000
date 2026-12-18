// Package lms6000 reads LMS-6000P spectra and applies wavelength calibration profiles.
package lms6000

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"time"
)

const (
	// measure values offsets
	MEASURE_LENGHT      = 0xB94
	DATA_OFS            = 0x28
	LENGTH_DATA         = 53
	SPECTRUM_OFS        = 0x110
	SPECTRUM_LENGHT     = 450
	measureTimestampOfs = 252
	TIMEDATE_OFS        = measureTimestampOfs
	DATA_LENGTH         = SPECTRUM_OFS - TIMEDATE_OFS
	measurePollInterval = 200 * time.Millisecond
	measureTimeout      = 30 * time.Second
)

const (
	helloCommand   = "\x8c\x00"
	startCommand   = "\x8c\x0e\x01"
	multiCommand   = "\x8c\x0e"
	dataCommand    = "\x8c\x13"
	setTimeCommand = "\x8c\x01"
	getTimeCommand = "\x8c\x05"
)

var (
	// ErrConnectionLost indicates that the serial stream must be reopened.
	ErrConnectionLost = errors.New("LMS6000 connection lost, reopen port")
	// ErrFreshnessTimeout indicates that the device did not publish a newer timestamp.
	ErrFreshnessTimeout = errors.New("LMS6000 fresh measurement timed out")
	// Command copies for compatibility with existing callers.
	HALLO_MSG            = []byte(helloCommand)
	SET_TIME_AVERAGE     = []byte(setTimeCommand)
	GET_TIME_AVERAGE     = []byte(getTimeCommand)
	HALLO_MESS           = []byte(helloCommand)
	START_MEASURE        = []byte(startCommand)
	START_MULTI_MEASURES = []byte(multiCommand)
	GET_DATA             = []byte(dataCommand)
	SET_TIME_AVERAVE     = []byte(setTimeCommand)
	GET_TIME_AVERAVE     = []byte(getTimeCommand)
	MEASURE_KEYS         = append([]string(nil), measureKeys[:]...)
)

var measureKeys = [LENGTH_DATA]string{
	"PAR", "PPFD", "YPFD", "Ep", "Eb", "Ey", "Er", "Erb Ratio", "E(lx)", "Candle E(fc)", "CCT(K)",
	"Duv", "CIE x", "CIE y", "CIE u", "CIE v", `CIE u\"`, `CIE v\"`, "SDCM",
	"Ra", "R1", "R2", "R3", "R4", "R5", "R6", "R7", "R8", "R9", "R10", "R11", "R12", "R13", "R14", "R15",
	"Ee", "S/P", "Dominant", "Purity(%)", "Half width", "Peak", "Center", "Centroid",
	"R ratio(%)", "G ratio(%)", "B ratio(%)", "CIE1931 X", "CIE1931 Y", "CIE1931 Z",
	"Integral Time(ms)", "Peak Signal", "Dark Signal", "Compensate level",
}

type Measure struct {
	ConditioningChannels int                `json:"-"` // HPCS acquisition provenance; zero for unconditioned frames.
	Values               map[string]float64 `json:"-"`
	Spectrum             map[string]float64 `json:"spectrum"` // mW/(m²·nm), 350–800 nm
	// Calibrated reports whether Values were derived from the corrected spectrum.
	Calibrated bool `json:"-"`
	// DeviceTime is the instrument's local clock reading, with no known time zone.
	DeviceTime time.Time `json:"-"`
}

type LMS6000 struct {
	mu            sync.Mutex
	device        SerialDevice
	calibration   *Calibration
	pending       *time.Time // Timestamp read before a start whose result has not been confirmed.
	lastFrameAt   time.Time
	readyAt       time.Time
	lastCommand   time.Time
	connectionErr error
	closed        bool
	// TimeAverage is the last verified integration time. Use GetTimeAverage for concurrent access.
	TimeAverage time.Duration
}

type SerialDevice interface {
	Write([]byte) (int, error)
	Read([]byte) (int, error)
	ReadMessage() ([]byte, error)
	Close() error
}

// MarshalJSON реализует кастомную сериализацию в JSON для Measure
func (m *Measure) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	writeField := func(key string, value any) error {
		encodedValue, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode %q: %w", key, err)
		}
		if buf.Len() > 1 {
			buf.WriteByte(',')
		}
		encodedKey, _ := json.Marshal(key)
		buf.Write(encodedKey)
		buf.WriteByte(':')
		buf.Write(encodedValue)
		return nil
	}

	for _, key := range measureKeys {
		if val, ok := m.Values[key]; ok {
			if err := writeField(key, val); err != nil {
				return nil, err
			}
		} else if m.Calibrated {
			if err := writeField(key, nil); err != nil {
				return nil, err
			}
		}
	}

	if len(m.Spectrum) > 0 {
		if err := writeField("spectrum", m.Spectrum); err != nil {
			return nil, err
		}
	}

	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// NewLMS6000 accepts an already open, exclusively owned, idle device with bounded I/O.
// Use OpenSerial for connections where an earlier acquisition may still be running.
func NewLMS6000(device SerialDevice, calibrationFile ...string) (*LMS6000, error) {
	if device == nil {
		return nil, errors.New("LMS6000 serial device is nil")
	}
	calibration, err := optionalCalibration(calibrationFile)
	if err != nil {
		return nil, err
	}
	lms := &LMS6000{device: device, calibration: calibration}
	if _, err := lms.GetTimeAverage(); err != nil {
		return nil, err
	}
	return lms, nil
}

// Close closes the connection after any in-progress operation has finished.
func (l *LMS6000) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	return l.device.Close()
}

// GetTimeAverage reads the current integration time from the instrument.
func (l *LMS6000) GetTimeAverage() (time.Duration, error) {
	duration, _, err := l.GetIntegrationSettings()
	return duration, err
}

// GetIntegrationSettings reads the configured integration time and mode from LMS-6000P.
// Mode 0 is manual integration; the remaining values are reported as received.
func (l *LMS6000) GetIntegrationSettings() (time.Duration, byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.getTimeAverage()
}

func (l *LMS6000) getTimeAverage() (time.Duration, byte, error) {
	ans, err := l.exchange([]byte(getTimeCommand), getTimeCommand, 7)
	if err != nil {
		return 0, 0, err
	}
	l.TimeAverage = time.Duration(binary.LittleEndian.Uint32(ans[2:6])) * time.Microsecond
	return l.TimeAverage, ans[6], nil
}

// SetTimeAverage sets and verifies the integration time. On LMS-6000P this selects manual integration.
func (l *LMS6000) SetTimeAverage(t time.Duration) error {
	if t <= 0 || t%time.Microsecond != 0 || t.Microseconds() > math.MaxUint32 {
		return fmt.Errorf("invalid LMS6000 integration time %s: expected a positive uint32 number of microseconds", t)
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.pending != nil {
		if _, err := l.awaitMeasure(time.Now().Add(measureTimeout)); err != nil {
			return err
		}
	}
	command := binary.LittleEndian.AppendUint32([]byte(setTimeCommand), uint32(t.Microseconds()))
	if _, err := l.exchange(command, setTimeCommand, 2); err != nil {
		return err
	}
	actual, mode, err := l.getTimeAverage()
	if err != nil {
		return err
	}
	if actual != t {
		return fmt.Errorf("LMS6000 integration time readback %s, requested %s", actual, t)
	}
	if mode != 0 {
		return fmt.Errorf("LMS6000 did not confirm manual integration (mode %d)", mode)
	}
	return nil
}

// GetMeasure starts a new single measurement and waits for the instrument to publish it.
// Use a single LMS6000 instance per device, with no measurements started outside it.
func (l *LMS6000) GetMeasure() (*Measure, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.startMeasure(); err != nil {
		return nil, fmt.Errorf("failed to start measurement: %w", err)
	}
	return l.getStartedMeasure()
}

// GetStartedMeasure waits for and returns the measurement started by StartMeasure.
func (l *LMS6000) GetStartedMeasure() (*Measure, error) {
	return l.GetStartedMeasureContext(context.Background())
}

// GetStartedMeasureContext waits for a new frame. Cancellation leaves the acquisition pending.
func (l *LMS6000) GetStartedMeasureContext(ctx context.Context) (*Measure, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == nil {
		return nil, errors.New("no LMS6000 measurement is pending")
	}
	frame, err := l.awaitMeasureContext(ctx, time.Now().Add(measureTimeout))
	if err != nil {
		return nil, err
	}
	return l.decodeMeasure(frame)
}

// CancelStartedMeasure drains a pending acquisition so the next start can use
// a fresh timestamp baseline. The acquisition itself cannot be canceled.
func (l *LMS6000) CancelStartedMeasure() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == nil {
		return nil
	}
	_, err := l.awaitMeasure(time.Now().Add(measureTimeout))
	return err
}

func (l *LMS6000) getStartedMeasure() (*Measure, error) {
	frame, err := l.awaitMeasure(time.Now().Add(measureTimeout))
	if err != nil {
		return nil, err
	}
	return l.decodeMeasure(frame)
}

// ReadStoredMeasure reads the instrument's last stored result without starting
// an acquisition. It can be used to export a result taken from the front panel.
// It does not assert freshness; callers should check the instrument timestamp.
func (l *LMS6000) ReadStoredMeasure() (*Measure, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending != nil {
		return nil, errors.New("LMS6000 measurement is pending")
	}
	frame, err := l.readMeasureFrame()
	if err != nil {
		return nil, err
	}
	return l.decodeMeasure(frame)
}

func (l *LMS6000) decodeMeasure(frame []byte) (*Measure, error) {
	measurement, err := parseMeasure(frame)
	if err != nil || l.calibration == nil {
		return measurement, err
	}
	return l.calibration.Apply(measurement)
}

func (l *LMS6000) awaitMeasure(deadline time.Time) ([]byte, error) {
	return l.awaitMeasureContext(context.Background(), deadline)
}

func (l *LMS6000) awaitMeasureContext(ctx context.Context, deadline time.Time) ([]byte, error) {
	for time.Until(deadline) >= measurePollInterval {
		timer := time.NewTimer(measurePollInterval)
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		frame, err := l.readMeasureFrame()
		if err != nil {
			return nil, err
		}
		stamp, err := measureTimestamp(frame)
		if err != nil {
			return nil, err
		}
		if stamp.After(*l.pending) && time.Now().Before(deadline) {
			l.pending = nil
			l.lastFrameAt = time.Now()
			return frame, ctx.Err()
		}
	}
	return nil, ErrFreshnessTimeout
}

// The instrument stores local date and time as two NUL-terminated fields.
// The clock is used only to order frames from this device.
func measureTimestamp(frame []byte) (time.Time, error) {
	var empty [20]byte
	if len(frame) < measureTimestampOfs+len(empty) {
		return time.Time{}, errors.New("truncated LMS6000 measurement timestamp")
	}
	field := frame[measureTimestampOfs : measureTimestampOfs+len(empty)]
	if bytes.Equal(field, empty[:]) {
		return time.Time{}, nil // No measurement stored yet.
	}
	if field[10] != 0 || field[19] != 0 {
		return time.Time{}, fmt.Errorf("invalid LMS6000 measurement timestamp %q", field)
	}
	stamp, err := time.Parse("2006-01-02 15:04:05", string(field[:10])+" "+string(field[11:19]))
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid LMS6000 measurement timestamp: %w", err)
	}
	return stamp, nil
}

func (l *LMS6000) readMeasureFrame() ([]byte, error) {
	m, err := l.exchange([]byte(dataCommand), dataCommand, MEASURE_LENGHT)
	if err != nil {
		return nil, err
	}
	if int(binary.BigEndian.Uint16(m[2:4])) != len(m)-4 {
		return nil, l.failConnection(errors.New("unexpected LMS6000 measurement frame length field"))
	}
	return m, nil
}

// exchange is called under mu. The protocol cannot correlate a late response
// with its request, so an incomplete exchange invalidates the stream.
func (l *LMS6000) exchange(command []byte, prefix string, size int) ([]byte, error) {
	if l.closed {
		return nil, io.ErrClosedPipe
	}
	if l.connectionErr != nil {
		return nil, l.connectionErr
	}
	const commandInterval = 30 * time.Millisecond
	if remaining := time.Until(l.lastCommand.Add(commandInterval)); remaining > 0 {
		time.Sleep(remaining)
	}
	n, err := l.device.Write(command)
	l.lastCommand = time.Now()
	if err == nil && n != len(command) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return nil, l.failConnection(fmt.Errorf("write command % x: %w", []byte(prefix), err))
	}
	frame, err := l.device.ReadMessage()
	if err != nil {
		return nil, l.failConnection(fmt.Errorf("read reply to % x: %w", []byte(prefix), err))
	}
	if len(frame) != size || !bytes.HasPrefix(frame, []byte(prefix)) {
		return nil, l.failConnection(fmt.Errorf("unexpected reply to % x (%d bytes)", []byte(prefix), len(frame)))
	}
	return frame, nil
}

func (l *LMS6000) failConnection(err error) error {
	l.connectionErr = fmt.Errorf("%w: %w", ErrConnectionLost, err)
	return l.connectionErr
}

// Deprecated: use GetMeasure for individually confirmed acquisitions.
func (l *LMS6000) SwitchToMultiMeasureMode() error {
	return errors.New("LMS6000 continuous mode is unsupported")
}

// Deprecated: use GetMeasure for individually confirmed acquisitions.
func (l *LMS6000) SwithToMultiMeasureMod() error {
	return l.SwitchToMultiMeasureMode()
}

func (l *LMS6000) StartMeasure() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.startMeasure()
}

// WaitReady waits out the connection's initial guard without starting an exposure.
// Pairing software can call it before starting a second instrument.
func (l *LMS6000) WaitReady(ctx context.Context) error {
	// readyAt is immutable after the instrument has been opened.
	if remaining := time.Until(l.readyAt); remaining > 0 {
		timer := time.NewTimer(remaining)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

func (l *LMS6000) startMeasure() error {
	if l.closed {
		return io.ErrClosedPipe
	}
	if l.connectionErr != nil {
		return l.connectionErr
	}
	if remaining := time.Until(l.readyAt); remaining > 0 {
		time.Sleep(remaining)
	}
	stamp, err := l.prepareBaseline(context.Background())
	if err != nil {
		return err
	}
	return l.startFrom(stamp)
}

// PrepareMeasure reads the baseline ahead of a coordinated start. The returned
// function is single-use; keep exclusive control between preparation and start.
func (l *LMS6000) PrepareMeasure(ctx context.Context) (func() error, error) {
	if err := l.WaitReady(ctx); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stamp, err := l.prepareBaseline(ctx)
	if err != nil {
		return nil, err
	}
	used := false
	return func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		if used {
			return errors.New("prepared LMS6000 start already used")
		}
		used = true
		if err := ctx.Err(); err != nil {
			return err
		}
		return l.startFrom(stamp)
	}, nil
}

func (l *LMS6000) prepareBaseline(ctx context.Context) (time.Time, error) {
	if l.pending != nil {
		if _, err := l.awaitMeasureContext(ctx, time.Now().Add(measureTimeout)); err != nil {
			return time.Time{}, fmt.Errorf("previous LMS6000 measurement is still unconfirmed: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	frame, err := l.readMeasureFrame()
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to read measurement baseline: %w", err)
	}
	stamp, err := measureTimestamp(frame)
	if err != nil {
		return time.Time{}, err
	}
	// Device timestamps have one-second resolution. Wait past the previous
	// frame's publication second, without comparing the device and host clocks.
	if !stamp.IsZero() {
		last := l.lastFrameAt
		if last.IsZero() {
			last = time.Now()
		}
		timer := time.NewTimer(time.Until(last.Add(time.Second)))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		}
	}
	return stamp, ctx.Err()
}

func (l *LMS6000) startFrom(stamp time.Time) error {
	if l.closed {
		return io.ErrClosedPipe
	}
	if l.connectionErr != nil {
		return l.connectionErr
	}
	if l.pending != nil {
		return errors.New("LMS6000 measurement is already pending")
	}
	// The acknowledgement confirms receipt of the command only. Even if it
	// is lost, the device might have started a measurement.
	l.pending = &stamp
	_, err := l.exchange([]byte(startCommand), multiCommand, 2)
	return err
}

func bytesToFloats(buf []byte) []float32 {
	if len(buf) == 0 {
		return nil
	}
	res := []float32{}

	for i := 0; i < len(buf); i += 4 {
		bt := buf[i : i+4]
		bits := binary.LittleEndian.Uint32(bt)
		float := math.Float32frombits(bits)
		res = append(res, float)
	}
	return res
}

func newMeasure() *Measure {
	m := Measure{}
	m.Values = map[string]float64{}
	m.Spectrum = map[string]float64{}
	return &m
}

func parseMeasure(m []byte) (*Measure, error) {
	if len(m) != MEASURE_LENGHT {
		return nil, fmt.Errorf("invalid LMS6000 measurement size %d", len(m))
	}
	data := bytesToFloats(m[DATA_OFS : DATA_OFS+LENGTH_DATA*4])
	spectrum := bytesToFloats(m[SPECTRUM_OFS : SPECTRUM_OFS+(SPECTRUM_LENGHT+1)*4])
	meas := newMeasure()
	stamp, err := measureTimestamp(m)
	if err != nil {
		return nil, err
	}
	meas.DeviceTime = stamp
	for n, v := range data {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Errorf("LMS6000 non-finite measurement field %q", measureKeys[n])
		}
		meas.Values[measureKeys[n]] = float64(v)
	}
	for n, v := range spectrum {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Errorf("LMS6000 non-finite spectrum at %d nm", n+350)
		}
		meas.Spectrum[fmt.Sprintf("%d", n+350)] = float64(v)
	}
	return meas, nil
}
