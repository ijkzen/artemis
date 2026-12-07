package relay

import "testing"

func TestTruncateIP(t *testing.T) {
	cases := map[string]string{
		"192.168.7.42":           "192.168.7.0/24",
		"10.0.0.1":               "10.0.0.0/24",
		"2001:0db8:1234:5678::1": "2001:db8:1234::/48",
		"fe80::1":                "fe80::/48",
	}
	for input, want := range cases {
		if got := TruncateIP(input); got != want {
			t.Errorf("TruncateIP(%q) = %q, want %q", input, got, want)
		}
	}
	if got := TruncateIP("not-an-ip"); got != "unknown" {
		t.Errorf("TruncateIP of a non-IP = %q, want unknown", got)
	}
}
