package pyfmt

import (
	"math/big"
	"time"
)

const microsPerSecond = 1_000_000

// MicrosBetween is a - b as a timedelta holds it, in whole microseconds. Naive values (Naive) count
// as UTC, which is what subtracting two naive datetimes gives.
func MicrosBetween(a, b time.Time) int64 {
	return (a.Unix()-b.Unix())*microsPerSecond + int64(a.Nanosecond()/1000-b.Nanosecond()/1000)
}

// TotalSeconds is timedelta.total_seconds() of us microseconds: us / 10**6, correctly rounded.
func TotalSeconds(us int64) float64 {
	if -1<<53 <= us && us <= 1<<53 {
		return float64(us) / microsPerSecond
	}
	f, _ := new(big.Rat).SetFrac64(us, microsPerSecond).Float64()
	return f
}

// DivTimedelta is timedelta(microseconds=us) / n for a non-zero int n, in microseconds: the
// quotient rounded half to even.
func DivTimedelta(us, n int64) int64 {
	q, r := us/n, us%n
	if r != 0 && (r < 0) != (n < 0) {
		q--
		r += n
	}
	twice := 2 * r
	if (n > 0 && twice > n) || (n < 0 && twice < n) || (twice == n && q%2 != 0) {
		q++
	}
	return q
}
