//go:build race

package admin

// raceEnabled: the race detector allocates on its own, so allocation bounds do not hold.
const raceEnabled = true
