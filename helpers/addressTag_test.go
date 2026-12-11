package helpers

import (
	"strings"
	"testing"
)

// A tag is the same for the same address however it's written, differs
// between addresses, and holds no address (V-1265).
func TestAnAddressTag(t *testing.T) {
	ada := AddressTag("ada@acme.dev")
	if !strings.HasPrefix(ada, "em:") || len(ada) != len("em:")+12 || strings.Contains(ada, "@") {
		t.Fatalf("tag %q", ada)
	}
	for _, same := range []string{" Ada@Acme.dev ", "Ada Lovelace <ada@acme.dev>", "ADA@ACME.DEV"} {
		if got := AddressTag(same); got != ada {
			t.Errorf("AddressTag(%q) = %q, want %q", same, got, ada)
		}
	}
	if AddressTag("grace@acme.dev") == ada {
		t.Error("two addresses share a tag")
	}
	if AddressTag("") != "" || AddressTag("   ") != "" {
		t.Error("no address has a tag")
	}
	if got := AddressTag("Ada <ada@acme.dev"); strings.Contains(got, "@") || got == "" {
		t.Errorf("a malformed address's tag %q", got)
	}
}

// Text from outside keeps what it says, with each address in it as its tag.
func TestScrubAddresses(t *testing.T) {
	in := `{"message":"You can only send testing emails to your own email address (owner@mail.acme.dev). Ask ada.l+x@acme.dev."}`
	got := ScrubAddresses(in)
	want := `{"message":"You can only send testing emails to your own email address (` + AddressTag("owner@mail.acme.dev") +
		`). Ask ` + AddressTag("ada.l+x@acme.dev") + `."}`
	if got != want {
		t.Errorf("ScrubAddresses:\n got %s\nwant %s", got, want)
	}
	for _, plain := range []string{"", "status 429: rate limited", "@mention in a message"} {
		if got := ScrubAddresses(plain); got != plain {
			t.Errorf("ScrubAddresses(%q) = %q, want it unchanged", plain, got)
		}
	}
}
