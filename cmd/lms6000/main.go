package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/blues-alex/lms6000"
)

func run(path, calibrationFile string, infoOnly, stored bool, integration time.Duration) error {
	if (infoOnly || stored) && integration != 0 {
		return fmt.Errorf("-integration requires a new measurement")
	}
	instrument, err := lms6000.OpenSerial(path, calibrationFile)
	if err != nil {
		return err
	}
	defer instrument.Close()
	if integration != 0 {
		if err := instrument.SetTimeAverage(integration); err != nil {
			return err
		}
	}
	duration, mode, err := instrument.GetIntegrationSettings()
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "LMS-6000P on %s, integration setting %s (mode %d)\n", path, duration, mode)
	if infoOnly {
		return nil
	}
	var measure *lms6000.Measure
	if stored {
		measure, err = instrument.ReadStoredMeasure()
	} else {
		measure, err = instrument.GetMeasure()
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Frame time: %s, integration: %g ms, peak signal: %g\n", measure.DeviceTime.Format(time.DateTime), measure.Values["Integral Time(ms)"], measure.Values["Peak Signal"])
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(measure)
}

func main() {
	port := flag.String("port", "/dev/ttyACM0", "LMS6000 serial port")
	info := flag.Bool("info", false, "identify the device without starting a measurement")
	stored := flag.Bool("stored", false, "read the last stored frame without starting a measurement")
	integration := flag.Duration("integration", 0, "set manual integration before a new measurement (e.g. 500ms); default preserves device settings")
	calibration := flag.String("calibration", "", "JSON file with per-wavelength calibration gains")
	flag.Parse()
	if err := run(*port, *calibration, *info, *stored, *integration); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
