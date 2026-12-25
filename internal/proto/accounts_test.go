package proto_test

import (
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func TestUsableAccountIP(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.5":        "10.0.0.5",
		"::ffff:10.0.0.5": "10.0.0.5",
		"2001:DB8::5":     "2001:db8::5",
	} {
		if ip, ok := proto.UsableAccountIP(in); !ok || ip != want {
			t.Errorf("UsableAccountIP(%q) = %q, %v; want %q, true", in, ip, ok, want)
		}
	}
	for _, in := range []string{"%", "10.0.0.%", "10.0.0._", "10.0.0.0/255.255.255.0", "localhost", "db1", "127.0.0.1",
		"127.9.9.9", "::1", "::ffff:127.0.0.1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "fe80::1%eth0", ""} {
		if ip, ok := proto.UsableAccountIP(in); ok || ip != "" {
			t.Errorf("UsableAccountIP(%q) = %q, %v; want refused", in, ip, ok)
		}
	}
}
