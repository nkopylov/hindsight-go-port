package pyiso

// TypeError is Python's TypeError; Msg is str(e).
type TypeError struct{ Msg string }

func (e *TypeError) Error() string { return e.Msg }

// sameTZ reports whether two values share their tzinfo object: both naive, both the same ZoneInfo
// key (ZoneInfo instances are cached per key), or both the same fixed offset.
func (z Zoned) sameTZ(o Zoned) bool {
	switch {
	case !z.Aware || !o.Aware:
		return z.Aware == o.Aware
	case z.Zone != nil || o.Zone != nil:
		return z.Zone != nil && o.Zone != nil && z.Zone.String() == o.Zone.String()
	default:
		return z.OffsetUS == o.OffsetUS
	}
}

func (d DateTime) wallMicros() int64 {
	return int64(ymdToOrd(d.Year, d.Month, d.Day))*86400*usPerSecond +
		int64(d.Hour*3600+d.Minute*60+d.Second)*usPerSecond + int64(d.Microsecond)
}

// foldDependent reports whether the utcoffset changes when the fold is flipped.
func (z Zoned) foldDependent() bool {
	if !z.Aware || z.Zone == nil {
		return false
	}
	f := z
	f.Fold = 1 - z.Fold
	return f.refresh().OffsetUS != z.OffsetUS
}

// cmp compares two values the way datetime's rich comparison orders them; eq selects the ==/!=
// rules, under which a naive and an aware value are unequal rather than an error.
func (z Zoned) cmp(o Zoned, eq bool) (int, error) {
	if z.sameTZ(o) {
		return sign(z.wallMicros() - o.wallMicros()), nil
	}
	if z.Aware != o.Aware {
		if eq {
			return 1, nil
		}
		return 0, &TypeError{Msg: "can't compare offset-naive and offset-aware datetimes"}
	}
	var diff int
	if z.OffsetUS == o.OffsetUS {
		diff = sign(z.wallMicros() - o.wallMicros())
	} else {
		diff = sign((z.wallMicros() - z.OffsetUS) - (o.wallMicros() - o.OffsetUS))
	}
	if eq && diff == 0 && (z.foldDependent() || o.foldDependent()) {
		diff = 1
	}
	return diff, nil
}

// Equal is z == o.
func (z Zoned) Equal(o Zoned) bool {
	d, _ := z.cmp(o, true)
	return d == 0
}

// Compare is the sign of z - o for <, <=, > and >=; a naive and an aware value raise TypeError.
func (z Zoned) Compare(o Zoned) (int, error) { return z.cmp(o, false) }

// SubMicros is (z - o) in microseconds: wall-clock difference under a shared tzinfo, else the
// difference of the UTC instants; a naive and an aware value raise TypeError.
func (z Zoned) SubMicros(o Zoned) (int64, error) {
	if z.sameTZ(o) {
		return z.wallMicros() - o.wallMicros(), nil
	}
	if z.Aware != o.Aware {
		return 0, &TypeError{Msg: "can't subtract offset-naive and offset-aware datetimes"}
	}
	return (z.wallMicros() - z.OffsetUS) - (o.wallMicros() - o.OffsetUS), nil
}

func sign(x int64) int {
	switch {
	case x < 0:
		return -1
	case x > 0:
		return 1
	}
	return 0
}
