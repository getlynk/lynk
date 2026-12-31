package simulator

import "strings"

// An Android system is written "Android 17.2" wherever an iOS one is "27.3", also in an ask. A hub that does not know
// Android yet finds no such iOS and refuses, and never gives out an iPhone instead.
const droid = "Android"

func isAndroid(system string) bool { return system == droid || strings.HasPrefix(system, droid+" ") }

// label is a system in words.
func label(system string) string {
	if isAndroid(system) {
		return system
	}
	return "iOS " + system
}

// apart keeps what a machine has of each. A hub that does not know Android reads only the first.
func apart(all map[string][]string) (ios, android map[string][]string) {
	for v, devices := range all {
		to := &ios
		if isAndroid(v) {
			to = &android
		}
		if *to == nil {
			*to = map[string][]string{}
		}
		(*to)[v] = devices
	}
	return ios, android
}

// has is what a machine can make for this ask.
func (t Told) has(a Ask) map[string][]string {
	if isAndroid(a.System) {
		return t.Android
	}
	return t.Systems
}

// kind is what an ask takes of a machine.
type kind struct {
	group string // of machine.Need
	takes int64  // memory with an app in it
	spare int64  // memory that stays free for the rest of the machine
	cores float64
}

func (a Ask) kind() kind {
	if isAndroid(a.System) {
		return kind{group: "android", takes: 6 << 30, spare: 4 << 30, cores: 4}
	}
	return kind{group: "ios", takes: 3 << 30, cores: 1}
}
