package machine

import (
	"testing"
)

func TestPressure(t *testing.T) {
	const sample = "The system has 16000000000 bytes.\nSystem-wide memory free percentage: 42%"
	for _, v := range []struct {
		out, level string
		want       int64
	}{{sample, "1", 6720000000}, {sample, "2", 0}, {sample, "4", 0}, {"", "1", 0}, {"System-wide memory free percentage: 101%", "1", 0}} {
		if got := availableMemory(16e9, v.out, v.level); got != v.want {
			t.Errorf("level %s: got %d, want %d", v.level, got, v.want)
		}
	}
}

func TestIOSRuntime(t *testing.T) {
	const empty = "-- iOS 18.4 --\n-- watchOS 12.0 --\n Watch (Shutdown)\n"
	if iosRuntime(empty) != "" {
		t.Fatal("a watch counted as an iOS device")
	}
	if got := iosRuntime(empty + "-- iOS 26.1 --\n iPhone (Shutdown)\n"); got != "26.1" {
		t.Fatal(got)
	}
}
