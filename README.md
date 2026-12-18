# LMS-6000P

[Русская документация](README.ru.md) · [Protocol](docs/) · [Apache-2.0](LICENSE) · [Colour data license](colour-data-LICENSE)

Go driver and command-line reader for the LMS-6000P spectrometer. Requires Go 1.24.1 or later.

```sh
go get github.com/blues-alex/lms6000@v0.1.0
```

## Read one spectrum

```go
import "github.com/blues-alex/lms6000"

func read(path string) (*lms6000.Measure, error) {
    instrument, err := lms6000.OpenSerial(path)
    if err != nil { return nil, err }
    defer instrument.Close()
    return instrument.GetMeasure()
}
```

Keep one connection open for a series. `OpenSerial` checks the device at 115200 baud. The first acquisition waits out a 30 s startup guard to avoid picking up a previous exposure. `GetMeasure` takes a baseline and waits up to 30 s after starting for a newer device timestamp. Avoid other programs or front-panel starts during acquisition. `ReadStoredMeasure` reads the last frame without starting an exposure. On `ErrConnectionLost`, close and reopen the port.

**Migration:** replace `NewLMS6000(path, baud)` with `OpenSerial(path)`. `NewLMS6000(device)` accepts an idle, exclusively owned `SerialDevice` with bounded I/O and complete replies from `ReadMessage`. Continuous acquisition is unsupported.

## Data and calibration

The 2964-byte frame contains 53 metrics (`Values`, including `PPFD`, `CCT(K)` and `E(lx)`) and 451 spectral samples. `Spectrum` maps decimal wavelength strings `"350"` through `"800"` to mW/(m²·nm). `PhotonFlux(m.Spectrum, 350, 800)` returns the integral in µmol/(m²·s) and an error. Both endpoints are included. Marshal a `*Measure` to get top-level metrics and a `spectrum` object.

By default the driver returns device readings. `OpenSerial(path, profilePath)` accepts a JSON object with a positive gain for each wavelength or a v2 profile targeting `LMS-6000P`. Calibration recomputes optical metrics and sets `Calibrated`; unavailable metrics appear as `null` in JSON. The shared profile loader also supports v3/v4 profiles for HPCS-310P.

## CLI and tests

From the repository root, substitute your serial device path:

```sh
go run ./cmd/lms6000 -port /dev/ttyACM0 -info
go run ./cmd/lms6000 -port /dev/ttyACM0 > lms6000-measure.json
```

Use `-stored` for the last frame, `-integration 500ms` to set manual integration before a new exposure, or `-calibration profile.json` for correction. Diagnostics go to stderr. Run `go test -race ./...` and `go vet ./...` without hardware.
