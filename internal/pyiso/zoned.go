package pyiso

import (
	"time"
)

// TZ is a Python tzinfo: a ZoneInfo zone when Loc is set, else a fixed offset of OffsetUS.
type TZ struct {
	Loc      *time.Location
	OffsetUS int64
}

// UTC is datetime.timezone.utc.
var UTC = TZ{}

// Zoned is a Python datetime with its fold. It is naive when !Aware; with Zone set its tzinfo is
// that ZoneInfo zone and OffsetUS is the zone's utcoffset at the wall time and fold; otherwise an
// aware value has a fixed offset.
type Zoned struct {
	DateTime
	Zone *time.Location
	Fold int
}

// OverflowError is Python's OverflowError("date value out of range").
type OverflowError struct{}

func (OverflowError) Error() string { return "date value out of range" }

// LoadZone is ZoneInfo(name).
func LoadZone(name string) (TZ, error) {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return TZ{}, err
	}
	return TZ{Loc: loc}, nil
}

// TZ is the value's tzinfo; ok is false for a naive value.
func (z Zoned) TZ() (tz TZ, ok bool) {
	if !z.Aware {
		return TZ{}, false
	}
	if z.Zone != nil {
		return TZ{Loc: z.Zone}, true
	}
	return TZ{OffsetUS: z.OffsetUS}, true
}

// ZoneKey is the ZoneInfo key of the tzinfo, "" when there is none.
func (z Zoned) ZoneKey() string {
	if z.Zone == nil {
		return ""
	}
	return z.Zone.String()
}

// Replace is replace(tzinfo=tz): the wall time and fold stay.
func (z Zoned) Replace(tz TZ) Zoned {
	z.Aware = true
	z.Zone = tz.Loc
	z.OffsetUS = tz.OffsetUS
	if tz.Loc != nil {
		z.OffsetUS = zoneOffsetUS(tz.Loc, z.DateTime, z.Fold)
	}
	return z
}

// Midnight is replace(hour=0, minute=0, second=0, microsecond=0).
func (z Zoned) Midnight() Zoned {
	z.Hour, z.Minute, z.Second, z.Microsecond = 0, 0, 0, 0
	return z.refresh()
}

// AddMicros is z + timedelta(microseconds=us): wall-clock arithmetic, the tzinfo kept, fold 0.
func (z Zoned) AddMicros(us int64) (Zoned, error) {
	const usPerDay = 86400 * usPerSecond
	day := int64(ymdToOrd(z.Year, z.Month, z.Day))
	tod := int64(z.Hour*3600+z.Minute*60+z.Second)*usPerSecond + int64(z.Microsecond) + us
	day += floorDiv(tod, usPerDay)
	tod -= floorDiv(tod, usPerDay) * usPerDay
	if day < 1 || day > int64(ymdToOrd(9999, 12, 31)) {
		return Zoned{}, OverflowError{}
	}
	z.Year, z.Month, z.Day = ordToYMD(int(day))
	secs := tod / usPerSecond
	z.Hour, z.Minute, z.Second = int(secs/3600), int(secs/60%60), int(secs%60)
	z.Microsecond = int(tod % usPerSecond)
	z.Fold = 0
	return z.refresh(), nil
}

// AddDays is z + timedelta(days=n).
func (z Zoned) AddDays(n int) (Zoned, error) {
	return z.AddMicros(int64(n) * 86400 * usPerSecond)
}

func (z Zoned) refresh() Zoned {
	if z.Zone != nil {
		z.OffsetUS = zoneOffsetUS(z.Zone, z.DateTime, z.Fold)
	}
	return z
}

// zoneOffsetUS is ZoneInfo.utcoffset of a wall time: the transition taken is the last one whose
// wall-clock moment (its UTC instant plus the larger of the offsets around it for fold 0, the
// smaller for fold 1) is not after the wall time, compared in whole seconds.
func zoneOffsetUS(loc *time.Location, wall DateTime, fold int) int64 {
	const window = 2 * 86400
	w := int64(ymdToOrd(wall.Year, wall.Month, wall.Day)-ymdToOrd(1970, 1, 1))*86400 +
		int64(wall.Hour*3600+wall.Minute*60+wall.Second)
	t := time.Unix(w-window, 0).In(loc)
	_, off := t.Zone()
	result := off
	for {
		_, end := t.ZoneBounds()
		if !end.IsZero() && !end.After(t) {
			// Go reports a stale bound at the end of some leap years under the zone's TZ rule.
			end = t.Add(time.Hour)
		}
		if end.IsZero() || end.Unix() > w+window {
			break
		}
		t = end.In(loc)
		_, after := t.Zone()
		edge := max(off, after)
		if fold == 1 {
			edge = min(off, after)
		}
		if end.Unix()+int64(edge) > w {
			break
		}
		result, off = after, after
	}
	return int64(result) * usPerSecond
}
