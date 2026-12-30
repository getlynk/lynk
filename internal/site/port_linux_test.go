package site

import (
	"net"
	"os"
	"testing"
)

func TestInspectPortLinux(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	owner, ok := inspectPort(t.Context(), port)
	if !ok || owner.PID != os.Getpid() {
		t.Fatalf("inspectPort(%d) = %+v, ok=%v (want pid %d)", port, owner, ok, os.Getpid())
	}
}

func TestClassifyCgroup(t *testing.T) {
	t.Parallel()
	selfAgent := "0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-t3code.slice/app-t3code-agents.slice/app-t3code-agents-abc.slice/t3code-agent-1234.scope"
	cases := []struct {
		name      string
		cgroup    string
		self      string
		ephemeral bool
		session   bool
	}{
		{
			name:      "t3code agent scope",
			cgroup:    selfAgent,
			self:      selfAgent,
			ephemeral: true,
			session:   true,
		},
		{
			name:      "another t3code agent scope",
			cgroup:    "0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-t3code.slice/app-t3code-agents.slice/t3code-other-9999.scope",
			self:      "0::/user.slice/user-1000.slice/session-5.scope",
			ephemeral: true,
			session:   true,
		},
		{
			name:      "ssh login session scope",
			cgroup:    "0::/user.slice/user-1000.slice/session-42.scope",
			self:      "0::/user.slice/user-1000.slice/session-42.scope",
			ephemeral: false,
			session:   true,
		},
		{
			name:      "managed systemd user service",
			cgroup:    "0::/user.slice/user-1000.slice/user@1000.service/app.slice/lynk-site-demo.service",
			self:      selfAgent,
			ephemeral: false,
			session:   false,
		},
		{
			name:      "docker container scope",
			cgroup:    "0::/user.slice/user-1000.slice/user@1000.service/user.slice/docker-0123456789abcdef.scope",
			self:      selfAgent,
			ephemeral: false,
			session:   false,
		},
		{
			name:      "detached systemd-run scope outside caller",
			cgroup:    "0::/user.slice/user-1000.slice/user@1000.service/app.slice/run-r123456.scope",
			self:      selfAgent,
			ephemeral: false,
			session:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyCgroup(tc.cgroup, tc.self)
			if got.Ephemeral != tc.ephemeral || got.Session != tc.session {
				t.Fatalf("classifyCgroup(%q) = %+v, want ephemeral=%v session=%v", tc.cgroup, got, tc.ephemeral, tc.session)
			}
		})
	}
}
