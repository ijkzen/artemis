package safeurl

import (
	"errors"
	"testing"
)

// TestCheckDialPeerParsesTheControlAddress covers the address shape a
// net.Dialer Control hook receives: "IP:port", including a bracketed IPv6
// literal. A bare address is not the contract, and an unparsable value fails
// closed instead of rejecting every dial.
func TestCheckDialPeerParsesTheControlAddress(t *testing.T) {
	t.Parallel()

	guarded := New(Options{})
	for _, address := range []string{
		"93.184.216.34:443",
		"93.184.216.34:50196",
		"[2606:4700:4700::1111]:443",
		"[::ffff:93.184.216.34]:443",
	} {
		if err := guarded.checkDialPeer(address); err != nil {
			t.Errorf("checkDialPeer(%q) = %v, want nil for a public peer", address, err)
		}
	}
	for _, address := range []string{
		"127.0.0.1:443",
		"[::1]:443",
		"10.0.0.1:443",
		"169.254.169.254:80",
		"[fd00::1]:443",
		"[fe80::1%en0]:443",
		"not-an-address",
		"93.184.216.34",
	} {
		if err := guarded.checkDialPeer(address); !errors.Is(err, ErrNonPublic) {
			t.Errorf("checkDialPeer(%q) = %v, want ErrNonPublic", address, err)
		}
	}

	permissive := New(Options{AllowNonPublic: true})
	for _, address := range []string{"127.0.0.1:443", "[::1]:443"} {
		if err := permissive.checkDialPeer(address); err != nil {
			t.Errorf("checkDialPeer(%q) with AllowNonPublic = %v, want nil", address, err)
		}
	}
	if err := permissive.checkDialPeer("not-an-address"); !errors.Is(err, ErrNonPublic) {
		t.Errorf("checkDialPeer with an invalid address = %v, want ErrNonPublic even when AllowNonPublic is set", err)
	}
}
