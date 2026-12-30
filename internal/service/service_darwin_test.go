package service

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"
)

func TestLaunchAgent(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("PATH", h)
	if e := os.WriteFile(h+"/launchctl", []byte(`#!/bin/sh
echo "$*" >> "$HOME/calls"
case "$1" in
 list) if [ -f "$HOME/running" ];then echo '456 0 sample';fi;;
 bootstrap) : > "$HOME/running";;
esac`), 0700); e != nil {
		t.Fatal(e)
	}
	u := Unit{Name: "sample", Dir: h, Argv: []string{"/example", "a & b"}, Env: map[string]string{"TEST": "<value>"}}
	for range 2 {
		if e := Install(t.Context(), u); e != nil {
			t.Fatal(e)
		}
	}
	b, e := os.ReadFile(file(h, u.Name))
	var plist struct {
		XMLName xml.Name `xml:"plist"`
	}
	if e != nil || xml.Unmarshal(b, &plist) != nil || !strings.Contains(string(b), "AbandonProcessGroup") {
		t.Fatal("invalid plist")
	}
	grouped := render(Unit{Name: "site", Argv: []string{"/bin/sh", "-c", "true"}, Group: true}, nil)
	if strings.Contains(grouped, "AbandonProcessGroup") {
		t.Fatal("grouped launch agent kept AbandonProcessGroup")
	}
	calls, _ := os.ReadFile(h + "/calls")
	if strings.Count(string(calls), "bootstrap") != 1 || strings.Contains(string(calls), "bootout") {
		t.Fatal("restarted an unchanged service")
	}
}

func TestLaunchAgentLoginAndRetry(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("PATH", h)
	if e := os.WriteFile(h+"/launchctl", []byte(`#!/bin/sh
case "$1" in
 print) [ -f "$HOME/logged-in" ];;
 bootstrap) if [ ! -f "$HOME/attempt" ];then : > "$HOME/attempt"; exit 5; fi;;
esac`), 0700); e != nil {
		t.Fatal(e)
	}
	if e := bootstrap(t.Context(), h+"/example.plist"); e == nil || !strings.Contains(e.Error(), "automatic login") {
		t.Fatal("no login advice")
	}
	if e := os.WriteFile(h+"/logged-in", nil, 0600); e != nil {
		t.Fatal(e)
	}
	if e := bootstrap(t.Context(), h+"/example.plist"); e != nil {
		t.Fatal(e)
	}
	for _, n := range []string{"lynk", "lynk-gateway"} {
		path := h + "/" + n + ".log"
		text := render(Unit{Name: n, Log: path}, nil)
		if strings.Count(text, path) != 2 || !strings.Contains(text, "StandardErrorPath") || !strings.Contains(text, "StandardOutPath") {
			t.Fatal("missing logs", n)
		}
	}
}
