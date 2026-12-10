package remote

import (
	"testing"
)

func TestNewSSHConfig(t *testing.T) {
	config := NewSSHConfig("user@hostname:22")
	if config.User != "user" {
		t.Errorf("Expected user 'user', got '%s'", config.User)
	}
	if config.Host != "hostname" {
		t.Errorf("Expected host 'hostname', got '%s'", config.Host)
	}
	if config.Port != 22 {
		t.Errorf("Expected port 22, got %d", config.Port)
	}
}

func TestSSHConfigBuildArgs(t *testing.T) {
	config := NewSSHConfig("hostname")
	config.KeyFile = "/path/to/key"
	config.Port = 2222

	args := config.BuildSSHArgs()

	t.Logf("SSH args: %v", args)

	if len(args) == 0 {
		t.Error("Expected SSH args, got empty")
	}
}

func TestParseHostString(t *testing.T) {
	user, host, port, err := ParseHostString("user@host:2222")
	if err != nil {
		t.Errorf("Unexpected error: %v", err)
	}
	if user != "user" {
		t.Errorf("Expected user 'user', got '%s'", user)
	}
	if host != "host" {
		t.Errorf("Expected host 'host', got '%s'", host)
	}
	if port != "2222" {
		t.Errorf("Expected port '2222', got '%s'", port)
	}
}

func TestIsRemotePath(t *testing.T) {
	tests := []struct {
		path     string
		expected bool
	}{
		{"user@host:/path/to/file", true},
		{"host:/path/to/file", true},
		{"/path/to/file", false},
		{"./path/to/file", false},
	}

	for _, test := range tests {
		result := IsRemotePath(test.path)
		if result != test.expected {
			t.Errorf("IsRemotePath(%q) = %v, expected %v", test.path, result, test.expected)
		}
	}
}

func TestParseRemotePath(t *testing.T) {
	host, path := ParseRemotePath("user@host:/path/to/file")
	if host != "user@host" {
		t.Errorf("Expected host 'user@host', got '%s'", host)
	}
	if path != "/path/to/file" {
		t.Errorf("Expected path '/path/to/file', got '%s'", path)
	}
}

func TestBuildRemotePath(t *testing.T) {
	path := BuildRemotePath("user@host", "/path/to/file")
	expected := "user@host:/path/to/file"
	if path != expected {
		t.Errorf("Expected '%s', got '%s'", expected, path)
	}
}

func TestNewSSHConfigIPv6(t *testing.T) {
	config := NewSSHConfig("user@[::1]:2222")
	if config.Host != "::1" {
		t.Errorf("Expected host '::1', got '%s'", config.Host)
	}
	if config.Port != 2222 {
		t.Errorf("Expected port 2222, got %d", config.Port)
	}
	if config.User != "user" {
		t.Errorf("Expected user 'user', got '%s'", config.User)
	}
}

func TestParseHostStringIPv6(t *testing.T) {
	user, host, port, err := ParseHostString("e2e@[2001:db8::1]:2222")
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if user != "e2e" || host != "2001:db8::1" || port != "2222" {
		t.Errorf("got user=%q host=%q port=%q", user, host, port)
	}
}

func TestParseRemotePathIPv6(t *testing.T) {
	host, path := ParseRemotePath("user@[::1]:/path/to/file")
	if host != "user@[::1]" {
		t.Errorf("Expected host 'user@[::1]', got '%s'", host)
	}
	if path != "/path/to/file" {
		t.Errorf("Expected path '/path/to/file', got '%s'", path)
	}
}
