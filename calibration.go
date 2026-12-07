package lms6000

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
)

const (
	firstWavelength  = 350
	spectralChannels = SPECTRUM_LENGHT + 1
)

// Calibration contains one dimensionless gain per nanometre, from 350 to 800 nm.
type Calibration struct {
	gains                [spectralChannels]float64
	count                int
	wavelength           *WavelengthCalibration
	target               string
	conditioningChannels int
	localResidual        [][]float64
}

// WavelengthCalibration maps a target wavelength to the reference grid:
// reference = 575 + Scale*(target-575) + ShiftNM in the interior.
type WavelengthCalibration struct {
	ShiftNM float64 `json:"shift_nm"`
	Scale   float64 `json:"scale"`
}

// SourceNM returns the target coordinate sampled for a reference bin. Join
// the interior affine map linearly to the measured endpoints in the outer
// 20 nm: a full-grid estimate, without inventing samples beyond the detector.
func (w WavelengthCalibration) SourceNM(ref float64) float64 {
	interior := min(780., max(370., ref))
	delta := (interior-575)*(1/w.Scale-1) - w.ShiftNM/w.Scale
	weight := min(1., (ref-350)/20, (800-ref)/20)
	return ref + weight*delta
}

// CalibrationProfile is the v2 on-disk format. Gains are on the reference grid.
type CalibrationProfile struct {
	Version              int                   `json:"version"`
	Target               string                `json:"target"`
	Reference            string                `json:"reference"`
	Wavelength           WavelengthCalibration `json:"wavelength"`
	Gains                map[string]float64    `json:"gains"`
	ConditioningChannels int                   `json:"hpcs_uniform_1pct_channels,omitempty"`
	LocalResidual        [][]float64           `json:"local_residual,omitempty"`
}

// CheckTarget prevents installing a directional profile on the wrong instrument.
// Legacy gain-only profiles did not store model names.
func (c *Calibration) CheckTarget(model string) error {
	if c != nil && c.target != "" && c.target != model {
		return fmt.Errorf("profile is for %s, not %s", c.target, model)
	}
	return nil
}

// LoadCalibration reads a JSON object keyed by wavelength in nanometres.
func LoadCalibration(path string) (*Calibration, error) {
	return LoadCalibrationThrough(path, firstWavelength+spectralChannels-1)
}

// LoadCalibrationThrough reads gains on the 1 nm grid from 350 nm through lastWavelength, inclusive.
func LoadCalibrationThrough(path string, lastWavelength int) (*Calibration, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	calibration, err := ReadCalibrationThrough(file, lastWavelength)
	if err != nil {
		return nil, fmt.Errorf("calibration %q: %w", path, err)
	}
	return calibration, nil
}

// ReadCalibrationThrough decodes a profile from a reader on the inclusive 350 nm grid.
func ReadCalibrationThrough(reader io.Reader, lastWavelength int) (*Calibration, error) {
	if lastWavelength < firstWavelength || lastWavelength >= firstWavelength+spectralChannels {
		return nil, fmt.Errorf("unsupported calibration endpoint %d nm", lastWavelength)
	}
	const maxFileSize = 1 << 20
	data, err := io.ReadAll(io.LimitReader(reader, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("calibration exceeds %d bytes", maxFileSize)
	}
	var header struct {
		Version json.RawMessage `json:"version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, err
	}
	if header.Version == nil {
		return decodeCalibration(bytes.NewReader(data), lastWavelength-firstWavelength+1)
	}
	var doc struct {
		Version              int                   `json:"version"`
		Target               string                `json:"target"`
		Reference            string                `json:"reference"`
		Wavelength           WavelengthCalibration `json:"wavelength"`
		Gains                json.RawMessage       `json:"gains"`
		ConditioningChannels int                   `json:"hpcs_uniform_1pct_channels"`
		LocalResidual        [][]float64           `json:"local_residual"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return nil, err
	}
	if lastWavelength != 800 || doc.Target == "" || doc.Reference == "" {
		return nil, errors.New("invalid calibration model or grid")
	}
	switch doc.Version {
	case 2:
		if doc.ConditioningChannels != 0 {
			return nil, errors.New("unexpected v2 conditioning protocol")
		}
	case 3, 4:
		if doc.Target != "HPCS-310P" || doc.ConditioningChannels < 2 {
			return nil, errors.New("invalid v3 HPCS conditioning protocol")
		}
	default:
		return nil, errors.New("unsupported calibration profile version")
	}
	w := doc.Wavelength
	if doc.Version == 4 {
		if len(doc.LocalResidual) != spectralChannels {
			return nil, errors.New("incomplete local spectral correction")
		}
		for i, row := range doc.LocalResidual {
			if len(row) != min(spectralChannels-1, i+LocalRadius)-max(0, i-LocalRadius)+1 {
				return nil, fmt.Errorf("incorrect local correction width at %d nm", 350+i)
			}
		}
	} else if doc.LocalResidual != nil {
		return nil, errors.New("local correction requires a v4 profile")
	}
	if !finite(w.ShiftNM) || !finite(w.Scale) || w.Scale <= 0 || !(w.SourceNM(370) > 350 && w.SourceNM(780) < 800 && w.SourceNM(370) < w.SourceNM(780)) {
		return nil, errors.New("invalid or non-monotonic wavelength calibration")
	}
	c, err := decodeCalibration(bytes.NewReader(doc.Gains), spectralChannels)
	if err != nil {
		return nil, err
	}
	c.wavelength, c.target = &w, doc.Target
	c.conditioningChannels = doc.ConditioningChannels
	c.localResidual = doc.LocalResidual
	return c, nil
}

func decodeCalibration(reader io.Reader, expected int) (*Calibration, error) {
	decoder := json.NewDecoder(reader)
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a JSON object keyed by wavelength")
	}
	calibration := Calibration{count: expected}
	count := 0
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key := token.(string)
		wavelength, err := strconv.Atoi(key)
		index := wavelength - firstWavelength
		if err != nil || strconv.Itoa(wavelength) != key || index < 0 || index >= expected {
			return nil, fmt.Errorf("invalid wavelength %q", key)
		}
		if calibration.gains[index] != 0 {
			return nil, fmt.Errorf("duplicate wavelength %s", key)
		}
		var gain float64
		if err := decoder.Decode(&gain); err != nil || gain <= 0 || !finite(gain) {
			return nil, fmt.Errorf("expected a finite positive gain at %s nm", key)
		}
		calibration.gains[index] = gain
		count++
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after calibration object")
	}
	if count != expected {
		return nil, fmt.Errorf("expected %d gains, got %d", expected, count)
	}
	return &calibration, nil
}

func optionalCalibration(paths []string) (*Calibration, error) {
	switch len(paths) {
	case 0:
		return nil, nil
	case 1:
		if paths[0] == "" {
			return nil, nil
		}
		c, err := LoadCalibration(paths[0])
		if err != nil {
			return nil, err
		}
		return c, c.CheckTarget("LMS-6000P")
	default:
		return nil, errors.New("expected at most one LMS6000 calibration file")
	}
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// ConditioningChannels returns zero for profiles without an acquisition protocol.
func (c *Calibration) ConditioningChannels() int {
	if c == nil {
		return 0
	}
	return c.conditioningChannels
}

// LocalRadius is the half-width in nm of the v4 residual operator.
const LocalRadius = 8

// Apply returns a corrected measurement. Spectrum stays in native LMS units
// (mW/m²/nm), and optical metrics are derived from the corrected spectrum.
func (c *Calibration) Apply(raw *Measure) (*Measure, error) {
	if c == nil || raw == nil || c.count == 0 || len(raw.Spectrum) != c.count {
		return nil, errors.New("spectrum does not match the calibration grid")
	}
	result := newMeasure()
	if c.conditioningChannels != 0 && raw.ConditioningChannels != c.conditioningChannels {
		return nil, errors.New("profile requires a fresh HPCS conditioning exposure at 1% on each matching source channel")
	}
	result.ConditioningChannels = raw.ConditioningChannels
	result.DeviceTime = raw.DeviceTime
	result.Calibrated = true
	var power [spectralChannels]float64
	var samples [spectralChannels]float64
	for i := range samples[:c.count] {
		key := strconv.Itoa(firstWavelength + i)
		sample, ok := raw.Spectrum[key]
		if !ok || !finite(sample) || sample < 0 {
			return nil, fmt.Errorf("invalid sample at %s nm", key)
		}
		samples[i] = sample
	}
	var aligned [spectralChannels]float64
	for i, gain := range c.gains[:c.count] {
		nm := firstWavelength + i
		sample := samples[i]
		if c.wavelength != nil {
			sample = c.wavelength.Sample(samples[:], nm)
		}
		aligned[i] = sample * gain
	}
	for i, corrected := range aligned[:c.count] {
		key := strconv.Itoa(firstWavelength + i)
		if c.localResidual != nil {
			start := max(0, i-LocalRadius)
			for j, coeff := range c.localResidual[i] {
				corrected += coeff * aligned[start+j]
			}
			if finite(corrected) {
				corrected = max(0., corrected)
			}
		}
		if !finite(corrected) {
			return nil, fmt.Errorf("invalid corrected spectrum at %s nm", key)
		}
		result.Spectrum[key] = corrected
		power[i] = corrected * 0.001 // W/m²/nm
	}
	for _, key := range []string{"Integral Time(ms)", "Peak Signal", "Dark Signal", "Compensate level"} {
		if value, ok := raw.Values[key]; ok {
			result.Values[key] = value
		}
	}
	recalculateMetrics(result.Values, power[:c.count])
	for key, value := range result.Values {
		if !finite(value) {
			return nil, fmt.Errorf("non-finite calibrated metric %q", key)
		}
	}
	return result, nil
}

// Sample linearly interpolates a validated 451-bin spectrum onto the reference grid.
func (w WavelengthCalibration) Sample(samples []float64, nm int) float64 {
	x := w.SourceNM(float64(nm)) - firstWavelength
	i := int(x)
	if i == len(samples)-1 {
		return samples[i]
	}
	return samples[i] + (x-float64(i))*(samples[i+1]-samples[i])
}
