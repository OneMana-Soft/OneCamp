package business

// What looks like a credential in what a webhook's deliveries keep, hidden
// before any reader sees it: the log's request, its answer and its error, and
// a delivery's last error (Admin › Webhooks, every route that reads them). A
// far end's answer is anything it chose to write, an echo of what it was sent
// or an error page that quotes its own config, and an error can carry the
// address it was sent to; so the server hides, once, for every reader, and the
// web's own masking (components/admin/webhookSecrets.ts) is a second layer.
//
// THREAT MODEL (CR 5014). The routes that read these (GET
// /admin/webhooks/{id}/deliveries, /admin/webhooks/{id}/logs and
// /admin/webhook-logs) are a workspace admin's only: an API token acts as a
// member and never reaches them. What MUST never show is a secret WE hold for
// the webhook, so each is hidden exactly (Masker's known, HeldSecrets): its
// signing secret, whether the webhook is live or removed (its far end isn't
// told of a removal and goes on trusting that secret), in every encoding it
// can be echoed in (as it is, base64 and base64url, hex in any case,
// URL-escaped, JSON's \/, wrapped across lines) and any 8 or more of its
// first characters where the 2 KB the server keeps of an answer stops; and
// the credentials in the webhook's address (its userinfo, a credential in its
// query). A webhook has no configured headers (the sender sets only
// OneCamp's own), so there are none to hide; any it gains join HeldSecrets.
// An address that couldn't be reached is written without the address
// (reachError, deliveries.go). The far end's own text is BEST EFFORT, as
// GitHub and Stripe show delivery bodies to admins: the key rules (a
// credential's key, then its value, in JSON, headers, forms, markup) and ONE
// proximity rule (a credential word, then a value that looks like a token
// within a few characters of punctuation or markup). A shape that gets
// through them is not given a rule of its own.
//
// Masker.MaskSecrets is the one function (a Masker for a page of texts, its
// known secrets built once); the rules below are its parts. A rule that is not sure leaves the text alone: a body
// that is ordinary words comes back byte for byte, and a JSON body in which
// nothing was hidden comes back as it was sent.

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Mask is what a hidden value reads as: the web's MASK, so its count of
// what was hidden includes what the server hid.
const Mask = "••••••••"

// secretKey is a key whose value is a credential, read with its separators
// gone (api_key, X-Api-Key and apiKey are one key): a secret, a token, a
// password, an API, access or private key, a signature, a cookie, a session
// id, an authorization or credential; and the short keys that are nothing
// else in a query (sig for a SAS or presigned URL, key for an API key, auth,
// jwt, pass). author, keyboard, token_count and session_title are not.
var secretKey = regexp.MustCompile(`secret|token|passw(or)?d|pwd|apikey|accesskey|privatekey|authorization|signature|cookie|credential|bearer|sessionid$|^session$|^(sig|key|auth|jwt|pass)$`)

// numberKey is a credential's key whose value may be a number (a PIN, an OTP,
// a numeric password or secret), hidden as any other value is. Under any
// other key a number stays: token_count is a count.
var numberKey = regexp.MustCompile(`passw(or)?d|pwd|secret|pin$|otp$|^otp|apikey|privatekey|credential`)

// keyWord is a word a credential follows (the proximity rule) that is no key
// of its own: a name ending in key (APP_KEY, X-Auth-Key,
// Ocp-Apim-Subscription-Key), an OAuth client assertion, a PHP session id;
// but not a key of another kind (otherKey).
var (
	keyWord  = regexp.MustCompile(`key$|assertion|sessid`)
	otherKey = regexp.MustCompile(`(public|primary|foreign|sort|partition|idempotency|cache|issue|project|object|dedup)key$`)
)

var notKeyChars = regexp.MustCompile(`[^a-z0-9]`)

// keyName is k read as a key: unescaped (client%5Bsecret%5D), in lower case,
// with its separators gone (api_key, X-Api-Key and apiKey are one key).
func keyName(k string) string {
	if u, err := url.QueryUnescape(k); err == nil {
		k = u
	}
	return notKeyChars.ReplaceAllString(strings.ToLower(k), "")
}

func isSecretKey(k string) bool { return secretKey.MatchString(keyName(k)) }

func isNumberKey(k string) bool { return numberKey.MatchString(keyName(k)) }

// isCredWord is a word a credential's value may follow: a credential's key,
// or a keyWord.
func isCredWord(w string) bool {
	n := keyName(w)
	return secretKey.MatchString(n) || (keyWord.MatchString(n) && !otherKey.MatchString(n))
}

// The text rules, in the order they run (masker.text).
var (
	// A PEM block's body, to its END line or the end of what was kept. A
	// certificate, a public key and a CRL are public, and stay.
	pemBlock = regexp.MustCompile(`(?s)(-----BEGIN ([A-Z0-9 ]{1,40})-----)(.*?)(-----END [A-Z0-9 ]{1,40}-----|\z)`)
	// A multipart part's value, when its name is a credential's.
	multipartPart = regexp.MustCompile(`(?i)(content-disposition:[^\r\n]*?\bname\s*=\s*"?([^";\r\n]+)"?[^\r\n]*(?:\r?\n[^\r\n]+)*\r?\n\r?\n)((?s:.*?))(\r?\n--|\z)`)
	// An HTML tag, and in it a name and a value: <input name="csrf_token"
	// value="…">, <meta name="csrf-token" content="…">, web.config's <add
	// key="ApiKey" value="…">.
	htmlTag   = regexp.MustCompile(`(?i)<[a-z][^<>]*>`)
	htmlName  = regexp.MustCompile(`(?i)\b(?:name|id|property|key)\s*=\s*["']([^"']{1,64})["']`)
	htmlValue = regexp.MustCompile(`(?i)(\b(?:value|content)\s*=\s*)("[^"]*"|'[^']*'|[^\s>]+)`)
	// A URL's userinfo password: https://user:pass@host.
	urlUserinfo = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.\-]{0,20}://[^\s/:@"'<>]{1,256}:)([^\s/@"'<>]{1,256})@`)
	// "key": "value" in text that isn't whole JSON (a body cut at the 2 KB the
	// server keeps, so its last value may have no closing quote; JSON in an
	// HTML page), and its single-quoted (Python) and escaped (JSON held in a
	// JSON string) forms.
	quotedPair  = regexp.MustCompile(`("([^"\\\r\n]{1,64})"\s*:\s*")((?:[^"\\]|\\.)*)("|\z)`)
	singlePair  = regexp.MustCompile(`('([^'\\\r\n]{1,64})'\s*:\s*')((?:[^'\\]|\\.)*)('|\z)`)
	escapedPair = regexp.MustCompile(`(\\"([^"\\]{1,64})\\"\s*:\s*\\")((?:[^"\\]|\\[^"])*)(\\"|\z)`)
	// A header line, Key: value: at a line's start, indented or not, in any
	// case (and YAML's key: value), or after a quote (curl -H "X-Api-Key: …")
	// or an escaped newline (headers held in a JSON string).
	headerLine = regexp.MustCompile(`(?m)((?:^|["']|\\n)[ \t]*([A-Za-z0-9_-]{1,64})[ \t]*:[ \t]*["']?)((?:[^\r\n"'\\]|\\[^nr"'])+)`)
	// key=value in a URL's query or fragment, a form, a log line or code:
	// after the start, ? & # ; , a space, a quote or a parenthesis. Its value
	// may be quoted, and cut before its closing quote.
	keyValue = regexp.MustCompile(`(^|[?&#\s;,"'(])([A-Za-z0-9_.\-\[\]]{1,64})(\s*=\s*)("(?:[^"\\]|\\.)*"?|'[^']*'?|[^&\s;,"'#)<>]+)`)
	// An HTTP authorization's credentials, in any case: Bearer …, Basic ….
	authScheme = regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)([A-Za-z0-9._~+/\-]{6,}=*)`)
	// A word, not a credential, a capital first or not: "Bearer
	// authentication is required", "Basic Authentication required".
	plainWord = regexp.MustCompile(`^[A-Z]?[a-z]+$`)
	// A YAML block scalar's mark (token: |): its value is on the lines under
	// it, where the proximity rule reads it.
	blockScalar = regexp.MustCompile(`^[|>][+-]?[0-9]?$`)
	// The words of a name in letters of both cases: Authentication,
	// ResourceNotFound, X-Api-Key, iPhone; not TESTsecret.
	casedWord = regexp.MustCompile(`^(?:[A-Z]{1,5}|[A-Z]?[a-z]+(?:[A-Z][a-z]+)*)$`)
)

// credStems are what a credential word holds (isCredWord reads the word
// they are in), looked for with strings.Index: a regexp with a name around
// them read a 64 KB body at a third of the speed.
var credStems = []string{"secret", "token", "pass", "pwd", "key", "auth", "bearer", "cookie", "sess", "sig", "credential", "assertion", "jwt"}

// isWordByte is a byte of a name a credential word is (X-Api-Key,
// spring.datasource.password, client%5Bsecret%5D).
func isWordByte(c byte) bool { return isAlnum(c) || strings.IndexByte("_.%-", c) >= 0 }

// credWords is where each name holding a credStem is in s, in order, each
// once; a name ends at a letter or digit (KEY in "PUBLIC KEY-----").
func credWords(s string) [][2]int {
	low := []byte(lowerASCII(s))
	at := map[int]int{}
	for _, stem := range credStems {
		for i := 0; ; {
			j := bytes.Index(low[i:], []byte(stem))
			if j < 0 {
				break
			}
			h := i + j
			a, b := h, h+len(stem)
			for a > 0 && isWordByte(s[a-1]) {
				a--
			}
			for b < len(s) && isWordByte(s[b]) {
				b++
			}
			for b > a && !isAlnum(s[b-1]) {
				b--
			}
			at[a] = b
			i = max(b, h+1)
		}
	}
	words := make([][2]int, 0, len(at))
	for a, b := range at {
		words = append(words, [2]int{a, b})
	}
	sort.Slice(words, func(i, j int) bool { return words[i][0] < words[j][0] })
	return words
}

// near is how far after a credential word its value may start.
const near = 32

// tokenLike is a value that looks made by a machine, not written: 8
// characters or more, with a digit and a letter, or with letters of both
// cases that are not words.
func tokenLike(v string) bool {
	if len(v) < 8 {
		return false
	}
	var digit, lower, upper bool
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		}
	}
	if digit && (lower || upper) {
		return true
	}
	if !lower || !upper {
		return false
	}
	for _, w := range strings.FieldsFunc(v, func(r rune) bool { return r >= 128 || !isLetter(byte(r)) }) {
		if !casedWord.MatchString(w) {
			return true
		}
	}
	return false
}

func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isAlnum(c byte) bool  { return isLetter(c) || (c >= '0' && c <= '9') }

// isTokenByte is a byte a token's value holds: base64 and base64url, hex, a
// JWT's dots, an escape's %, a prefix's colon (base64:…).
func isTokenByte(c byte) bool { return isAlnum(c) || strings.IndexByte("_-+/=.~%:", c) >= 0 }

// isNameByte is a byte of a name a value is put under (value=, "value":).
func isNameByte(c byte) bool { return isAlnum(c) || c == '_' || c == '.' || c == '-' }

// proximity hides a value that looks like a token (tokenLike) when it follows
// a credential word (isCredWord) within near bytes of punctuation, markup and
// the names a value is put under: [["X-Api-Key","…"]], {"name":"X-Api-Key",
// "value":"…"}, <wsse:Password Type="x">…, <td>DB_PASSWORD</td><td>…,
// APP_KEY=base64:…, [password] => …, {Token:…}. Never past a sentence's words
// ("password must be …"), a value already hidden, or a PEM line.
func (m *masker) proximity(s string) string {
	var b strings.Builder
	last := 0
	for _, w := range credWords(s) {
		if w[0] < last || !isCredWord(s[w[0]:w[1]]) {
			continue
		}
		v0, v1 := valueNear(s, w[1])
		if v0 < 0 {
			continue
		}
		b.WriteString(s[last:v0])
		b.WriteString(m.hide(s[v0:v1]))
		last = v1
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// valueNear is where the token-like value after a credential word that ends
// at i starts and ends, or -1.
func valueNear(s string, i int) (int, int) {
	if strings.HasPrefix(s[i:], "-----") {
		return -1, -1
	}
	end := min(len(s), i+near)
	for p := i; p < end; {
		switch c := s[p]; {
		case isAlnum(c):
			q := p
			for q < len(s) && isTokenByte(s[q]) {
				q++
			}
			if tokenLike(s[p:q]) {
				return p, q
			}
			// A name a value is put under, not a word of a sentence.
			r := p
			for r < len(s) && r-p <= 16 && isNameByte(s[r]) {
				r++
			}
			if r == len(s) || r-p > 16 || strings.IndexByte(`"':=>`, s[r]) < 0 {
				return -1, -1
			}
			p = r
		case c == '<':
			t := strings.IndexByte(s[p+1:min(len(s), p+near)], '>')
			if t < 0 || strings.IndexByte(s[p+1:p+1+t], '<') >= 0 {
				return -1, -1
			}
			p += t + 2
		case strings.HasPrefix(s[p:], Mask[:3]):
			// Hidden already: what follows is not this word's.
			return -1, -1
		default:
			p++
		}
	}
	return -1, -1
}

// HeldSecrets is what we hold for a webhook that its far end could echo:
// its signing secret, and the credentials in its address: its userinfo's
// password (and its user, when that looks like a token), and each query
// value under a credential's key or that looks like a token (Azure's ?code=,
// a SAS ?sig=). Each is hidden exactly, as Masker's known.
func HeldSecrets(signing, address string) []string {
	var held []string
	if signing != "" {
		held = append(held, signing)
	}
	u, err := url.Parse(address)
	if address == "" || err != nil {
		return held
	}
	if u.User != nil {
		if p, ok := u.User.Password(); ok {
			held = append(held, p)
		}
		if n := u.User.Username(); tokenLike(n) {
			held = append(held, n)
		}
	}
	for k, vs := range u.Query() {
		for _, v := range vs {
			if isSecretKey(k) || tokenLike(v) {
				held = append(held, v)
			}
		}
	}
	return held
}

// minKnown is the fewest characters of a known secret that are hidden: one
// shorter can't be told from a word.
const minKnown = 6

// minPrefix is the fewest of a known secret's first characters hidden where
// a text stops (the 2 KB the server keeps of an answer).
const minPrefix = 8

// variant is one spelling of a known secret: as it is, JSON's \/, base64 or
// base64url, and (fold: in any case) URL-escaped or hex.
type variant struct {
	v    string
	fold bool
}

// knownPattern is the known secrets and their encodings (as it is, JSON's
// \/, base64 and base64url padded or not, URL-escaped, hex), each matched even
// when it is wrapped or split across lines; nil when there is none long
// enough to find. Its variants are for the prefix where a text stops.
func knownPattern(secrets []string) (*regexp.Regexp, []variant) {
	seen := map[string]bool{}
	var plain, escaped []string
	for _, k := range secrets {
		if len(k) < minKnown {
			continue
		}
		for _, v := range []string{k, strings.ReplaceAll(k, "/", `\/`),
			base64.StdEncoding.EncodeToString([]byte(k)), base64.RawStdEncoding.EncodeToString([]byte(k)),
			base64.URLEncoding.EncodeToString([]byte(k)), base64.RawURLEncoding.EncodeToString([]byte(k))} {
			if !seen[v] {
				seen[v] = true
				plain = append(plain, v)
			}
		}
		for _, v := range []string{url.QueryEscape(k), url.PathEscape(k), hex.EncodeToString([]byte(k))} {
			if !seen[strings.ToLower(v)] {
				seen[strings.ToLower(v)] = true
				escaped = append(escaped, v)
			}
		}
	}
	if len(plain) == 0 {
		return nil, nil
	}
	// Longest first: a secret's base64 holds no shorter variant's whole, but
	// its padded form does its unpadded one.
	byLength := func(s []string) { sort.Slice(s, func(i, j int) bool { return len(s[i]) > len(s[j]) }) }
	byLength(plain)
	byLength(escaped)
	// Between any two characters: a line break (wrapped, or held in a JSON
	// string as \n) and the indent after it.
	const wrap = `(?:\r?\n[ \t]*|(?:\\r)?\\n[ \t]*)?`
	spell := func(v string) string {
		parts := make([]string, 0, len(v))
		for _, r := range v {
			parts = append(parts, regexp.QuoteMeta(string(r)))
		}
		return strings.Join(parts, wrap)
	}
	alts := make([]string, 0, len(plain)+len(escaped))
	variants := make([]variant, 0, len(plain)+len(escaped))
	for _, v := range escaped {
		// %2F and %2f are one escape, and hex is hex in either case.
		alts = append(alts, `(?i:`+spell(v)+`)`)
		variants = append(variants, variant{v, true})
	}
	for _, v := range plain {
		alts = append(alts, spell(v))
		variants = append(variants, variant{v, false})
	}
	return regexp.MustCompile(strings.Join(alts, "|")), variants
}

// buildKnown builds a Masker's known secrets (a seam: a test counts builds).
var buildKnown = knownPattern

// A Masker hides what looks like a credential (MaskSecrets) with a set of
// known secrets built once: a page of a webhook's logs or deliveries builds
// one for the webhook, not one for each text.
type Masker struct {
	known    *regexp.Regexp
	variants []variant
}

// NewMasker is a Masker that hides known (HeldSecrets) wherever it appears.
func NewMasker(known ...string) *Masker {
	re, vs := buildKnown(known)
	return &Masker{known: re, variants: vs}
}

// masker is one Mask: its Masker and how many values it hid.
type masker struct {
	*Masker
	n int
}

// MaskSecrets answers raw with what looks like a credential hidden, and how
// many values were. JSON is read as JSON, at any
// depth: every string under a credential's key is hidden (a number too under
// a numberKey), and every other string is read as text (so a URL's query, a
// Bearer in an error, JSON held in a string are found). Text is read for PEM
// blocks, multipart parts, HTML inputs, a URL's userinfo, "key": "value",
// header lines in any case or indent, key=value, Bearer and Basic
// credentials, a value cut by the server's 2 KB keep included, and a token
// near a credential word (proximity), in a JSON body too. Any of k's known
// secrets is hidden wherever it appears, in every encoding, wrapped, or cut
// where the text stops. Pure.
func (k *Masker) MaskSecrets(raw string) (string, int) {
	if raw == "" {
		return "", 0
	}
	m := &masker{Masker: k}
	if out, ok := m.json(raw); ok {
		if m.n == 0 {
			out = raw
		}
		// A credential word and its value held as two JSON strings: a header
		// pair, a HAR name and value.
		return m.proximity(out), m.n
	}
	return m.text(raw), m.n
}

// json is raw read as JSON, in its own order, compact; ok is false when raw
// isn't JSON (text, or a body cut short).
func (m *masker) json(raw string) (string, bool) {
	t := strings.TrimSpace(raw)
	if t == "" || (t[0] != '{' && t[0] != '[' && t[0] != '"') || !json.Valid([]byte(t)) {
		return "", false
	}
	dec := json.NewDecoder(strings.NewReader(t))
	dec.UseNumber()
	var b bytes.Buffer
	if err := m.value(dec, &b, false, false); err != nil {
		return "", false
	}
	return b.String(), true
}

var errNotJSON = errors.New("hooks: not JSON")

// value writes the next JSON value of dec into b; under is whether a
// credential's key holds it, num whether a numberKey does (a number is
// hidden too).
func (m *masker) value(dec *json.Decoder, b *bytes.Buffer, under, num bool) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			b.WriteByte('{')
			for i := 0; dec.More(); i++ {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, ok := kt.(string)
				if !ok {
					return errNotJSON
				}
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(quote(k))
				b.WriteByte(':')
				if err := m.value(dec, b, under || isSecretKey(k), num || isNumberKey(k)); err != nil {
					return err
				}
			}
			b.WriteByte('}')
		case '[':
			b.WriteByte('[')
			for i := 0; dec.More(); i++ {
				if i > 0 {
					b.WriteByte(',')
				}
				if err := m.value(dec, b, under, num); err != nil {
					return err
				}
			}
			b.WriteByte(']')
		default:
			return errNotJSON
		}
		// The closing delimiter.
		_, err := dec.Token()
		return err
	case string:
		if under && v != "" && !masked(v) {
			m.n++
			b.WriteString(quote(Mask))
			return nil
		}
		b.WriteString(quote(m.str(v)))
	case json.Number:
		if num {
			m.n++
			b.WriteString(quote(Mask))
			return nil
		}
		b.WriteString(v.String())
	case bool:
		if v {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case nil:
		b.WriteString("null")
	default:
		return errNotJSON
	}
	return nil
}

// str is a JSON string's text hidden: JSON held in it read as JSON (and
// written back as a string), anything else as text.
func (m *masker) str(s string) string {
	t := strings.TrimSpace(s)
	if t != "" && (t[0] == '{' || t[0] == '[') {
		before := m.n
		if out, ok := m.json(t); ok {
			if m.n == before {
				return s
			}
			return out
		}
	}
	return m.text(s)
}

func quote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// masked is a value that is already the mask (the server's own, read again).
func masked(v string) bool { return strings.Trim(v, "•") == "" }

// hide counts one value hidden, unless it is empty or hidden already.
func (m *masker) hide(v string) string {
	if v == "" || masked(v) {
		return v
	}
	m.n++
	return Mask
}

// text is s with every text rule run over it.
func (m *masker) text(s string) string {
	s = replaceGroups(pemBlock, s, func(g []string) string {
		if strings.Contains(g[2], "CERTIFICATE") || strings.Contains(g[2], "PUBLIC") || strings.Contains(g[2], "CRL") {
			return g[0]
		}
		return g[1] + m.hide(g[3]) + g[4]
	})
	if m.known != nil {
		s = m.cutTail(m.knownSecrets(s))
	}
	s = replaceGroups(multipartPart, s, func(g []string) string {
		if !isSecretKey(g[2]) {
			return g[0]
		}
		return g[1] + m.hide(g[3]) + g[4]
	})
	s = htmlTag.ReplaceAllStringFunc(s, func(tag string) string {
		name := htmlName.FindStringSubmatch(tag)
		if name == nil || !isSecretKey(name[1]) {
			return tag
		}
		return replaceGroups(htmlValue, tag, func(g []string) string { return g[1] + m.quoted(g[2]) })
	})
	s = replaceGroups(urlUserinfo, s, func(g []string) string { return g[1] + m.hide(g[2]) + "@" })
	for _, pair := range []*regexp.Regexp{quotedPair, singlePair, escapedPair} {
		s = replaceGroups(pair, s, func(g []string) string {
			if !isSecretKey(g[2]) {
				return g[0]
			}
			return g[1] + m.hide(g[3]) + g[4]
		})
	}
	s = replaceGroups(headerLine, s, func(g []string) string {
		v := strings.TrimRight(g[3], " \t")
		if !isSecretKey(g[2]) || blockScalar.MatchString(v) {
			return g[0]
		}
		return g[1] + m.hide(v) + g[3][len(v):]
	})
	s = m.keyValues(s)
	s = replaceGroups(authScheme, s, func(g []string) string {
		if plainWord.MatchString(g[3]) {
			return g[0]
		}
		return g[1] + g[2] + m.hide(g[3])
	})
	return m.proximity(s)
}

// knownSecrets hides every known variant in s. A text with no line break
// (none, nor JSON's \n) can't hold one wrapped, so each is looked for as it
// is, in the pattern's order (strings.Index; in any case for a fold
// variant): the pattern read a 64 KB body at a third of the speed.
func (m *masker) knownSecrets(s string) string {
	if strings.IndexByte(s, '\n') >= 0 || strings.Contains(s, `\n`) {
		return m.known.ReplaceAllStringFunc(s, func(string) string { m.n++; return Mask })
	}
	for _, v := range m.variants {
		for {
			i := strings.Index(s, v.v)
			if v.fold {
				i = strings.Index(lowerASCII(s), strings.ToLower(v.v))
			}
			if i < 0 {
				break
			}
			m.n++
			s = s[:i] + Mask + s[i+len(v.v):]
		}
	}
	return s
}

// lowerASCII is s with A-Z in lower case, every other byte where it was.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// cutTail hides the end of s when it is the first minPrefix characters or
// more of a known secret's variant, where the 2 KB the server keeps of an
// answer stopped it (the whole is the known pattern's).
func (m *masker) cutTail(s string) string {
	for _, v := range m.variants {
		for p := max(len(s)-len(v.v)+1, 0); p <= len(s)-minPrefix; p++ {
			tail := s[p:]
			if (v.fold && strings.EqualFold(tail, v.v[:len(tail)])) || (!v.fold && strings.HasPrefix(v.v, tail)) {
				return s[:p] + m.hide(tail)
			}
		}
	}
	return s
}

// keyValues hides each key=value whose key is a credential's. A quoted value
// under any other key is read for pairs too: href="/cb?client_secret=…".
func (m *masker) keyValues(s string) string {
	return replaceGroups(keyValue, s, func(g []string) string {
		if isSecretKey(g[2]) {
			return g[1] + g[2] + g[3] + m.quoted(g[4])
		}
		v := g[4]
		if v == "" || (v[0] != '"' && v[0] != '\'') {
			return g[0]
		}
		inner, end := v[1:], ""
		if len(inner) > 0 && inner[len(inner)-1] == v[0] {
			inner, end = inner[:len(inner)-1], string(v[0])
		}
		return g[1] + g[2] + g[3] + string(v[0]) + m.keyValues(inner) + end
	})
}

// quoted hides a value that may be quoted, keeping its quotes: "…", '…', or
// one cut before its closing quote.
func (m *masker) quoted(v string) string {
	if v == "" {
		return v
	}
	if q := v[0]; q == '"' || q == '\'' {
		inner, end := v[1:], ""
		if len(inner) > 0 && inner[len(inner)-1] == q {
			inner, end = inner[:len(inner)-1], string(q)
		}
		return string(q) + m.hide(inner) + end
	}
	return m.hide(v)
}

// replaceGroups is re.ReplaceAllStringFunc with each match's groups.
func replaceGroups(re *regexp.Regexp, s string, f func(groups []string) string) string {
	idx := re.FindAllStringSubmatchIndex(s, -1)
	if idx == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range idx {
		g := make([]string, len(loc)/2)
		for i := range g {
			if loc[2*i] >= 0 {
				g[i] = s[loc[2*i]:loc[2*i+1]]
			}
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(f(g))
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}
