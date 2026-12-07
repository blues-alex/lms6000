package lms6000

import (
	"math"
	"strconv"
)

type tristimulus struct{ x, y, z float64 }

func (t tristimulus) uv() (u, v float64) {
	denominator := t.x + 15*t.y + 3*t.z
	return 4 * t.x / denominator, 6 * t.y / denominator
}

func recalculateMetrics(values map[string]float64, power []float64) {
	// Exact SI constants. Multiplying by 1e-3 converts nm and mol to µmol.
	const photonFactor = 1e-3 / (6.62607015e-34 * 299792458 * 6.02214076e23)
	var xyz tristimulus
	var total, ppfd, scotopic, moment float64
	peak := 0
	for i, p := range power {
		wavelength := firstWavelength + i
		ref := spectralReference[i]
		xyz.x += p * ref[0]
		xyz.y += p * ref[1]
		xyz.z += p * ref[2]
		scotopic += p * ref[3]
		total += p
		moment += p * float64(wavelength)
		// LMS reports both PAR and PPFD over its full spectral grid.
		ppfd += p * float64(wavelength) * photonFactor
		if p > power[peak] {
			peak = i
		}
	}
	values["Ee"] = total
	values["PAR"] = total
	values["PPFD"] = ppfd
	values["E(lx)"] = 683 * xyz.y
	values["Candle E(fc)"] = values["E(lx)"] * 0.09290304
	values["CIE1931 X"], values["CIE1931 Y"], values["CIE1931 Z"] = 1000*xyz.x, 1000*xyz.y, 1000*xyz.z
	if total > 0 {
		values["Centroid"] = moment / total
		values["Peak"] = float64(firstWavelength + peak)
		if peak > 0 && peak < len(power)-1 {
			left, center, right := power[peak-1], power[peak], power[peak+1]
			if curvature := left - 2*center + right; curvature < 0 {
				values["Peak"] += 0.5 * (left - right) / curvature
			}
		}
		if left, right, ok := halfMaximum(power, peak); ok {
			values["Half width"] = right - left
			values["Center"] = (left + right) / 2
		}
	}
	if xyz.y <= 0 {
		return
	}
	values["S/P"] = (1700 * scotopic) / values["E(lx)"]
	sum := xyz.x + xyz.y + xyz.z
	x, y := xyz.x/sum, xyz.y/sum
	u, v := xyz.uv()
	values["CIE x"], values["CIE y"] = x, y
	values["CIE u"], values["CIE v"] = u, v
	values[`CIE u\"`], values[`CIE v\"`] = u, 1.5*v
	if wavelength, purity, ok := dominantWavelength(x, y); ok {
		values["Dominant"], values["Purity(%)"] = wavelength, 100*purity
	}
	if cct, duv, ok := correlatedTemperature(u, v); ok && math.Abs(duv) <= 0.05 {
		values["CCT(K)"], values["Duv"] = cct, duv
		if indices, ok := renderingIndices(power, xyz, cct); ok {
			var mean float64
			for i, index := range indices {
				values["R"+strconv.Itoa(i+1)] = index
				if i < 8 {
					mean += index / 8
				}
			}
			values["Ra"] = mean
		}
	}
}

func halfMaximum(power []float64, peak int) (left, right float64, ok bool) {
	half := power[peak] / 2
	i, j := peak, peak
	for i > 0 && power[i] >= half {
		i--
	}
	for j < len(power)-1 && power[j] >= half {
		j++
	}
	if power[i] >= half || power[j] >= half {
		return 0, 0, false
	}
	left = float64(firstWavelength+i) + (half-power[i])/(power[i+1]-power[i])
	right = float64(firstWavelength+j) - (half-power[j])/(power[j-1]-power[j])
	return left, right, true
}

// dominantWavelength intersects the xy spectral locus using equal-energy white.
// A negative result denotes the complementary wavelength for purple colours.
func dominantWavelength(x, y float64) (wavelength, purity float64, ok bool) {
	const white = 1.0 / 3
	dx, dy := x-white, y-white
	if math.Hypot(dx, dy) < 1e-12 {
		return 0, 0, false
	}
	intersect := func(i, j int) (distance, fraction float64) {
		a, b := spectralReference[i], spectralReference[j]
		sa, sb := a[0]+a[1]+a[2], b[0]+b[1]+b[2]
		ax, ay := a[0]/sa-white, a[1]/sa-white
		sx, sy := b[0]/sb-white-ax, b[1]/sb-white-ay
		det := dx*sy - dy*sx
		return (ax*sy - ay*sx) / det, (ax*dy - ay*dx) / det
	}
	const low, high = 360 - firstWavelength, 800 - firstWavelength
	if distance, fraction := intersect(low, high); distance > 0 && fraction >= 0 && fraction <= 1 {
		for i := low; i < high; i++ {
			if opposite, f := intersect(i, i+1); opposite < 0 && f >= 0 && f <= 1 {
				return -(float64(firstWavelength+i) + f), math.Min(1, 1/distance), true
			}
		}
	}
	for i := low; i < high; i++ {
		if distance, fraction := intersect(i, i+1); distance > 0 && fraction >= 0 && fraction <= 1 {
			return float64(firstWavelength+i) + fraction, math.Min(1, 1/distance), true
		}
	}
	return 0, 0, false
}

func correlatedTemperature(u, v float64) (cct, duv float64, ok bool) {
	var previousDistance, previousU, previousV float64
	for i, line := range isoTemperatureLines {
		length := math.Hypot(1, line[3])
		dirU, dirV := 1/length, line[3]/length
		distance := -(u-line[1])*dirV + (v-line[2])*dirU
		if distance <= 0 {
			if i == 0 || previousDistance <= 0 {
				return 0, 0, false
			}
			previous := isoTemperatureLines[i-1]
			f := previousDistance / (previousDistance - distance)
			mired := previous[0] + f*(line[0]-previous[0])
			locusU, locusV := previous[1]+f*(line[1]-previous[1]), previous[2]+f*(line[2]-previous[2])
			a, b := previousU+f*(dirU-previousU), previousV+f*(dirV-previousV)
			return 1e6 / mired, -((u-locusU)*a + (v-locusV)*b) / math.Hypot(a, b), mired > 0
		}
		previousDistance, previousU, previousV = distance, dirU, dirV
	}
	return 0, 0, false
}

// renderingIndices uses the CIE 13.3 UVW method and includes TCS15 from CIE 253:2024.
func renderingIndices(power []float64, test tristimulus, cct float64) (indices [15]float64, ok bool) {
	if cct > 25000 {
		return indices, false
	}
	var reference tristimulus
	var testSamples, referenceSamples [15]tristimulus
	var m1, m2 float64
	if cct >= 5000 {
		t := 1000 / cct
		x := ((-4.607*t+2.9678)*t+0.09911)*t + 0.244063
		if cct > 7000 {
			x = ((-2.0064*t+1.9018)*t+0.24748)*t + 0.237040
		}
		y := -3*x*x + 2.87*x - 0.275
		m := 0.0241 + 0.2562*x - 0.7341*y
		m1, m2 = (-1.3515-1.7703*x+5.9114*y)/m, (0.03-31.4424*x+30.0717*y)/m
	}
	for i, ref := range spectralReference[:len(power)] {
		wavelength := float64(firstWavelength + i)
		refPower := ref[4] + m1*ref[5] + m2*ref[6]
		if cct < 5000 {
			refPower = math.Pow(560/wavelength, 5) / math.Expm1(1.4388e7/(wavelength*cct))
		}
		reference.x += refPower * ref[0]
		reference.y += refPower * ref[1]
		reference.z += refPower * ref[2]
		for j := range indices {
			a, b := power[i]*ref[7+j], refPower*ref[7+j]
			testSamples[j].x += a * ref[0]
			testSamples[j].y += a * ref[1]
			testSamples[j].z += a * ref[2]
			referenceSamples[j].x += b * ref[0]
			referenceSamples[j].y += b * ref[1]
			referenceSamples[j].z += b * ref[2]
		}
	}
	cd := func(u, v float64) (c, d float64) { return (4 - u - 10*v) / v, (1.708*v + 0.404 - 1.481*u) / v }
	uRef, vRef := reference.uv()
	uTest, vTest := test.uv()
	if math.Hypot(uRef-uTest, vRef-vTest) > 0.0054 {
		return indices, false
	}
	cRef, dRef := cd(uRef, vRef)
	cTest, dTest := cd(uTest, vTest)
	for j := range indices {
		c, d := cd(testSamples[j].uv())
		c, d = c*cRef/cTest, d*dRef/dTest
		denominator := 16.518 + 1.481*c - d
		u, v := (10.872+0.404*c-4*d)/denominator, 5.52/denominator
		ur, vr := referenceSamples[j].uv()
		w := 25*math.Cbrt(100*testSamples[j].y/test.y) - 17
		wr := 25*math.Cbrt(100*referenceSamples[j].y/reference.y) - 17
		du := 13 * (w*(u-uRef) - wr*(ur-uRef))
		dv := 13 * (w*(v-vRef) - wr*(vr-vRef))
		indices[j] = 100 - 4.6*math.Hypot(math.Hypot(du, dv), w-wr)
		if !finite(indices[j]) {
			return indices, false
		}
	}
	return indices, true
}
