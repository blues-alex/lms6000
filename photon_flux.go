package lms6000

import (
	"fmt"
	"strconv"
)

// PhotonFlux integrates a spectrum in mW/(m²·nm) on the 1 nm grid, including
// both endpoints. It returns µmol/(m²·s).
func PhotonFlux(spectrum map[string]float64, first, last int) (float64, error) {
	if first < 350 || last > 800 || first > last {
		return 0, fmt.Errorf("invalid photon flux band %d–%d nm", first, last)
	}
	const factor = 1e-6 / (6.62607015e-34 * 299792458 * 6.02214076e23)
	var flux float64
	for nm := first; nm <= last; nm++ {
		value, ok := spectrum[strconv.Itoa(nm)]
		if !ok || !finite(value) {
			return 0, fmt.Errorf("missing or non-finite spectrum at %d nm", nm)
		}
		flux += value * (float64(nm) * factor)
	}
	if !finite(flux) || flux < 0 {
		return 0, fmt.Errorf("invalid photon flux in %d–%d nm: %g", first, last, flux)
	}
	return flux, nil
}
