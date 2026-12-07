package detect

import "math"

// Usage is a window's totals for driver classification.
type Usage struct {
	Requests float64
	Tokens   float64
	Cost     float64
}

// ClassifyDriver explains what moved: cost = requests × tokens/request ×
// cost/token, so it compares the window with the baseline (the median of
// each total over the baseline windows) on requests (volume), tokens per
// request (size) and cost per token (mix), and returns the factor with the
// largest log-ratio (AC2, AC3, EC-6). A ratio with a zero on either side is
// skipped; if none can be computed or none rose, the driver is unknown.
func ClassifyDriver(window Usage, baseline []Usage) Driver {
	var req, tok, cost []float64
	for _, u := range baseline {
		req = append(req, u.Requests)
		tok = append(tok, u.Tokens)
		cost = append(cost, u.Cost)
	}
	base := Usage{Requests: Median(req), Tokens: Median(tok), Cost: Median(cost)}

	best, driver := 0.0, DriverUnknown
	consider := func(d Driver, wNum, wDen, bNum, bDen float64) {
		if wNum <= 0 || wDen <= 0 || bNum <= 0 || bDen <= 0 {
			return
		}
		if r := math.Log((wNum / wDen) / (bNum / bDen)); r > best {
			best, driver = r, d
		}
	}
	consider(DriverVolume, window.Requests, 1, base.Requests, 1)
	consider(DriverSize, window.Tokens, window.Requests, base.Tokens, base.Requests)
	consider(DriverMix, window.Cost, window.Tokens, base.Cost, base.Tokens)
	return driver
}
