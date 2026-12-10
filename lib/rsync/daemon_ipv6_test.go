package rsync

import "testing"

func TestParseDaemonTargetIPv6(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		user   string
		host   string
		port   int
		module string
		path   string
		wantOK bool
	}{
		{
			name:  "rsync URL with IPv6 and port",
			input: "rsync://[::1]:8730/mod/sub",
			host:  "::1", port: 8730, module: "mod", path: "sub", wantOK: true,
		},
		{
			name:  "rsync URL with IPv6 no port",
			input: "rsync://[2001:db8::1]/mod",
			host:  "2001:db8::1", module: "mod", wantOK: true,
		},
		{
			name:  "rsync URL with user and IPv6",
			input: "rsync://e2e@[::1]:8730/mod",
			user:  "e2e", host: "::1", port: 8730, module: "mod", wantOK: true,
		},
		{
			name:  "double colon with IPv6",
			input: "[::1]::mod/sub",
			host:  "::1", module: "mod", path: "sub", wantOK: true,
		},
		{
			name:  "double colon with user and IPv6",
			input: "e2e@[::1]::mod",
			user:  "e2e", host: "::1", module: "mod", wantOK: true,
		},
		{
			name:  "double colon plain host still works",
			input: "user@host::mod",
			user:  "user", host: "host", module: "mod", wantOK: true,
		},
		{
			name:   "not a daemon target",
			input:  "/local/path",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dt, ok := ParseDaemonTarget(tc.input)
			if ok != tc.wantOK {
				t.Fatalf("ParseDaemonTarget(%q) ok=%v, want %v", tc.input, ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if dt.User != tc.user || dt.Host != tc.host || dt.Port != tc.port ||
				dt.Module != tc.module || dt.Path != tc.path {
				t.Errorf("ParseDaemonTarget(%q) = {user:%q host:%q port:%d mod:%q path:%q}, want {user:%q host:%q port:%d mod:%q path:%q}",
					tc.input, dt.User, dt.Host, dt.Port, dt.Module, dt.Path,
					tc.user, tc.host, tc.port, tc.module, tc.path)
			}
		})
	}
}
