package returnsperformance_test

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/customer-returns/internal/domain/returnsperformance"
)

var propNow = time.Date(2026, 11, 8, 15, 30, 0, 0, time.UTC)

func propDay(t *rapid.T, label string) time.Time {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, rapid.IntRange(0, 900).Draw(t, label))
}

// checkAcceptedRange: [from 00:00 UTC, day after to), whose first and last day print back as the raw parameters.
func checkAcceptedRange(rt *rapid.T, r returnsperformance.Range, from, to time.Time, days int) {
	if !r.From.Equal(from) || !r.To.Equal(to.AddDate(0, 0, 1)) || r.FirstDay() != from.Format("2006-01-02") || r.LastDay() != to.Format("2006-01-02") {
		rt.Fatalf("range [%v, %v) for %v..%v", r.From, r.To, from, to)
	}
	if got := int(r.To.Sub(r.From) / (24 * time.Hour)); got != days {
		rt.Fatalf("%d days in the range, want %d", got, days)
	}
}

// TestParseRangeProp: with both bounds given, the range is accepted exactly when from <= to and it spans at most
// 366 days; an accepted range is half-open and prints back as the raw parameters, and a rejection is always one of
// the four parameter errors.
func TestParseRangeProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		from := propDay(rt, "from")
		// the span is drawn around the 366 day boundary, so 365, 366 and 367 days are all reached
		to := from.AddDate(0, 0, rapid.OneOf(rapid.IntRange(-3, 400), rapid.SampledFrom([]int{364, 365, 366})).Draw(rt, "span"))
		r, err := returnsperformance.ParseRange(from.Format("2006-01-02"), to.Format("2006-01-02"), propNow)
		days := int(to.Sub(from)/(24*time.Hour)) + 1
		switch {
		case from.After(to):
			if !errors.Is(err, returnsperformance.ErrInvertedRange) {
				rt.Fatalf("from %v after to %v: %v", from, to, err)
			}
		case days > 366: // the documented bound: a range of more than 366 days is refused
			if !errors.Is(err, returnsperformance.ErrRangeTooLarge) {
				rt.Fatalf("%d days accepted or misclassified: %v", days, err)
			}
		case err != nil:
			rt.Fatalf("a %d day range was refused: %v", days, err)
		default:
			checkAcceptedRange(rt, r, from, to, days)
		}
		if err != nil && !returnsperformance.IsParameterError(err) {
			rt.Fatalf("%v is not a parameter error", err)
		}
	})
}

// TestParseRangeDefaultsProp: omitted bounds give DefaultDays days, ending on `to` or on today's UTC day.
func TestParseRangeDefaultsProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := propNow.Add(time.Duration(rapid.IntRange(0, 24*400).Draw(rt, "hours")) * time.Hour).In(time.FixedZone("z", rapid.IntRange(-12, 14).Draw(rt, "off")*3600))
		last := now.UTC().Truncate(24 * time.Hour)
		toRaw := ""
		if rapid.Bool().Draw(rt, "withTo") {
			last = propDay(rt, "to")
			toRaw = last.Format("2006-01-02")
		}
		r, err := returnsperformance.ParseRange("", toRaw, now)
		if err != nil {
			rt.Fatalf("defaults refused: %v", err)
		}
		if r.LastDay() != last.Format("2006-01-02") || int(r.To.Sub(r.From)/(24*time.Hour)) != returnsperformance.DefaultDays() {
			rt.Fatalf("range [%v, %v), want %d days ending %v", r.From, r.To, returnsperformance.DefaultDays(), last)
		}
	})
}

// FuzzParseRange: any pair of strings never panics; an accepted range is non-empty, whole UTC days, at most
// MaxDays long; a rejection is a parameter error.
func FuzzParseRange(f *testing.F) {
	for _, s := range [][2]string{{"", ""}, {"2026-11-01", "2026-11-30"}, {"2026-12-01", "2026-11-01"}, {"0000-01-01", "9999-12-31"}, {"x", ""}, {"", "2026-02-30"}} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, from, to string) {
		r, err := returnsperformance.ParseRange(from, to, propNow)
		if err != nil {
			if !returnsperformance.IsParameterError(err) {
				t.Fatalf("ParseRange(%q, %q): %v is not a parameter error", from, to, err)
			}
			return
		}
		days := r.To.Sub(r.From)
		if days <= 0 || days > time.Duration(returnsperformance.MaxDays())*24*time.Hour || days%(24*time.Hour) != 0 || !r.From.Equal(r.From.Truncate(24*time.Hour)) {
			t.Fatalf("ParseRange(%q, %q) = [%v, %v)", from, to, r.From, r.To)
		}
	})
}

func propReasonCounts(t *rapid.T) []returnsperformance.ReasonCount {
	reasons := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"DEFECTIVE", "NOT_AS_DESCRIBED", "WRONG_ITEM", "NOT_NEEDED", "OTHER", "X1", "X2"}), 0, 7, func(s string) string { return s }).Draw(t, "reasons")
	out := make([]returnsperformance.ReasonCount, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, returnsperformance.ReasonCount{Reason: r, Count: rapid.IntRange(0, 50).Draw(t, "count")})
	}
	return out
}

// checkParetoRows: rows in rank order, shares over the total of ALL counts, cumulative shares running.
func checkParetoRows(rt *rapid.T, got []returnsperformance.ParetoRow, total int) {
	run, cum := 0, 0.0
	for i, row := range got {
		run += row.Returns
		if i > 0 {
			prev := got[i-1]
			if row.Returns > prev.Returns || (row.Returns == prev.Returns && row.Reason < prev.Reason) {
				rt.Fatalf("row %d (%s %d) is out of rank after (%s %d)", i, row.Reason, row.Returns, prev.Reason, prev.Returns)
			}
		}
		if row.Share < 0 || row.Share > 1 || row.CumulativeShare < cum-1e-12 || row.CumulativeShare > 1+1e-12 {
			rt.Fatalf("row %d shares %v / %v after %v", i, row.Share, row.CumulativeShare, cum)
		}
		cum = row.CumulativeShare
		if total > 0 && math.Abs(row.Share-float64(row.Returns)/float64(total)) > 1e-12 {
			rt.Fatalf("share %v for %d of %d", row.Share, row.Returns, total)
		}
		if total > 0 && math.Abs(row.CumulativeShare-float64(run)/float64(total)) > 1e-12 {
			rt.Fatalf("cumulative share %v, running %d of %d", row.CumulativeShare, run, total)
		}
	}
}

// TestReasonParetoProp: at most five rows (ParetoLimit), ranked by count descending then reason ascending, shares
// over the total of ALL counts, cumulative shares running and non-decreasing, the input untouched and the order of
// the input irrelevant.
func TestReasonParetoProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		counts := propReasonCounts(rt)
		orig := slices.Clone(counts)
		got := returnsperformance.ReasonPareto(counts)
		if !reflect.DeepEqual(counts, orig) {
			rt.Fatalf("the input was modified")
		}
		if got == nil || len(got) != min(len(counts), 5) {
			rt.Fatalf("%d rows for %d reasons", len(got), len(counts))
		}
		total := 0
		for _, c := range counts {
			total += c.Count
		}
		checkParetoRows(rt, got, total)
		if len(counts) <= 5 && total > 0 && math.Abs(got[len(got)-1].CumulativeShare-1) > 1e-9 {
			rt.Fatalf("an untruncated Pareto ends at %v, want 1", got[len(got)-1].CumulativeShare)
		}
		if !reflect.DeepEqual(returnsperformance.ReasonPareto(rapid.Permutation(counts).Draw(rt, "perm")), got) {
			rt.Fatalf("the Pareto depends on the order of the input")
		}
	})
}

// TestPercentileProp: the continuous percentile is within [min, max], equals them at p=0 and p=1, never decreases
// with p, ignores the order of the values and leaves them untouched.
func TestPercentileProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		values := rapid.SliceOfN(rapid.Float64Range(-1e6, 1e6), 1, 30).Draw(rt, "values")
		orig := slices.Clone(values)
		lo, hi := slices.Min(values), slices.Max(values)
		p, q := rapid.Float64Range(0, 1).Draw(rt, "p"), rapid.Float64Range(0, 1).Draw(rt, "q")
		if p > q {
			p, q = q, p
		}
		a, b := returnsperformance.Percentile(values, p), returnsperformance.Percentile(values, q)
		if a < lo-1e-6 || b > hi+1e-6 || a > b+1e-6 {
			rt.Fatalf("P(%v)=%v P(%v)=%v outside [%v, %v] or decreasing", p, a, q, b, lo, hi)
		}
		if returnsperformance.Percentile(values, 0) != lo || returnsperformance.Percentile(values, 1) != hi {
			rt.Fatalf("P0 / P1 are not the extremes")
		}
		if !reflect.DeepEqual(values, orig) {
			rt.Fatalf("the input was sorted in place")
		}
		if got := returnsperformance.Percentile(rapid.Permutation(values).Draw(rt, "perm"), p); math.Abs(got-a) > 1e-6 {
			rt.Fatalf("order changed the percentile: %v vs %v", got, a)
		}
	})
}

// TestPercentileInterpolatesProp: between two values the percentile is the straight line from the first to the
// second (the continuous definition, as Postgres' percentile_cont), so p=0.5 is the midpoint.
func TestPercentileInterpolatesProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := rapid.Float64Range(-1e6, 1e6).Draw(rt, "a")
		b := a + rapid.Float64Range(0, 1e6).Draw(rt, "gap")
		p := rapid.Float64Range(0, 1).Draw(rt, "p")
		if got, want := returnsperformance.Percentile([]float64{b, a}, p), a+(b-a)*p; math.Abs(got-want) > 1e-6 {
			rt.Fatalf("P(%v) of {%v, %v} = %v, want %v", p, a, b, got, want)
		}
		// 5 values: p = 0.25 is exactly the second smallest, p = 0.5 the median
		v := []float64{a, a + 1, a + 2, a + 3, a + 4}
		if got := returnsperformance.Percentile(v, 0.25); math.Abs(got-(a+1)) > 1e-6 {
			rt.Fatalf("P25 of five consecutive values = %v, want %v", got, a+1)
		}
	})
}

// TestReturnsPerformanceMergeProp: one row per UTC day that has a count on either side, ordered by day, with
// nothing lost: the sums of both sides survive the merge.
func TestReturnsPerformanceMergeProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		authDays := rapid.SliceOfNDistinct(rapid.IntRange(0, 12), 0, 8, func(i int) int { return i }).Draw(rt, "authDays")
		recvDays := rapid.SliceOfNDistinct(rapid.IntRange(0, 12), 0, 8, func(i int) int { return i }).Draw(rt, "recvDays")
		base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
		var auth []returnsperformance.AuthorizedDay
		var recv []returnsperformance.ReceivedDay
		wantAuth, wantRecv := 0, 0
		days := map[int]bool{}
		for _, d := range authDays {
			n := rapid.IntRange(0, 9).Draw(rt, "authorized")
			auth = append(auth, returnsperformance.AuthorizedDay{Day: base.AddDate(0, 0, d).Add(time.Duration(rapid.IntRange(0, 23).Draw(rt, "h")) * time.Hour), Count: n})
			wantAuth += n
			days[d] = true
		}
		for _, d := range recvDays {
			n := rapid.IntRange(0, 9).Draw(rt, "received")
			recv = append(recv, returnsperformance.ReceivedDay{Day: base.AddDate(0, 0, d), Received: n, Samples: n})
			wantRecv += n
			days[d] = true
		}
		got := returnsperformance.ReturnsPerformance(auth, recv)
		if got == nil || len(got) != len(days) {
			rt.Fatalf("%d rows for %d distinct days", len(got), len(days))
		}
		gotAuth, gotRecv := 0, 0
		for i, row := range got {
			gotAuth += row.Authorized
			gotRecv += row.Received
			if i > 0 && !got[i-1].Day.Before(row.Day) {
				rt.Fatalf("rows %d and %d are not in day order", i-1, i)
			}
			if !row.Day.Equal(returnsperformance.DayOf(row.Day)) {
				rt.Fatalf("row day %v is not a whole UTC day", row.Day)
			}
		}
		if gotAuth != wantAuth || gotRecv != wantRecv {
			rt.Fatalf("authorized %d/%d received %d/%d", gotAuth, wantAuth, gotRecv, wantRecv)
		}
	})
}

// TestSecondsAndFreshnessProp: neither a receipt dated before its authorization nor a clock behind the newest
// event ever yields a negative number; otherwise they are the exact difference.
func TestSecondsAndFreshnessProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := propNow.Add(time.Duration(rapid.Int64Range(-1e6, 1e6).Draw(rt, "a")) * time.Second)
		b := propNow.Add(time.Duration(rapid.Int64Range(-1e6, 1e6).Draw(rt, "b")) * time.Second)
		s := returnsperformance.Seconds(a, b)
		if s < 0 || (!b.Before(a) && s != b.Sub(a).Seconds()) || (b.Before(a) && s != 0) {
			rt.Fatalf("Seconds(%v, %v) = %v", a, b, s)
		}
		f := returnsperformance.ComputeFreshness(&a, b)
		if f.AsOf == nil || f.LagSeconds == nil || *f.LagSeconds != s || !f.AsOf.Equal(a) || f.AsOf.Location() != time.UTC {
			rt.Fatalf("freshness %+v for asOf %v now %v", f, a, b)
		}
		if got := returnsperformance.ComputeFreshness(nil, b); got.AsOf != nil || got.LagSeconds != nil {
			rt.Fatalf("freshness of nothing: %+v", got)
		}
	})
}

// TestEventValidateProp: a complete event of either kind is valid; blanking any one required field makes it an
// ErrInvalidEvent, and an unknown kind never validates.
func TestEventValidateProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]returnsperformance.Kind{returnsperformance.KindAuthorized, returnsperformance.KindCompleted}).Draw(rt, "kind")
		e := returnsperformance.Event{Kind: kind, EventID: "evt-1", At: propNow, AuthorizationID: "ret-1", OccurredAt: propNow, Reason: "DEFECTIVE"}
		if err := e.Validate(); err != nil {
			rt.Fatalf("a complete %s event is refused: %v", kind, err)
		}
		blank := map[string]func(*returnsperformance.Event){
			"id": func(e *returnsperformance.Event) { e.EventID = "" }, "time": func(e *returnsperformance.Event) { e.At = time.Time{} },
			"authorizationId": func(e *returnsperformance.Event) { e.AuthorizationID = "" },
			"instant":         func(e *returnsperformance.Event) { e.OccurredAt = time.Time{} },
			"kind":            func(e *returnsperformance.Event) { e.Kind = "ReturnLost" },
		}
		names := []string{"id", "time", "authorizationId", "instant", "kind"}
		if kind == returnsperformance.KindAuthorized {
			blank["reason"] = func(e *returnsperformance.Event) { e.Reason = "" }
			names = append(names, "reason")
		}
		name := rapid.SampledFrom(names).Draw(rt, "blank")
		blank[name](&e)
		if err := e.Validate(); !errors.Is(err, returnsperformance.ErrInvalidEvent) {
			rt.Fatalf("event without %s (%s) validated: %v", name, kind, err)
		}
	})
}
