package helpers

import (
	"net/mail"
	"regexp"
	"strings"
)

// AddressTag is what a log line or an error says for an email address
// (V-1265): the server's logs go to otel_logs, which whoever reads the logs
// can search, so they never hold an address. The tag is short, the same for
// the same address whatever its case or the name written around it, and the
// address can't be read back from it; an operator who has an address can
// find its lines by working out its tag. A line that has the person's id at
// hand logs the id instead. "" for "".
func AddressTag(addr string) string {
	a := strings.TrimSpace(addr)
	if a == "" {
		return ""
	}
	if parsed, err := mail.ParseAddress(a); err == nil {
		a = parsed.Address
	}
	return "em:" + HashString(strings.ToLower(a))[:12]
}

// addressInText is an address-shaped run of text.
var addressInText = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)

// ScrubAddresses is text from outside, such as an email provider's answer,
// with every address in it written as its AddressTag, so a log line or an
// error can carry the rest of what it says.
func ScrubAddresses(text string) string {
	if !strings.Contains(text, "@") {
		return text
	}
	return addressInText.ReplaceAllStringFunc(text, AddressTag)
}
