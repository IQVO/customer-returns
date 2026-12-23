package shared

import (
	"regexp"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

var (
	propIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	propOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// TestValidIDProp: ValidID is exactly the documented pattern (1..64 of A-Za-z0-9._:- starting alphanumeric), on
// strings built from the boundary characters, and an accepted id is also valid free text.
func TestValidIDProp(t *testing.T) {
	alphabet := []rune("aZ09.:_- !é\x00\n")
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.StringOfN(rapid.SampledFrom(alphabet), 0, 70, -1).Draw(rt, "s")
		if rapid.Bool().Draw(rt, "nearValid") {
			// mostly-valid strings around the length limit, so the boundary and the first character are reached
			s = rapid.StringMatching(`[A-Za-z0-9.:_-]{60,70}`).Draw(rt, "near")
			if rapid.Bool().Draw(rt, "dotFirst") {
				s = "." + s
			}
		}
		if got, want := ValidID(s), propIDPattern.MatchString(s); got != want {
			rt.Fatalf("ValidID(%q) = %v, the pattern says %v", s, got, want)
		}
		if got, want := ValidOwnerRef(s), propOwnerPattern.MatchString(s); got != want {
			rt.Fatalf("ValidOwnerRef(%q) = %v, the pattern says %v", s, got, want)
		}
		if ValidID(s) && !ValidTextN(s, MaxID) {
			rt.Fatalf("a valid id %q is not valid text", s)
		}
	})
}

// TestValidTextProp: accepted text is trimmed, non-empty, control-free and within the limit; and a text built
// from printable runes within the limit is accepted (so the validator is not vacuous).
func TestValidTextProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := rapid.IntRange(1, 20).Draw(rt, "limit")
		printable := rapid.StringOfN(rapid.RuneFrom([]rune("aé磁 Z-9")), 1, limit, -1).Draw(rt, "printable")
		if printable != "" && printable[0] != ' ' && printable[len(printable)-1] != ' ' && !ValidTextN(printable, limit) {
			rt.Fatalf("ValidTextN(%q, %d) refused printable trimmed text", printable, limit)
		}
		s := rapid.StringOfN(rapid.RuneFrom([]rune("a b\t\x00\x7f\u0085é")), 0, limit+3, -1).Draw(rt, "s")
		if !ValidTextN(s, limit) {
			return
		}
		if s == "" || utf8.RuneCountInString(s) > limit || s[0] == ' ' || s[len(s)-1] == ' ' {
			rt.Fatalf("ValidTextN(%q, %d) accepted", s, limit)
		}
		for _, r := range s {
			if r < 0x20 || r == 0x7f {
				rt.Fatalf("ValidTextN(%q) accepted control character %q", s, r)
			}
		}
	})
}

// TestUTCProp: UTC is idempotent, keeps the instant, lands in UTC and keeps the zero time zero.
func TestUTCProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		in := time.Unix(rapid.Int64Range(-62135596800, 253402300799).Draw(rt, "sec"), rapid.Int64Range(0, 999999999).Draw(rt, "nsec")).
			In(time.FixedZone("z", rapid.IntRange(-12, 14).Draw(rt, "offset")*3600))
		got := UTC(in)
		if in.IsZero() {
			if !got.IsZero() {
				rt.Fatalf("zero became %v", got)
			}
			return
		}
		if !got.Equal(in) || got.Location() != time.UTC || !UTC(got).Equal(got) {
			rt.Fatalf("UTC(%v) = %v", in, got)
		}
	})
}

// FuzzValidID: an accepted id is 1 to MaxID printable ASCII characters starting with a letter or digit.
func FuzzValidID(f *testing.F) {
	for _, s := range []string{"", "a", "-a", "a-b", "ret-1", "a b", "\x00", "é", "a:b._c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got := ValidID(s); got != propIDPattern.MatchString(s) {
			t.Fatalf("ValidID(%q) = %v, the pattern says %v", s, got, !got)
		}
		_ = ValidOwnerRef(s)
		_ = ValidText(s)
	})
}
