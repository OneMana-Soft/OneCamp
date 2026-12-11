package business

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Test strings only: S is the marker every leak case carries, SIGN a made-up
// signing secret (and LONG one in the server's 43-character shape), W a
// password that is a plain word, so only a key rule can tell it is one.
const (
	leakS = "TESTSECRETzz9"
	leakK = "whsec_TESTSIGNsecret123"
	leakL = "whsec_TESTSIGNsecretLONG_abc-DEFghiJKLmno42"
	leakW = "correcthorse"
)

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

// What a webhook's log keeps comes back with no credential in it: the 34
// shapes CODE-REVIEWER-904 got through the web's masking (probe/mask-probe.mts,
// in its order), and more.
func TestMaskSecretsHidesEveryShapeACredentialTakes(t *testing.T) {
	type tc struct {
		name, raw string
		known     []string
	}
	cases := []tc{
		// The reviewer's 34.
		{"json nested object", jsonOf(map[string]any{"a": map[string]any{"b": map[string]any{"api_key": leakS}}}), nil},
		{"json string holding json", jsonOf(map[string]any{"payload": jsonOf(map[string]any{"token": leakS})}), nil},
		{"json value with url ?token=", jsonOf(map[string]any{"url": "https://x.test/h?token=" + leakS}), nil},
		{"json value with Bearer", jsonOf(map[string]any{"error": "bad header Bearer " + leakS}), nil},
		{"json value Authorization: line", jsonOf(map[string]any{"detail": "Authorization: Basic " + leakS}), nil},
		{"json value basic-auth url", jsonOf(map[string]any{"url": "https://user:" + leakS + "@x.test/h"}), nil},
		{"json top-level string", jsonOf("Bearer " + leakS), nil},
		{"json numeric under key", jsonOf(map[string]any{"api_key": 9123456789}), nil},
		{"text ?token=", "GET https://x.test/h?token=" + leakS + "&a=1 failed", nil},
		{"text ?api_key=", "https://x.test/h?api_key=" + leakS, nil},
		{"text ?sig=", "https://x.test/h?sig=" + leakS, nil},
		{"text ?key=", "https://x.test/h?key=" + leakS, nil},
		{"text #access_token=", "https://x.test/cb#access_token=" + leakS + "&x=1", nil},
		{"text basic-auth url", `Post "https://user:` + leakS + `@x.test/h": dial tcp: refused`, nil},
		{"text multipart", "--b1\r\nContent-Disposition: form-data; name=\"api_key\"\r\n\r\n" + leakS + "\r\n--b1--", nil},
		{`text key="quoted"`, `password="` + leakS + `"`, nil},
		{"text 'key': 'v' (python)", `{'token': '` + leakS + `'}`, nil},
		{"text yaml client_secret:", "id: 1\nclient_secret: " + leakS, nil},
		{"text indented header", "<pre>\n  X-Api-Key: " + leakS + "\n</pre>", nil},
		{"text inline header", `curl -H "X-Api-Key: ` + leakS + `" https://x.test`, nil},
		{"text lowercase bearer", "got bearer " + leakS + " rejected", nil},
		{"text BEARER caps", "got BEARER " + leakS + " rejected", nil},
		{"text Authorization header", "Authorization: Bearer " + leakS, nil},
		{"text x-hub-signature", "x-hub-signature: sha256=" + leakS, nil},
		{"text X-Hub-Signature-256", "X-Hub-Signature-256: sha256=" + leakS, nil},
		{"text PEM", "-----BEGIN PRIVATE KEY-----\n" + leakS + "\n-----END PRIVATE KEY-----", nil},
		{"text truncated json", `{"ok":false,"token":"` + leakS + `","more":"cut off here`, nil},
		{"text truncated json token unterminated", `{"ok":false,"token":"` + leakS, nil},
		{"html input value", `<input type="hidden" name="csrf_token" value="` + leakS + `">`, nil},
		{"known secret echoed plain", "echo " + leakK + " back", []string{leakK}},
		{"known secret base64", "echo " + base64.StdEncoding.EncodeToString([]byte(leakK)) + " back", []string{leakK}},
		{"known secret split across lines", "echo " + leakK[:10] + "\n" + leakK[10:] + " back", []string{leakK}},
		{"known secret in json url-escaped", jsonOf(map[string]any{"q": url.QueryEscape(leakK + "/+=")}), []string{leakK + "/+="}},
		{"known in json", jsonOf(map[string]any{"echo": leakK}), []string{leakK}},
		// And more: the reviewer's S3, S4 and S6, and other shapes.
		{"key=value after a space (S3)", "retry password=" + leakS + " later", nil},
		{"a credential header on a later line (S4)", "HTTP/1.1 401\nServer: x\nX-Api-Key: " + leakS, nil},
		{"the known secret echoed twice (S6)", leakK + " and again " + leakK, []string{leakK}},
		{"an unreachable address with the secret in its query", `Couldn't reach it: Post "https://x.test/h?sig=` + leakK + `": dial tcp: lookup x.test: no such host`, []string{leakK}},
		{"the secret under a key that isn't a credential's", "https://x.test/h?x=" + leakK + "&y=1", []string{leakK}},
		{"the secret URL-safe base64", "v=" + base64.RawURLEncoding.EncodeToString([]byte(leakK+"??>")), []string{leakK + "??>"}},
		{"the secret percent-escaped in lower case", strings.ToLower(url.QueryEscape(leakK+"/+=")) + " back", []string{leakK + "/+="}},
		{"the secret percent-escaped in lower case, on a later line", "echo:\n" + strings.ToLower(url.QueryEscape(leakK+"/+=")) + " back", []string{leakK + "/+="}},
		{"the secret with JSON's escaped slash", `{"echo":"` + strings.ReplaceAll("ab/"+leakK, "/", `\/`) + `"`, []string{"ab/" + leakK}},
		{"the secret wrapped inside a JSON string, cut", `{"body":"` + leakK[:8] + `\n` + leakK[8:], []string{leakK}},
		{"a cut body's JSON held in a string", `{"payload":"{\"token\":\"` + leakS + `\",\"n\":1`, nil},
		{"a meta tag's content", `<meta name="csrf-token" content="` + leakS + `">`, nil},
		{"Set-Cookie", "HTTP/1.1 200 OK\r\nSet-Cookie: sid=" + leakS + "; Path=/\r\n", nil},
		{"Proxy-Authorization, indented with a tab", "\tProxy-Authorization: Basic " + leakS, nil},
		{"YAML password, quoted", "user: ada\npassword: \"" + leakS + "\"", nil},
		{"a JSON array of credentials", jsonOf(map[string]any{"tokens": []any{leakS, map[string]any{"v": leakS}}}), nil},
		{"an OAuth error page's query", "<a href=\"/cb?state=1&amp;client_secret=" + leakS + "\">back</a>", nil},
		{"a PEM block cut by the 2 KB keep", "key:\n-----BEGIN RSA PRIVATE KEY-----\nMIIE" + leakS, nil},
		{"a JSON string with a multipart body", jsonOf(map[string]any{"raw": "--b\r\nContent-Disposition: form-data; name=\"password\"\r\n\r\n" + leakS + "\r\n--b--"}), nil},
		// CR 5014 (CODE-REVIEWER-906): a password no token rule can tell from a
		// word, where only a key rule reads it (each a mutant that went unseen).
		{"key=value after a parenthesis (BM-a)", "Config(apiKey=" + leakW + ", url=x)", nil},
		{"a header after an escaped newline, in a cut JSON body (BM-b)", `{"raw":"GET / HTTP/1.1\r\nX-Api-Key: ` + leakW + `\r\nHost: x.test`, nil},
		{"a meta tag's property (BM-c)", `<meta property="csrf_token" content="` + leakW + `">`, nil},
		{"a multipart part cut by the 2 KB keep (BM-j)", "--b1\r\nContent-Disposition: form-data; name=\"password\"\r\n\r\n" + leakW, nil},
		{"a pair inside another key's quoted value (BM-k)", "<a href=\"/cb?state=1&amp;client_secret=" + leakW + "\">back</a>", nil},
		{"a quoted YAML value (BM-t)", "user: ada\npassword: \"" + leakW + "\"", nil},
		// A number under a credential's key: a PIN, an OTP, a numeric password.
		{"a number under password", `{"password":90612345678}`, nil},
		{"a number under client_secret", `{"client_secret":90612345678}`, nil},
	}
	for _, c := range cases {
		out, n := maskSecrets(c.raw, c.known...)
		leak := strings.Contains(out, leakS) || strings.Contains(out, leakK) || strings.Contains(out, leakK[10:]) ||
			strings.Contains(out, base64.StdEncoding.EncodeToString([]byte(leakK))) || strings.Contains(out, leakW) ||
			strings.Contains(out, "9123456789") || strings.Contains(out, "90612345678")
		if leak || n == 0 || !strings.Contains(out, Mask) {
			t.Errorf("%s: %q -> %q (%d hidden)", c.name, c.raw, out, n)
		}
	}
}

// Ordinary words and an ordinary body come back as they were, byte for byte.
func TestMaskSecretsLeavesOrdinaryTextAlone(t *testing.T) {
	plain := []string{
		"It answered 500.",
		`Couldn't reach it: Post "https://x.test/h": dial tcp 10.0.0.1:443: connect: connection refused`,
		"Your password must be at least 8 characters.",
		"The token expired; ask for a new one.",
		"Bearer authentication is required",
		"basic plan only",
		"Waited 30 days while the webhook was paused.",
		`{"ok":true,"token_count":12,"author":"Ada","keyboard":"qwerty","signature_required":true}`,
		"{\n  \"event\": \"task.created\",\n  \"data\": {\"title\": \"Sort the session notes\", \"key_result\": 3}\n}",
		"https://x.test/h?page=2&sort=desc#section-2",
		"name: Deploys\nurl: https://x.test/h\nevents: task.created",
		"-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIU\n-----END CERTIFICATE-----",
		"<html><body><h1>502 Bad Gateway</h1><p>nginx</p></body></html>",
		"ada@x.test wrote at 10:30: see https://x.test/@ada",
		"",
		// CR 5014: the far end's own reason for a 401 (a word that starts with a
		// capital is still a word), a public key, and keys of other kinds.
		"Basic Authentication required",
		"Invalid Basic Credentials",
		"Requires Bearer Authorization",
		`{"error":"invalid_request","error_description":"Bearer Authentication failed"}`,
		"-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEtest\n-----END PUBLIC KEY-----",
		`{"issue_key":"ENG-4242","public_key":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest","token_count":12}`,
		"Your password was changed at 10:30 from 10.0.0.1; if it wasn't you, reset it.",
		"<p>password</p><p>reset it</p>",
		// A stem in an ordinary word, and a short version after a credential
		// word: neither a credential.
		`{"design":"v2-a1b2c3d4","passage":"P4ssage7x"}`,
		"The session v2.1 API was retired.",
	}
	for _, s := range plain {
		if out, n := maskSecrets(s, leakK); out != s || n != 0 {
			t.Errorf("%q -> %q (%d hidden)", s, out, n)
		}
	}
}

// What was hidden reads as hidden, and reading it again hides nothing more:
// the web's count of what was hidden counts each once.
func TestMaskSecretsIsStableReadTwice(t *testing.T) {
	raw := `{"token":"` + leakS + `","url":"https://x.test/h?sig=` + leakS + `","nested":"{\"password\":\"` + leakS + `\"}"}`
	once, n := maskSecrets(raw, leakK)
	if n != 3 || strings.Contains(once, leakS) {
		t.Fatalf("once: %q (%d hidden)", once, n)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(once), &v); err != nil {
		t.Fatalf("not JSON any more: %v", err)
	}
	if keys := strings.Index(once, `"token"`) < strings.Index(once, `"url"`) && strings.Index(once, `"url"`) < strings.Index(once, `"nested"`); !keys {
		t.Fatalf("its keys moved: %q", once)
	}
	twice, m := maskSecrets(once, leakK)
	if twice != once || m != 0 {
		t.Fatalf("twice: %q (%d hidden)", twice, m)
	}
}

// Every secret we hold is hidden exactly, in every encoding a far end may
// echo it in, and where the 2 KB the server keeps of an answer cuts it short.
func TestMaskSecretsHidesTheSigningSecretInEveryEncodingAndWhereTheKeepCutsIt(t *testing.T) {
	cut := func(s string) string { return s[:min(len(s), 2048)] }
	hx := hex.EncodeToString([]byte(leakL))
	cases := []struct{ name, raw, look string }{
		{"hex", "sig-src " + hx + " ok", hx},
		{"upper-case hex", "sig-src " + strings.ToUpper(hx) + " ok", strings.ToUpper(hx)},
		{"the first 24 characters where the keep stops", cut("echo: " + strings.Repeat("x", 2048-6-24) + leakL + " more"), leakL[:24]},
		{"the first 9 characters where the keep stops", cut("echo: " + strings.Repeat("x", 2048-6-9) + leakL), leakL[:9]},
		{"its base64's first 12 where the keep stops", cut(strings.Repeat("x", 2048-12) + base64.StdEncoding.EncodeToString([]byte(leakL))), base64.StdEncoding.EncodeToString([]byte(leakL))[:12]},
		{"its URL escape's first 10 in another case", "q=" + strings.ToUpper(url.QueryEscape(leakL + "/+="))[:10], strings.ToUpper(url.QueryEscape(leakL + "/+="))[:10]},
	}
	for _, c := range cases {
		known := leakL
		if strings.Contains(c.name, "URL escape") {
			known = leakL + "/+="
		}
		if out, n := maskSecrets(c.raw, known); strings.Contains(out, c.look) || n == 0 {
			t.Errorf("%s: shown (%d hidden)", c.name, n)
		}
	}
	// Seven characters of it are not enough to tell it from a word.
	if s := "echo: " + leakL[:7]; func() bool { out, n := maskSecrets(s, leakL); return out != s || n != 0 }() {
		t.Errorf("a 7-character prefix was hidden")
	}
}

// A credential word, then within a few characters of punctuation or markup a
// value that looks like a token: hidden, whatever shape holds the two (an
// array of header pairs, an XML element, a table cell, a config dump). The
// far end's text is best effort; these are the shapes CODE-REVIEWER-906 found.
func TestMaskSecretsHidesATokenThatFollowsACredentialWord(t *testing.T) {
	cut := func(s string) string { return s[:min(len(s), 2048)] }
	cases := []struct{ name, raw string }{
		{"header pairs", `{"headers":[["X-Api-Key","` + leakS + `"]]}`},
		{"Node's rawHeaders", `{"rawHeaders":["Host","x.test","X-Api-Key","` + leakS + `"]}`},
		{"HAR name and value", `{"headers":[{"name":"X-Api-Key","value":"` + leakS + `"}]}`},
		{"a set-cookie pair", `[["set-cookie","laravel_session=` + leakS + `"]]`},
		{"an XML element", "<config><password>" + leakS + "</password></config>"},
		{"a namespaced element with attributes", `<wsse:Password Type="x">` + leakS + `</wsse:Password>`},
		{"web.config's add key value", `<appSettings><add key="ApiKey" value="` + leakS + `" /></appSettings>`},
		{"an env table's next cell", "<tr><td>DB_PASSWORD</td><td>" + leakS + "</td></tr>"},
		{"APP_KEY=base64:", "APP_KEY=base64:" + leakS},
		{"STRIPE_KEY=", "STRIPE_KEY=" + leakS},
		{"a JSON APP_KEY", `{"env":{"APP_KEY":"` + leakS + `"}}`},
		{"X-Auth-Key", "X-Auth-Key: " + leakS},
		{"Ocp-Apim-Subscription-Key", "Ocp-Apim-Subscription-Key: " + leakS},
		{"PHP print_r", "Array\n(\n    [password] => " + leakS + "\n)"},
		{"Ruby's =>", `{"password"=>"` + leakS + `"}`},
		{"Go's %+v", "config {URL:https://x.test Token:" + leakS + " Retries:3}"},
		{"a JS object literal", `window.cfg={apiKey:"` + leakS + `",x:1};`},
		{"a YAML list item", "users:\n  - password: " + leakS + "\n    name: a"},
		{"a YAML block scalar", "token: |\n  " + leakS + "\n"},
		{"a dotted key", "spring.datasource.password: " + leakS},
		{"a two-word key", "API Key: " + leakS},
		{"an encoded bracket key", "a=1&client%5Bsecret%5D=" + leakS + "&x=1"},
		{"a session cookie named after a word", "session PHPSESSID=" + leakS},
		{"a client assertion", "grant=x&client_assertion=" + leakS},
		{"a Go-encoded & in a cut echo", cut(`{"url":"https://x.test/h?a=1&token=` + leakS + `","pad":"` + strings.Repeat("x", 3000))},
	}
	for _, c := range cases {
		if out, n := maskSecrets(c.raw); strings.Contains(out, leakS) || n == 0 {
			t.Errorf("%s: shown (%d hidden)", c.name, n)
		}
	}
}

// A value hidden ends what a credential word reaches: what follows it is
// not the word's (an expiry after a hidden token stays), and a text read
// again hides nothing more.
func TestAHiddenValueEndsWhatACredentialWordReaches(t *testing.T) {
	for _, raw := range []string{
		`{"access_token":"` + leakS + `","expires_at":"2026-12-09T10:30:00Z"}`,
		"token=" + leakW + ";v=2026-12-09T10:30:00Z",
	} {
		out, n := maskSecrets(raw)
		if n != 1 || strings.Contains(out, leakS) || strings.Contains(out, leakW) || !strings.Contains(out, "2026-12-09T10:30:00Z") {
			t.Errorf("%q -> %q (%d hidden)", raw, out, n)
		}
		if again, m := maskSecrets(out); again != out || m != 0 {
			t.Errorf("read again: %q (%d hidden)", again, m)
		}
	}
}

// JSON held in a string comes back byte for byte when nothing in it was
// hidden, however the rest of the body was rewritten.
func TestJSONHeldInAStringComesBackAsItWasWhenNothingInItIsHidden(t *testing.T) {
	out, n := maskSecrets(`{"token":"` + leakS + `","payload":"{\n  \"a\": 1\n}"}`)
	if n != 1 || !strings.Contains(out, `"payload":"{\n  \"a\": 1\n}"`) {
		t.Fatalf("%q (%d hidden)", out, n)
	}
}

// What we hold for a webhook: its signing secret, and its address's
// credentials (a userinfo's password, a token as its user, a query value
// under a credential's key or that looks like a token), never its ordinary
// query values.
func TestHeldSecretsAreTheSigningSecretAndTheAddresssCredentials(t *testing.T) {
	got := HeldSecrets(leakK, "https://TESTUSERzz7:"+leakW+"@x.test/api/h?code=TESTCODEqq7&sig=abcdefg&page=2&sort=desc")
	want := map[string]bool{leakK: true, leakW: true, "TESTUSERzz7": true, "TESTCODEqq7": true, "abcdefg": true}
	if len(got) != len(want) {
		t.Fatalf("held %q", got)
	}
	for _, h := range got {
		if !want[h] {
			t.Fatalf("held %q, not a credential", h)
		}
	}
	if got := HeldSecrets("", "not a url %zz"); len(got) != 0 {
		t.Fatalf("held %q of no secret and a bad address", got)
	}
	// Each is hidden wherever the far end echoes it.
	out, _ := maskSecrets("you sent abcdefg and TESTCODEqq7 as "+leakW, got...)
	if strings.Contains(out, "abcdefg") || strings.Contains(out, "TESTCODEqq7") || strings.Contains(out, leakW) {
		t.Fatalf("shown: %q", out)
	}
}

// A Masker builds its known secrets once, however many texts it masks.
func TestAMaskerBuildsItsKnownSecretsOnce(t *testing.T) {
	saved := buildKnown
	t.Cleanup(func() { buildKnown = saved })
	builds := 0
	buildKnown = func(s []string) (*regexp.Regexp, []variant) { builds++; return saved(s) }
	m := NewMasker(leakK)
	for i := 0; i < 20; i++ {
		if out, _ := m.MaskSecrets("echo " + leakK); strings.Contains(out, leakK) {
			t.Fatalf("shown: %q", out)
		}
	}
	if builds != 1 {
		t.Fatalf("20 texts built %d times", builds)
	}
}

// maskSecrets is one text through a Masker of its own.
func maskSecrets(raw string, known ...string) (string, int) {
	return NewMasker(known...).MaskSecrets(raw)
}
