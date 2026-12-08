package trafficgen

import (
	"fmt"
	"time"
)

// Sim prices. The model names cannot match a real vendor's, so the rows
// never mix with real pricing.
var (
	priceStandard = Price{Model: "sim-standard", Vendor: "openai", Currency: "USD", CPIT: 0.00001, CPT: 0.00003}
	pricePremium  = Price{Model: "sim-premium", Vendor: "openai", Currency: "USD", CPIT: 0.0001, CPT: 0.0003}
	priceEUR      = Price{Model: "sim-standard-eur", Vendor: "openai", Currency: "EUR", CPIT: 0.00001, CPT: 0.00003}
	priceNone     = Price{Model: "sim-unpriced", Vendor: "openai", Currency: "USD"}
)

// base is an App's usual traffic: 20 requests an hour at about $0.25 each,
// about $5 an hour over a day, with the hour-of-day profile and +-10%
// hourly noise on the request size.
func base(app, llm string, p Price) stream {
	return stream{app: app, llm: llm, price: p, requests: 20, prompt: 15000, output: 3334, diurnal: true, noise: 0.1}
}

// volumeAt multiplies the request count by m in the hours in [from, to).
func volumeAt(from, to time.Time, m float64) func(time.Time) hourShape {
	return func(h time.Time) hourShape {
		if !h.Before(from) && h.Before(to) {
			return hourShape{volume: m, size: 1}
		}
		return normal
	}
}

var scenarios = map[string]Scenario{}

func register(name, expect string, build func(g *gen)) {
	scenarios[name] = Scenario{Name: name, Expect: expect, build: build}
}

func init() {
	register("steady",
		"No anomaly: one App at about $5/h for the history and the event day.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			g.run(s, g.event, g.event.Add(24*time.Hour), steadily)
			g.evaluateOnce(g.event, g.event.Add(24*time.Hour), g.event.Add(24*time.Hour+Grace))
		})

	register("spike",
		"One hourly anomaly on the App at event+12h (about 4x, driver volume); the org and LLM candidates are suppressed into its related scopes.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			spike := g.event.Add(12 * time.Hour)
			g.run(s, g.event, spike.Add(time.Hour), volumeAt(spike, spike.Add(time.Hour), 4))
			g.evaluateHours(spike, spike.Add(time.Hour))
		})

	register("model_switch",
		"Hourly anomalies on the App from event+0h: same requests and sizes on a 10x pricier model, driver mix (cost per token).",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			premium := g.price(pricePremium)
			end := g.event.Add(6 * time.Hour)
			g.run(s, g.event, end, func(time.Time) hourShape { return hourShape{volume: 1, size: 1, price: &premium} })
			g.evaluateHours(g.event, end)
		})

	register("loop",
		"Hourly anomalies on the App for event+0h..6h: 8x the requests at the usual size (a looping agent), driver volume.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			end := g.event.Add(6 * time.Hour)
			g.run(s, g.event, end, volumeAt(g.event, end, 8))
			g.evaluateHours(g.event, end)
		})

	register("idle",
		"An hourly anomaly on the idle App at event+12h reported as new activity (expected 0); the busy App stays in band.",
		func(g *gen) {
			p := g.price(priceStandard)
			llm := g.llm("llm", p)
			busy := base(g.app("app-busy"), llm, p)
			idle := base(g.app("app-idle"), llm, p)
			g.history(busy)
			// One request on the first day gives the idle App its history.
			g.emit(idle.app, llm, p, g.ds.Start.Add(time.Hour), idle.prompt, idle.output)
			wake := g.event.Add(12 * time.Hour)
			g.run(busy, g.event, wake.Add(time.Hour), steadily)
			g.run(idle, wake, wake.Add(time.Hour), steadily)
			g.evaluateHours(wake, wake.Add(time.Hour))
		})

	register("flapping",
		"Event+8h..16h alternates 4x and normal hours: one anomaly opens at event+8h and is updated, never re-opened; in-band hours never reach 3 in a row, so it does not resolve.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			from, to := g.event.Add(8*time.Hour), g.event.Add(16*time.Hour)
			g.run(s, g.event, to, func(h time.Time) hourShape {
				if !h.Before(from) && int(h.Sub(from)/time.Hour)%2 == 0 {
					return hourShape{volume: 4, size: 1}
				}
				return normal
			})
			g.evaluateHours(from, to)
		})

	register("multi_currency",
		"One EUR hourly anomaly on the App at event+12h (4x); its USD spend stays in band; the currencies are never added together.",
		func(g *gen) {
			app := g.app("app")
			usd := base(app, g.llm("llm-usd", g.price(priceStandard)), priceStandard)
			eur := base(app, g.llm("llm-eur", g.price(priceEUR)), priceEUR)
			g.history(usd)
			g.history(eur)
			spike := g.event.Add(12 * time.Hour)
			g.run(usd, g.event, spike.Add(time.Hour), steadily)
			g.run(eur, g.event, spike.Add(time.Hour), volumeAt(spike, spike.Add(time.Hour), 4))
			g.evaluateHours(spike, spike.Add(time.Hour))
		})

	register("new_app",
		"A new_spender anomaly (confidence low) on the new App, first seen at event+9h, once its spend reaches the $5 daily floor; raised at most once.",
		func(g *gen) {
			p := g.price(priceStandard)
			llm := g.llm("llm", p)
			old := base(g.app("app-old"), llm, p)
			g.history(old)
			first, end := g.event.Add(9*time.Hour), g.event.Add(12*time.Hour)
			g.run(old, g.event, end, steadily)
			// $3 an hour from its first hour.
			fresh := stream{app: g.app("app-new"), llm: llm, price: p, requests: 12, prompt: 15000, output: 3334}
			g.run(fresh, first, end, steadily)
			g.evaluateHours(first, end)
		})

	register("tiny_org",
		"An hourly anomaly at event+12h: an org at $0.20/h reaching $1.50/h clears the $1 hourly floor (TAS-63 AC6).",
		func(g *gen) {
			p := g.price(priceStandard)
			// 4 requests an hour at $0.05: $0.20 an hour, flat.
			s := stream{app: g.app("app"), llm: g.llm("llm", p), price: p, requests: 4, prompt: 2000, output: 1000, noise: 0.05}
			g.history(s)
			spike := g.event.Add(12 * time.Hour)
			g.run(s, g.event, spike.Add(time.Hour), volumeAt(spike, spike.Add(time.Hour), 7.5))
			g.evaluateHours(spike, spike.Add(time.Hour))
		})

	register("large_org",
		"40 Apps at about $50/h each (about $48k/day, hourly floor about $100): at event+12h app-02 (6x) raises, app-01 (2x, excess about $50) stays under the floor; no org anomaly.",
		func(g *gen) {
			p := g.price(priceStandard)
			llm := g.llm("llm", p)
			spike := g.event.Add(12 * time.Hour)
			for i := 1; i <= 40; i++ {
				// 2 requests an hour at $25.
				s := stream{app: g.app(fmt.Sprintf("app-%02d", i)), llm: llm, price: p,
					requests: 2, prompt: 1_000_000, output: 500_000, diurnal: true, noise: 0.1}
				g.history(s)
				m := 1.0
				switch i {
				case 1:
					m = 2
				case 2:
					m = 6
				}
				g.run(s, g.event, spike.Add(time.Hour), volumeAt(spike, spike.Add(time.Hour), m))
			}
			g.evaluateHours(spike, spike.Add(time.Hour))
		})

	register("early_signal",
		"At event+8h an early_signal anomaly projects about 5x the day's expected spend; the latest complete hour (event+6h, due at event+7h05) also raises an hourly anomaly.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			end := g.event.Add(8 * time.Hour)
			g.run(s, g.event, end, volumeAt(g.event, end, 5))
			g.evaluateOnce(g.event, end, end)
		})

	register("early_signal_confirmed",
		"25x the usual spend at event+7h, then 2x for the rest of the day: the early signal at event+8h (before the 7h hour is due) projects above the daily band, and the completed day confirms it as the daily anomaly.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			burst := g.event.Add(7 * time.Hour)
			end := g.event.Add(24 * time.Hour)
			g.run(s, g.event, end, func(h time.Time) hourShape {
				switch {
				case h.Equal(burst):
					return hourShape{volume: 25, size: 1}
				case h.After(burst):
					return hourShape{volume: 2, size: 1}
				}
				return normal
			})
			g.evaluateOnce(g.event, end, burst.Add(time.Hour))
		})

	register("early_signal_fades",
		"25x the usual spend at event+7h, then nothing: the early signal at event+8h projects above the daily band, and the day ends in band (projection_not_met).",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			burst := g.event.Add(7 * time.Hour)
			g.run(s, g.event, burst.Add(time.Hour), volumeAt(burst, burst.Add(time.Hour), 25))
			g.evaluateOnce(g.event, burst.Add(time.Hour), burst.Add(time.Hour))
		})

	register("relapse",
		"4x at event+8h..10h, normal for 4 hours, 4x again at event+14h..16h: the anomaly resolves back in band after three quiet hours and is reopened as an escalation within 24 hours (EC-21), not raised again.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			g.history(s)
			first, second := g.event.Add(8*time.Hour), g.event.Add(14*time.Hour)
			end := second.Add(2 * time.Hour)
			g.run(s, g.event, end, func(h time.Time) hourShape {
				if (!h.Before(first) && h.Before(first.Add(2*time.Hour))) || !h.Before(second) {
					return hourShape{volume: 4, size: 1}
				}
				return normal
			})
			g.evaluateHours(first, end)
		})

	register("large_request",
		"An hourly anomaly at event+12h from one 2M-token request ($20) among the usual traffic, driver size (tokens per request).",
		func(g *gen) {
			p := g.price(priceStandard)
			s := base(g.app("app"), g.llm("llm", p), p)
			g.history(s)
			hour := g.event.Add(12 * time.Hour)
			g.run(s, g.event, hour.Add(time.Hour), steadily)
			g.emit(s.app, s.llm, p, hour.Add(30*time.Minute), 2_000_000, 0)
			g.evaluateHours(hour, hour.Add(time.Hour))
		})

	// Unpriced traffic is judged on tokens, then requests (cost is 0 in
	// the window and the baseline); one candidate per window keeps the
	// first metric that breaches: cost, then tokens, then requests. Each
	// scenario breaches one metric only. Baseline: 10 requests an hour of
	// 1,200 tokens (12k tokens an hour); bands with the proposed floors:
	// about 60 requests and 62k tokens an hour.
	register("unpriced",
		"A requests anomaly on the App at event+12h (cost 0 in the window and baseline, no price): 200 small requests against 10 clear the 50 requests/h floor, while tokens (about 24k against 12k) stay under their 50k/h floor.",
		func(g *gen) {
			p := g.price(priceNone)
			s := stream{app: g.app("app"), llm: g.llm("llm", p), price: p, requests: 10, prompt: 1000, output: 200, noise: 0.1}
			g.history(s)
			spike := g.event.Add(12 * time.Hour)
			g.run(s, g.event, spike.Add(time.Hour), func(h time.Time) hourShape {
				if h.Equal(spike) {
					return hourShape{volume: 20, size: 0.1}
				}
				return normal
			})
			g.evaluateHours(spike, spike.Add(time.Hour))
		})

	register("unpriced_tokens",
		"A tokens anomaly on the App at event+12h (cost 0 in the window and baseline, no price): the usual 10 requests at 20x the size, about 240k tokens against 12k, clear the 50k tokens/h floor; requests stay in band.",
		func(g *gen) {
			p := g.price(priceNone)
			s := stream{app: g.app("app"), llm: g.llm("llm", p), price: p, requests: 10, prompt: 1000, output: 200, noise: 0.1}
			g.history(s)
			spike := g.event.Add(12 * time.Hour)
			g.run(s, g.event, spike.Add(time.Hour), func(h time.Time) hourShape {
				if h.Equal(spike) {
					return hourShape{volume: 1, size: 20}
				}
				return normal
			})
			g.evaluateHours(spike, spike.Add(time.Hour))
		})

	register("no_noise",
		"No candidates (TAS-63 AC5): one App at about $5/h with +-30% hourly noise for the whole history; evaluated at every hour of its last day.",
		func(g *gen) {
			s := base(g.app("app"), g.llm("llm", g.price(priceStandard)), priceStandard)
			s.noise = 0.3
			g.history(s)
			g.evaluateHours(g.event.Add(-24*time.Hour), g.event)
		})
}
