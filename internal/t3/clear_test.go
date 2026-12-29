package t3

import "testing"

func TestClearOnlyLynk(t *testing.T) {
	scripts := withoutSetup([]script{{"id": "lynk-ready", "command": "lynk project ready"}, {"id": "personal", "command": "lynk project ready"}, {"id": "lynk-ready", "command": "custom"}})
	if len(scripts) != 2 || scripts[0]["id"] != "personal" || scripts[1]["command"] != "custom" {
		t.Fatal("changed personal setup")
	}
}
