package detect

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noisyScope is 28 days of hourly spend with a business-hours profile, a
// quieter weekend and ±30% uniform noise on every hour.
type noisyScope struct {
	start time.Time
	hours map[time.Time]float64
}

func newNoisyScope(seed uint64, days int) noisyScope {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	s := noisyScope{start: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), hours: map[time.Time]float64{}}
	for i := 0; i < days*24; i++ {
		t := s.start.Add(time.Duration(i) * time.Hour)
		base := usd(2)
		if h := t.Hour(); h >= 8 && h < 18 {
			base = usd(20)
		}
		if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday {
			base *= 0.6
		}
		s.hours[t] = base * (1 + (r.Float64()*0.6 - 0.3))
	}
	return s
}

func (s noisyScope) hour(t time.Time) float64 { return s.hours[t] }

func (s noisyScope) day(t time.Time) float64 {
	var sum float64
	for h := 0; h < 24; h++ {
		sum += s.hours[t.Add(time.Duration(h)*time.Hour)]
	}
	return sum
}

// AC5: 28 days of ±30% noise give zero candidates at Medium. This walks every
// hourly window, every daily window and every 15-minute early-signal tick the
// scheduler would evaluate, from the first day the scope has 24 hours of
// history, for 50 seeds. The floors are scaled from the scope alone (5% of
// its own median), so the statistics, not the floor, carry the result. Low
// and High are checked too: the ≥100% deviation term keeps them quiet.
func TestAC5NoiseGivesNoCandidates(t *testing.T) {
	const days = 28
	for _, sens := range []Sensitivity{SensitivityLow, SensitivityMedium, SensitivityHigh} {
		var evaluated, candidates int
		var closest float64 // highest actual/band_upper seen
		for seed := uint64(1); seed <= 50; seed++ {
			s := newNoisyScope(seed, days)
			var orgHourly, orgDaily []float64
			for i := 0; i < days*24; i++ {
				orgHourly = append(orgHourly, s.hour(s.start.Add(time.Duration(i)*time.Hour)))
			}
			for d := 0; d < days; d++ {
				orgDaily = append(orgDaily, s.day(s.start.Add(time.Duration(d)*day)))
			}
			floors := CostFloors(orgHourly, orgDaily, nil)
			require.Less(t, floors.Hourly, usd(2), "floor must not carry the test")

			judge := func(v Verdict) {
				evaluated++
				closest = max(closest, max(v.Actual, v.Projected)/v.BandUpper)
				if v.Candidate {
					candidates++
				}
			}
			for i := 24; i < days*24; i++ {
				w := s.start.Add(time.Duration(i) * time.Hour)
				b, err := SelectBaseline(BaselineInput{Granularity: GranularityHour, Window: w, FirstSeen: s.start, Value: s.hour})
				require.NoError(t, err)
				require.Equal(t, BaselineReady, b.Status)
				v, err := Robust{}.Evaluate(Input{Actual: s.hour(w), Samples: b.Samples, Floor: floors.Hourly, Sensitivity: sens, Confidence: b.Confidence})
				require.NoError(t, err)
				judge(v)
			}
			for d := 1; d < days; d++ {
				w := s.start.Add(time.Duration(d) * day)
				b, err := SelectBaseline(BaselineInput{Granularity: GranularityDay, Window: w, FirstSeen: s.start, Value: s.day})
				require.NoError(t, err)
				require.Equal(t, BaselineReady, b.Status)
				v, err := Robust{}.Evaluate(Input{Actual: s.day(w), Samples: b.Samples, Floor: floors.Daily, Sensitivity: sens, Confidence: b.Confidence})
				require.NoError(t, err)
				judge(v)

				var hourSamples [24][]float64
				for h := 0; h < 24; h++ {
					hb, err := SelectBaseline(BaselineInput{Granularity: GranularityHour, Window: w.Add(time.Duration(h) * time.Hour), FirstSeen: s.start, Value: s.hour})
					require.NoError(t, err)
					hourSamples[h] = hb.Samples
				}
				profile := HourProfile(hourSamples)
				for tick := 1; tick < 96; tick++ {
					elapsed := float64(tick) / 4
					full := tick / 4
					soFar := 0.0
					for h := 0; h < full; h++ {
						soFar += s.hour(w.Add(time.Duration(h) * time.Hour))
					}
					soFar += s.hour(w.Add(time.Duration(full)*time.Hour)) * (elapsed - float64(full))
					v, ok, err := EvaluateEarly(Robust{}, EarlyInput{
						SoFar: soFar, Profile: profile, ElapsedHours: elapsed, DailySamples: b.Samples,
						Floors: floors, Sensitivity: sens, Confidence: b.Confidence,
					})
					require.NoError(t, err)
					if ok {
						judge(v)
					}
				}
			}
		}
		t.Logf("%s: %d windows and ticks evaluated, %d candidates, closest %.2f of band_upper", sens, evaluated, candidates, closest)
		assert.Zero(t, candidates, "sensitivity %s", sens)
	}
}
