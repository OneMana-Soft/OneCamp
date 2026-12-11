package safefetch

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

// What an endpoint's client blocks is the one address rule, unchanged; what
// it changes is that a refusal of an address NO policy reaches (link-local,
// metadata, multicast) is told apart from one an admin's reach lifts, so a
// caller whose admin read failed can answer it in everyone's words rather
// than as its own failure (V-1440). The label is never a new refusal and
// never new words: each refusal stays what errors.Is found before, and reads
// as before.
func TestAnAddressNoPolicyReachesIsToldApartAndNothingElseChanges(t *testing.T) {
	f := useFakeNet(t)
	f.name("meta.example.com", addrs("169.254.169.254"))
	f.name("ali.example.com", addrs("100.100.100.200"))
	f.name("multi.example.com", addrs("224.0.0.1"))
	f.name("inside.example.com", addrs("10.0.0.5"))
	f.name("mixed.example.com", addrs("10.0.0.5", "169.254.169.254"))
	f.name("public.example.com", addrs("93.184.216.34"))

	for _, c := range []struct {
		url     string
		blocked [2]bool // under a member's policy, an admin's
		special bool
		kind    error // the refusal errors.Is finds, as on 306481e76
	}{
		{"http://169.254.169.254/latest/", [2]bool{true, true}, true, ErrBlocked},
		{"http://[fe80::1]/", [2]bool{true, true}, true, ErrBlocked},
		{"http://100.100.100.200/", [2]bool{true, true}, true, ErrBlocked},
		{"http://[fd00:ec2::254]/", [2]bool{true, true}, true, ErrBlocked},
		{"http://224.0.0.1/", [2]bool{true, true}, true, ErrBlocked},
		{"http://metadata/computeMetadata/v1/", [2]bool{true, true}, true, ErrHost},
		{"http://10.0.0.5:8082/mcp", [2]bool{true, false}, false, ErrBlocked},
		{"http://93.184.216.34/", [2]bool{false, false}, false, nil},
		{"https://meta.example.com/mcp", [2]bool{true, true}, true, ErrResolvesInside},
		{"https://ali.example.com/mcp", [2]bool{true, true}, true, ErrResolvesInside},
		{"https://multi.example.com/mcp", [2]bool{true, true}, true, ErrResolvesInside},
		{"https://mixed.example.com/mcp", [2]bool{true, true}, true, ErrResolvesInside},
		{"https://inside.example.com/mcp", [2]bool{true, false}, false, ErrResolvesInside},
		{"https://public.example.com/mcp", [2]bool{false, false}, false, nil},
	} {
		for i, admin := range []bool{false, true} {
			dialled := len(f.dialled)
			_, err := NewClient(EndpointPolicy(admin), 0).Get(c.url)
			blocked := errors.Is(err, ErrBlocked) || errors.Is(err, ErrHost)
			if blocked != c.blocked[i] {
				t.Errorf("%s (admin %v): %v; blocked %v, want %v as before", c.url, admin, err, blocked, c.blocked[i])
				continue
			}
			if !blocked {
				if errors.Is(err, ErrSpecial) {
					t.Errorf("%s (admin %v): %v is labelled no one's, but it was let through", c.url, admin, err)
				}
				continue
			}
			if !errors.Is(err, c.kind) {
				t.Errorf("%s (admin %v): %v; want it to stay %v", c.url, admin, err, c.kind)
			}
			if !strings.Contains(err.Error(), c.kind.Error()) {
				t.Errorf("%s (admin %v): reads %q; want the words of %v, as before", c.url, admin, err, c.kind)
			}
			if len(f.dialled) != dialled {
				t.Errorf("%s (admin %v): dialled %v", c.url, admin, f.dialled[dialled:])
			}
			if got := errors.Is(err, ErrSpecial); got != c.special {
				t.Errorf("%s (admin %v): %v; labelled no one's %v, want %v", c.url, admin, err, got, c.special)
			}
		}
	}
}

// What an admin's reach might lift is a refusal of the network, inside
// addresses and names, and nothing labelled no one's: that is the one test a
// caller whose admin read failed makes before it answers as ours (V-1440).
func TestOnlyANetworkRefusalNotNoOnesIsLiftedByAnAdminsReach(t *testing.T) {
	meta := netip.MustParseAddr("169.254.169.254")
	inside := netip.MustParseAddr("10.0.0.5")
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"inside address", ErrBlocked, true},
		{"name pointing inside", ErrResolvesInside, true},
		{"name only a network knows", ErrHost, true},
		{"wrapped as a dial error", fmt.Errorf("dial: %w", ErrResolvesInside), true},
		{"inside, labelled by its address", refusal(ErrBlocked, inside), true},
		{"metadata address", refusal(ErrBlocked, meta), false},
		{"name pointing inside and at metadata", refusal(ErrResolvesInside, inside, meta), false},
		{"metadata name", noOnes{ErrHost}, false},
		{"wrapped no one's", fmt.Errorf("dial: %w", refusal(ErrResolvesInside, meta)), false},
		{"port", ErrPort, false},
		{"scheme", ErrScheme, false},
		{"timeout", errors.New("i/o timeout"), false},
		{"nothing", nil, false},
	} {
		if got := PrivateNetworkLifts(c.err); got != c.want {
			t.Errorf("%s (%v): lifted %v, want %v", c.name, c.err, got, c.want)
		}
	}
}
