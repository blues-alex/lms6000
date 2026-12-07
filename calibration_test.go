package lms6000

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCalibrationFromConstructor(t *testing.T) {
	gains := make(map[string]float64, spectralChannels)
	for wavelength := 350; wavelength <= 800; wavelength++ {
		gains[strconv.Itoa(wavelength)] = 2
	}
	contents, err := json.Marshal(gains)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "calibration.json")
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	frame, err := os.ReadFile("testdata/lms6000p-frame.bin")
	if err != nil {
		t.Fatal(err)
	}
	for _, files := range [][]string{nil, {path}} {
		device := &measureDevice{t: t, exchanges: []measureExchange{
			{GET_TIME_AVERAVE, []byte{0x8c, 0x05, 0x40, 0x42, 0x0f, 0, 0}},
			{GET_DATA, testMeasureFrame("2026-12-04\x0018:45:59\x00", 100)},
			{START_MEASURE, START_MEASURE[:2]},
			{GET_DATA, frame},
		}}
		lms, err := NewLMS6000(device, files...)
		if err != nil {
			t.Fatal(err)
		}
		measurement, err := lms.GetMeasure()
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			if measurement.Calibrated || measurement.Values["E(lx)"] != 96.06836700439453 {
				t.Fatalf("unexpected raw illuminance %v", measurement.Values["E(lx)"])
			}
			continue
		}
		if !measurement.Calibrated || measurement.Spectrum["350"] != 2*0.0005173998069949448 || math.Abs(measurement.Values["E(lx)"]-192.06675524) > 1e-6 {
			t.Fatalf("unexpected calibrated spectrum or illuminance %v", measurement.Values["E(lx)"])
		}
		if math.Abs(measurement.Values["CCT(K)"]-6025.33913) > 0.01 || measurement.Values["Integral Time(ms)"] != 1000 {
			t.Fatalf("unexpected CCT or integration time: %v K, %v ms", measurement.Values["CCT(K)"], measurement.Values["Integral Time(ms)"])
		}
		if math.Abs(measurement.Values["PPFD"]-2.642078071380303) > 1e-9 || math.Abs(measurement.Values["PAR"]-0.5866109121324626) > 1e-9 {
			t.Fatal("calibrated PPFD and PAR must use the full 350–800 nm spectrum")
		}
		encoded, err := json.Marshal(measurement)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil || len(fields) != 54 || string(fields["SDCM"]) != "null" {
			t.Fatalf("unexpected calibrated JSON: %d fields, SDCM=%s, error=%v", len(fields), fields["SDCM"], err)
		}
	}
}

func TestInvalidCalibration(t *testing.T) {
	for _, input := range []string{`{}`, `{"350":1,"350":2}`, `{"349":1}`, `{"350":null}`, `{"350":-1}`, `{"350":1e500}`, `{"350":1} []`} {
		if _, err := decodeCalibration(strings.NewReader(input), spectralChannels); err == nil {
			t.Errorf("accepted invalid calibration %s", input)
		}
	}
}

func TestWavelengthCalibrationDirectionAndEdges(t *testing.T) {
	w := WavelengthCalibration{ShiftNM: -4.5, Scale: 1}
	samples := make([]float64, 451)
	for i := range samples {
		samples[i] = float64(350 + i)
	}
	for nm, want := range map[int]float64{350: 350, 360: 362.25, 575: 579.5, 790: 792.25, 800: 800} {
		if got := w.Sample(samples, nm); got != want {
			t.Fatalf("sample at %d = %g, want %g", nm, got, want)
		}
	}
	p := CalibrationProfile{Version: 2, Target: "HPCS-310P", Reference: "LMS-6000P", Wavelength: w, Gains: map[string]float64{}}
	for i := range samples {
		p.Gains[strconv.Itoa(350+i)] = 1
	}
	for _, shift := range []float64{-4.5, -30, 30} {
		p.Wavelength.ShiftNM = shift
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		c, err := ReadCalibrationThrough(strings.NewReader(string(data)), 800)
		if shift == -4.5 {
			if err != nil || c.CheckTarget("LMS-6000P") == nil {
				t.Fatalf("directional profile: %v", err)
			}
		} else if err == nil {
			t.Fatal("accepted non-monotonic wavelength mapping")
		}
	}
}

func TestV3ProfileRequiresMatchingConditioning(t *testing.T) {
	gains := make(map[string]float64, spectralChannels)
	for i := range spectralChannels {
		gains[strconv.Itoa(firstWavelength+i)] = 1
	}
	profile := CalibrationProfile{Version: 3, Target: "HPCS-310P", Reference: "LMS-6000P", Wavelength: WavelengthCalibration{Scale: 1}, Gains: gains, ConditioningChannels: 14}
	b, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	c, err := ReadCalibrationThrough(strings.NewReader(string(b)), 800)
	if err != nil {
		t.Fatal(err)
	}
	for _, channels := range []int{0, 13, 14} {
		_, err := c.Apply(&Measure{Spectrum: gains, ConditioningChannels: channels})
		if (err == nil) != (channels == 14) {
			t.Fatalf("conditioning channels %d: %v", channels, err)
		}
	}
}

func TestBlackbodyMetrics(t *testing.T) {
	var power [spectralChannels]float64
	for index := range power {
		wavelength := float64(firstWavelength + index)
		power[index] = math.Pow(560/wavelength, 5) / math.Expm1(1.438776877e7/(wavelength*3000))
	}
	values := make(map[string]float64)
	recalculateMetrics(values, power[:])
	if math.Abs(values["CCT(K)"]-3000) > 1 || math.Abs(values["Ra"]-100) > 0.1 || math.Abs(values["R15"]-100) > 0.1 {
		t.Fatalf("unexpected blackbody CCT or CRI: %v K, Ra=%v, R15=%v", values["CCT(K)"], values["Ra"], values["R15"])
	}
}
