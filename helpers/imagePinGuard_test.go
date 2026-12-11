package helpers

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// No compose file may name an image whose contents can change without anyone deciding they should.
//
// WHY, MEASURED RATHER THAN ASSUMED. THIRTY of the fifty-one image references across the compose files
// were floating: `:latest`, or in one case no tag at all. Checking the eight distinct upstream images
// against Docker Hub found that `latest` had ALREADY MOVED for every single one of them — beta was
// running Redis 8.6.2 while `latest` had reached 8.6.5, Dgraph v25.3.3, EMQX 6.0.0, LiveKit v1.11.0.
// So the deployed stack was a set of versions nobody chose, recorded nowhere, and a `docker compose
// pull` aimed at any of them would have moved a datastore under a live workspace.
//
// WORSE, AND THIS IS THE PART THAT MADE IT URGENT. For three of the eight — ratel, opensearch and
// opensearch-dashboards — NO published tag matched the running image's digest at all. Upstream had
// re-pushed or pruned it. The running configuration was not reproducible from any tag in existence: if
// those containers had been removed, what came back would necessarily have been something else.
//
// AND THE SHIPPED STACK DIFFERED FROM THE TESTED ONE. distribute-compose.yml named `minio/minio` with
// no tag while final-compose.yml pinned a RELEASE. Docker reads a missing
// tag as `latest`, so object storage was one version on the two stacks under test and a floating,
// different one on the stack customers receive. Nothing in review shows that, because the line looks
// like an image reference and is.
//
// Every pin was established by matching the RUNNING image's manifest digest against the repository's
// published tags, not by reading a version label — a label says what upstream built, a digest says what
// is executing. Where no tag matched, the compose file says so inline, because the pin is then a
// version choice rather than a record.
//
// The tags here are deliberately versions and not digests. A digest is immutable, which is the argument
// for it, but it is also unreadable at a glance and it breaks when upstream prunes it — a loud failure
// in a customer's install. Versions are legible in review, reproducible in practice, and the thing an
// operator actually reasons about. tinyproxy is pinned by digest precisely because it is the exception:
// upstream publishes exactly one tag, so there is no version to name. TestEveryDigestPinStillResolves
// makes a pruned digest the release gate's failure rather than the customer's.
const (
	// floatingLatest is the tag Docker assumes when none is given, which is why a bare `image: foo/bar`
	// is the same fault as writing it out.
	floatingLatest = "latest"

	// minImageRefs is the "am I scanning anything" floor. Fifty-one references exist today across six
	// files; twenty is low enough to survive a stack being retired and high enough that a pattern which
	// has stopped matching fails here rather than passing vacuously.
	minImageRefs = 20
)

var (
	composeImageLine = regexp.MustCompile(`^\s+image:\s*"?([^"\s]+)"?\s*$`)
	composeBuildKey  = regexp.MustCompile(`^\s+build:\s*$`)

	// ${VAR:-default} — the default is what has to be checked, since it is what applies when nobody
	// sets the variable, which is the normal case.
	varWithDefault = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*:-(.*)\}$`)
	// ${VAR} with no default: unset interpolates to empty and compose rejects the reference outright, so
	// the environment is genuinely required to supply it. Pinned, just not here.
	varNoDefault = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)
)

// locallyBuiltImages are exempt, and the reason is not "we could not be bothered".
//
// These are built from a Dockerfile in this repository by the compose file that names them. Nothing
// pulls them from a registry, so there is no upstream that can change them: the bytes move only when
// somebody runs a build, which is a deliberate act with a diff attached. That is a different risk from
// a tag another organisation controls, and it is the only reason an exemption is defensible.
//
// The exemption is not taken on trust — TestFloatingImageExemptionsAreRealBuilds asserts each of these
// services actually declares `build:`, so the list cannot be used to park a pulled image.
//
// STILL WORTH DOING, SEPARATELY: go_service_onecamp:1.0 shows the house convention is to version its
// own artefacts, and these two do not follow it, so "which build is running" has no answer. Fixing that
// means versioning the build targets, which is a change to how releases are cut rather than to a tag.
var locallyBuiltImages = map[string]string{
	"onecamp/code-runner":        "built from other-services/code-runner by the compose file that names it",
	"onecamp/code-runner-coding": "built from other-services/code-runner by the coding overlay",
}

// imageSite is one image reference, kept with enough context for a failure to name a line to open.
type imageSite struct {
	file     string
	line     int
	service  string
	ref      string
	hasBuild bool
}

// splitRef separates an image reference into repository and version (tag or digest).
//
// The colon scan has to ignore anything inside ${...}, and that is not fussiness. The first version of
// this used strings.LastIndex(ref, ":"), which on
//
//	opensearchproject/opensearch:${OPENSEARCH_VERSION:-latest}
//
// finds the colon in the VARIABLE and returns "-latest}" as the tag. That parses as neither `latest` nor
// a variable, so the reference read as pinned while defaulting to latest — the exact shape this guard
// exists to catch, waved through by the guard. Caught by negative-verifying the check rather than by it
// passing, which is the only way that class of bug surfaces.
//
// A colon before the last slash is a registry port (registry:5000/image), not a tag.
//
// A reference written whole as ${NAME:-<ref>} is read as <ref>, which is what compose runs whenever
// NAME is unset or empty: the form an image pinned by digest alone takes so that a pruned pin can fall
// back to its floating tag (scripts/floating-only-images.txt).
func splitRef(ref string) (repo, version string, hasVersion bool) {
	ref = wholeRefDefault(ref)
	if at := strings.Index(ref, "@"); at >= 0 {
		return ref[:at], ref[at+1:], true
	}

	start := strings.LastIndex(ref, "/") + 1
	depth := 0
	for i := start; i < len(ref); i++ {
		switch {
		case strings.HasPrefix(ref[i:], "${"):
			depth++
			i++ // skip the brace so it is not re-read
		case ref[i] == '}' && depth > 0:
			depth--
		case ref[i] == ':' && depth == 0:
			return ref[:i], ref[i+1:], true
		}
	}
	return ref, "", false
}

// wholeRefDefault returns <ref> for a reference written whole as ${NAME:-<ref>}, and ref otherwise.
// The opening brace has to be the one that closes last: ${A:-x}:${B:-y} also starts with ${ and ends
// with }, and it is a repository and a tag, each from a variable, not one reference.
func wholeRefDefault(ref string) string {
	m := varWithDefault.FindStringSubmatch(ref)
	if m == nil {
		return ref
	}
	depth := 0
	for i := 0; i < len(ref); i++ {
		switch {
		case strings.HasPrefix(ref[i:], "${"):
			depth++
			i++
		case ref[i] == '}':
			depth--
			if depth == 0 && i != len(ref)-1 {
				return ref
			}
		}
	}
	return m[1]
}

// repository returns the image name without its tag or digest.
func (s imageSite) repository() string {
	repo, _, _ := splitRef(s.ref)
	return repo
}

// version returns the tag or digest, and whether one was written at all.
func (s imageSite) version() (string, bool) {
	_, v, ok := splitRef(s.ref)
	return v, ok
}

// imageSites returns every image reference across every compose file in the repository.
//
// Globs rather than listing files, on purpose and unlike composeRestartGuard_test.go: that guard makes a
// claim about a known set of deployed stacks, so a glob matching nothing would silently assert nothing.
// The claim here is "wherever an image is named, it is pinned", which has to cover a compose file nobody
// has written yet. minImageRefs is what stops an empty glob passing.
//
// Reuses composeServiceLine from composeRestartGuard_test.go rather than declaring a third copy of the
// same pattern. That matters: the two copies that existed had the same blind spot, and a service key
// with a trailing comment was invisible to both.
func imageSites(t *testing.T) []imageSite {
	t.Helper()

	paths, err := filepath.Glob("../*compose*.yml")
	if err != nil {
		t.Fatalf("globbing compose files: %v", err)
	}
	sort.Strings(paths)

	var sites []imageSite
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}

		service, hasBuild, inServices := "", false, false
		pending := map[string]*imageSite{}
		for i, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "services:") {
				inServices = true
				continue
			}
			if inServices && composeTopLevelKey.MatchString(line) {
				inServices = false
			}
			if !inServices {
				continue
			}
			if m := composeServiceLine.FindStringSubmatch(line); m != nil {
				service, hasBuild = m[1], false
				continue
			}
			if service == "" {
				continue
			}
			if composeBuildKey.MatchString(line) {
				hasBuild = true
				if s, ok := pending[service]; ok {
					s.hasBuild = true
				}
			}
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if m := composeImageLine.FindStringSubmatch(line); m != nil {
				sites = append(sites, imageSite{
					file: filepath.Base(path), line: i + 1,
					service: service, ref: m[1], hasBuild: hasBuild,
				})
				pending[service] = &sites[len(sites)-1]
			}
		}
	}

	if len(sites) < minImageRefs {
		t.Fatalf("found %d image reference(s) across ../*compose*.yml, expected at least %d. Either the "+
			"images moved out of compose or this pattern no longer matches them; a check that scans "+
			"nothing passes for the wrong reason", len(sites), minImageRefs)
	}
	return sites
}

// isFloating reports whether a reference can change contents without a decision, and why.
func isFloating(s imageSite) (bool, string) {
	v, ok := s.version()
	if !ok {
		return true, "no tag at all, which Docker reads as :latest"
	}
	if v == floatingLatest {
		return true, "literal :latest"
	}
	if m := varWithDefault.FindStringSubmatch(v); m != nil {
		if m[1] == floatingLatest || m[1] == "" {
			return true, fmt.Sprintf("variable defaulting to %q, which applies whenever it is unset", m[1])
		}
		return false, ""
	}
	if varNoDefault.MatchString(v) {
		// Unset interpolates to empty and compose refuses the reference, so the environment must supply
		// it. Pinned somewhere else, which is a legitimate arrangement.
		return false, ""
	}
	return false, ""
}

func TestNoComposeImageFloats(t *testing.T) {
	var problems []string
	exempted := 0

	for _, s := range imageSites(t) {
		floating, why := isFloating(s)
		if !floating {
			continue
		}
		if _, ok := locallyBuiltImages[s.repository()]; ok {
			exempted++
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"%s:%d (%s) names %s — %s", s.file, s.line, s.service, s.ref, why))
	}

	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("%d image reference(s) can change contents without anyone deciding they should. Every "+
			"one of the eight upstream tags previously left floating here had ALREADY moved by the time "+
			"it was measured, so this is not a theoretical property:\n  %s\n"+
			"Pin the version the host is actually running — match the running image's digest against the "+
			"repository's published tags rather than trusting a version label.",
			len(problems), strings.Join(problems, "\n  "))
	}
	if exempted == 0 {
		t.Error("no reference matched locallyBuiltImages, so that exemption list is now dead weight " +
			"pretending to be a policy. Remove it or correct it.")
	}
}

// An exemption for a locally built image must describe a locally built image.
func TestFloatingImageExemptionsAreRealBuilds(t *testing.T) {
	seen := map[string]bool{}

	for _, s := range imageSites(t) {
		repo := s.repository()
		if _, ok := locallyBuiltImages[repo]; !ok {
			continue
		}
		seen[repo] = true
		if !s.hasBuild {
			t.Errorf("%s:%d (%s) uses %s, which locallyBuiltImages exempts from pinning on the grounds "+
				"that it is built here — but this service declares no `build:`, so it is PULLED from a "+
				"registry and the exemption is false", s.file, s.line, s.service, s.ref)
		}
	}

	for repo, reason := range locallyBuiltImages {
		if !seen[repo] {
			t.Errorf("locallyBuiltImages exempts %q (%q) but no compose file names it. An exemption for "+
				"something that no longer exists is a claim nobody is checking", repo, reason)
		}
	}
}

// One image, one version, everywhere.
//
// distribute-compose.yml shipped an untagged minio while the two stacks under test pinned a RELEASE, so
// customers ran a different object store from the one anything was verified against. A per-file version
// is invisible in review because each line, read alone, looks right.
func TestComposeImageVersionsAgreeAcrossFiles(t *testing.T) {
	// repository -> version -> where it is written
	byRepo := map[string]map[string][]string{}

	for _, s := range imageSites(t) {
		if _, ok := locallyBuiltImages[s.repository()]; ok {
			continue
		}
		v, ok := s.version()
		if !ok {
			continue // already reported by TestNoComposeImageFloats
		}
		repo := s.repository()
		if byRepo[repo] == nil {
			byRepo[repo] = map[string][]string{}
		}
		byRepo[repo][v] = append(byRepo[repo][v], fmt.Sprintf("%s:%d", s.file, s.line))
	}

	var repos []string
	for repo := range byRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)

	for _, repo := range repos {
		versions := byRepo[repo]
		if len(versions) <= 1 {
			continue
		}
		var detail []string
		var keys []string
		for v := range versions {
			keys = append(keys, v)
		}
		sort.Strings(keys)
		for _, v := range keys {
			sites := versions[v]
			sort.Strings(sites)
			detail = append(detail, fmt.Sprintf("%s <- %s", v, strings.Join(sites, ", ")))
		}
		t.Errorf("%s is pinned to %d different versions, so what a deployment runs depends on which "+
			"compose file started it:\n  %s\nThese files are the same product on different topologies; "+
			"a version that differs between them is a difference nothing tests.",
			repo, len(versions), strings.Join(detail, "\n  "))
	}
}

// Every image pinned by digest must still exist on its registry, and only the registry can say so.
//
// V-1382 (21 Nov 2026): hwdsl2/whisper-server was pinned to a manifest digest that upstream had since
// pruned. Every offline guard here passed (the line was pinned, both stacks agreed), while `make
// stt_up` failed at the pull on every host without a cached copy, the demo's included. An upstream
// that publishes only `latest` replaces old manifests, so a digest that was immutable can still vanish.
//
// Offline it skips: unit runs have no network, and a registry outage must not fail a commit.
// scripts/check-image-pins.sh runs it with IMAGE_PINS_ONLINE=1, and scripts/release-check.sh runs that.
func TestEveryDigestPinStillResolves(t *testing.T) {
	if os.Getenv("IMAGE_PINS_ONLINE") != "1" {
		t.Skip("asks the registries: run scripts/check-image-pins.sh")
	}

	// reference -> where it is written, so each distinct digest is asked about once.
	where := digestPinRefs(imageSites(t))
	refs := slices.Sorted(maps.Keys(where))

	for _, ref := range refs {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, "docker", "manifest", "inspect", ref)
		cmd.Stdout, cmd.Stderr = io.Discard, &stderr
		err := cmd.Run()
		cancel()
		if err != nil {
			t.Errorf("%s does not resolve (%v: %s), so every host without a cached copy fails at the "+
				"pull. Written at %s. Re-pin it to the digest a published tag carries today, in every "+
				"file at once, and say in the comment which tag and when.",
				ref, err, strings.TrimSpace(stderr.String()), strings.Join(where[ref], ", "))
			continue
		}
		t.Logf("resolves: %s (%s)", ref, strings.Join(where[ref], ", "))
	}
	t.Logf("%d digest pins asked about", len(refs))
}

// digestPinRefs maps every reference pinned by digest to where it is written. It is what
// TestEveryDigestPinStillResolves asks the registries about, so it must hand back a reference docker
// can resolve (repository@sha256:...), whichever way the compose line writes it.
func digestPinRefs(sites []imageSite) map[string][]string {
	where := map[string][]string{}
	for _, s := range sites {
		if v, ok := s.version(); ok && strings.HasPrefix(v, "sha256:") {
			ref := s.repository() + "@" + v
			where[ref] = append(where[ref], fmt.Sprintf("%s:%d", s.file, s.line))
		}
	}
	return where
}

// floatingOnlyImages is the ONE list of images pinned by digest alone, each with the floating tag its
// publisher keeps. scripts/pull-pinned.sh reads it: when the pinned manifest is gone, it pulls
// <repository>:<tag> instead and says so in one line.
//
// V-1382 (21 Nov 2026) and V-1637 (30 Nov 2026): hwdsl2/whisper-server publishes only latest,
// latest-amd64, latest-arm64 and cuda, re-pushes them often and prunes the manifests it replaces. Its
// pin was re-made on 21 Nov and was gone again by 30 Nov, and each time `make stt_up` failed at the pull
// on every host without a cached copy. Re-pinning sooner does not change that a pin of such a publisher
// decays within days. cgr.dev/chainguard/minio (latest, latest-dev) and vimagick/tinyproxy (latest)
// are pinned the same way for the same reason, checked 30 Nov.
//
// One "<repository> <floating tag>" per line; # starts a comment.
const floatingOnlyImages = "../scripts/floating-only-images.txt"

var (
	// ${<NAME>_IMAGE:-<repository>@sha256:<digest>}: the pin by default, a variable for the fallback to
	// set, and nothing else in the line.
	overridableDigestPin = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*_IMAGE):-([a-z0-9][a-z0-9./_-]*)@(sha256:[0-9a-f]{64})\}$`)
	plainRepository      = regexp.MustCompile(`^[a-z0-9][a-z0-9./_-]*$`)
	plainTag             = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
)

// readFloatingOnlyImages returns repository -> floating tag, and what is wrong with the file.
func readFloatingOnlyImages() (map[string]string, []string) {
	raw, err := os.ReadFile(floatingOnlyImages)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s cannot be read (%v): there is no list for the fallback to read",
			floatingOnlyImages, err)}
	}
	registry, problems := map[string]string{}, []string(nil)
	for i, line := range strings.Split(string(raw), "\n") {
		if c := strings.Index(line, "#"); c >= 0 {
			line = line[:c]
		}
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
			continue
		case len(f) != 2 || !plainRepository.MatchString(f[0]) || !plainTag.MatchString(f[1]):
			problems = append(problems, fmt.Sprintf("%s:%d is not \"<repository> <floating tag>\": %q",
				floatingOnlyImages, i+1, strings.TrimSpace(line)))
		case registry[f[0]] != "":
			problems = append(problems, fmt.Sprintf("%s:%d lists %s twice", floatingOnlyImages, i+1, f[0]))
		default:
			registry[f[0]] = f[1]
		}
	}
	return registry, problems
}

// An image pinned by digest alone must be able to fall back to its floating tag.
//
// A digest names no version, so the only reason to write one is a publisher with no version to name,
// and that publisher prunes. Each such pin is written ${<NAME>_IMAGE:-<repository>@sha256:<digest>}, so
// the fallback can hand compose another reference without editing the file, and listed in
// floatingOnlyImages, so the fallback knows which tag to use. A pin with a tag (repo:tag@sha256:...)
// names a version and is not this case.
func TestDigestOnlyPinsCanFallBackToTheirFloatingTag(t *testing.T) {
	registry, problems := readFloatingOnlyImages()

	used := map[string]bool{}
	variables := map[string]map[string][]string{} // repository -> variable -> where
	for _, s := range imageSites(t) {
		v, ok := s.version()
		if !ok || !strings.HasPrefix(v, "sha256:") {
			continue
		}
		repo := s.repository()
		if strings.Contains(repo[strings.LastIndex(repo, "/")+1:], ":") {
			continue // repo:tag@sha256:...: the tag is the version
		}
		where := fmt.Sprintf("%s:%d (%s)", s.file, s.line, s.service)
		m := overridableDigestPin.FindStringSubmatch(s.ref)
		if m == nil {
			problems = append(problems, fmt.Sprintf("%s writes %s; write ${<NAME>_IMAGE:-%s@%s} so the "+
				"fallback can replace it when the publisher prunes the manifest", where, s.ref, repo, v))
		} else {
			if variables[repo] == nil {
				variables[repo] = map[string][]string{}
			}
			variables[repo][m[1]] = append(variables[repo][m[1]], where)
		}
		if _, ok := registry[repo]; ok {
			used[repo] = true
		} else {
			problems = append(problems, fmt.Sprintf("%s pins %s by digest alone, and %s does not list it, "+
				"so a pruned manifest fails the install with nothing to fall back to", where, repo,
				floatingOnlyImages))
		}
	}

	for _, repo := range slices.Sorted(maps.Keys(registry)) {
		if !used[repo] {
			problems = append(problems, fmt.Sprintf("%s lists %s, which no compose file pins by digest: "+
				"remove the line", floatingOnlyImages, repo))
		}
	}
	owner := map[string]string{} // variable -> repository
	for _, repo := range slices.Sorted(maps.Keys(variables)) {
		names := slices.Sorted(maps.Keys(variables[repo]))
		if len(names) > 1 {
			problems = append(problems, fmt.Sprintf("%s is overridden by %d variables (%s): one image, one "+
				"variable, or the fallback sets one and compose reads another", repo, len(names),
				strings.Join(names, ", ")))
		}
		for _, n := range names {
			if other, ok := owner[n]; ok {
				problems = append(problems, fmt.Sprintf("%s names both %s and %s", n, other, repo))
			}
			owner[n] = repo
		}
	}

	if len(problems) > 0 {
		t.Errorf("%d problem(s) with images pinned by digest alone:\n  %s", len(problems),
			strings.Join(problems, "\n  "))
	}
}

// The image parser must read the overridable form the way it reads a bare pin: the repository is the
// repository, the version is the digest, and the reference asked about is one docker can resolve.
// Otherwise ${WHISPER_IMAGE:-hwdsl2/whisper-server@sha256:...} reads as a repository called
// "${WHISPER_IMAGE:-hwdsl2/whisper-server", every guard keyed by repository stops matching it, and the
// release check asks the registry about a string with a brace in it.
func TestDigestPinParsingReadsTheOverridableForm(t *testing.T) {
	const d = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := []struct {
		ref, repo, version, asked string
		floating                  bool
	}{
		{ref: "vimagick/tinyproxy@" + d, repo: "vimagick/tinyproxy", version: d, asked: "vimagick/tinyproxy@" + d},
		{ref: "${WHISPER_IMAGE:-hwdsl2/whisper-server@" + d + "}", repo: "hwdsl2/whisper-server", version: d,
			asked: "hwdsl2/whisper-server@" + d},
		{ref: "${MINIO_IMAGE:-cgr.dev/chainguard/minio@" + d + "}", repo: "cgr.dev/chainguard/minio",
			version: d, asked: "cgr.dev/chainguard/minio@" + d},
		{ref: "redis:8.6.7", repo: "redis", version: "8.6.7"},
		{ref: "ollama/ollama:${OLLAMA_IMAGE_TAG:-0.21.2}", repo: "ollama/ollama",
			version: "${OLLAMA_IMAGE_TAG:-0.21.2}"},
		// The overridable form must not become a way to float: a default of :latest, or of no tag at all,
		// is the fault TestNoComposeImageFloats exists for.
		{ref: "${WHISPER_IMAGE:-hwdsl2/whisper-server:latest}", repo: "hwdsl2/whisper-server",
			version: "latest", floating: true},
	}
	for _, c := range cases {
		s := imageSite{file: "case.yml", line: 1, service: "case", ref: c.ref}
		if got := s.repository(); got != c.repo {
			t.Errorf("%s: repository %q, want %q", c.ref, got, c.repo)
		}
		if got, _ := s.version(); got != c.version {
			t.Errorf("%s: version %q, want %q", c.ref, got, c.version)
		}
		if got, _ := isFloating(s); got != c.floating {
			t.Errorf("%s: floating %v, want %v", c.ref, got, c.floating)
		}
		asked := slices.Sorted(maps.Keys(digestPinRefs([]imageSite{s})))
		want := []string{}
		if c.asked != "" {
			want = []string{c.asked}
		}
		if !slices.Equal(asked, want) {
			t.Errorf("%s: the release check asks the registry about %q, want %q", c.ref, asked, want)
		}
	}
}

// pairedImages must carry the same version as each other, because the software says so.
//
// distribute-compose.yml has carried this instruction as a comment on the image line for as long as the
// file has existed — "Make sure the version of opensearch-dashboards matches the version of opensearch
// installed on other nodes" — and nothing enforced it. Dashboards refuses to run against a node of a
// different version, so the pair skewing is not a degradation, it is search administration gone.
//
// It became reachable rather than theoretical when OPENSEARCH_VERSION started applying to both: one knob
// moving two images is only safe while both images read the knob.
var pairedImages = [][2]string{
	{"opensearchproject/opensearch", "opensearchproject/opensearch-dashboards"},
}

func TestPairedImagesShareAVersion(t *testing.T) {
	versions := map[string]map[string][]string{}
	for _, s := range imageSites(t) {
		v, ok := s.version()
		if !ok {
			continue
		}
		repo := s.repository()
		if versions[repo] == nil {
			versions[repo] = map[string][]string{}
		}
		versions[repo][v] = append(versions[repo][v], fmt.Sprintf("%s:%d", s.file, s.line))
	}

	for _, pair := range pairedImages {
		left, right := versions[pair[0]], versions[pair[1]]
		if len(left) == 0 || len(right) == 0 {
			// One half is not deployed anywhere; nothing to pair.
			continue
		}
		for lv, lsites := range left {
			for rv, rsites := range right {
				if lv == rv {
					continue
				}
				sort.Strings(lsites)
				sort.Strings(rsites)
				t.Errorf("%s and %s must carry the same version and do not:\n  %s -> %s\n  %s -> %s\n"+
					"Dashboards refuses to run against a node of a different version, so this is not a "+
					"mismatch to tidy up later.",
					pair[0], pair[1], pair[0], lv+" @ "+strings.Join(lsites, ", "),
					pair[1], rv+" @ "+strings.Join(rsites, ", "))
			}
		}
	}
}

// Traefik must be able to read the Docker daemon it routes for.
//
// WHAT WENT WRONG. distribute-compose.yml pinned traefik:v3.0, which resolves to 3.0.4, and that
// release's Docker provider asks the daemon for API 1.24. Docker Engine 29 raised the daemon's minimum
// to 1.40, and Docker 29 is what get.docker.com installs (the licence installer and the Cloud
// provisioner both run it) and what Ubuntu 24.04 now packages. Traefik then logs "client version 1.24
// is too old" in a loop and builds no routers, so every hostname on the server answers 404: the API,
// files, calls, live updates and the web app at once. Setting DOCKER_API_VERSION on the container does
// not help. Nothing above caught it, because v3.0 is a tag rather than `latest`.
//
// THE FLOOR IS v3.6.7. v3.6.1 is the first release that negotiates the API version with the daemon.
// v3.6.4 to v3.6.6 then rejected request paths holding encoded characters (%2F, %25 and others) by
// default, and file names carry them; v3.6.7 allows them again.
//
// AN EXACT PATCH, NOT A MINOR. `v3.0` moved from 3.0.0 to 3.0.4 under the installs that pulled it, so
// it named whichever build a server happened to fetch. A version here names one build.
var (
	traefikMinimum    = [3]int{3, 6, 7}
	traefikExactPatch = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
)

func TestTraefikCanReadTheDockerDaemon(t *testing.T) {
	floor := fmt.Sprintf("v%d.%d.%d", traefikMinimum[0], traefikMinimum[1], traefikMinimum[2])
	found := 0
	for _, s := range imageSites(t) {
		repo := s.repository()
		if repo != "traefik" && !strings.HasSuffix(repo, "/traefik") {
			continue
		}
		found++
		v, _ := s.version()
		if m := varWithDefault.FindStringSubmatch(v); m != nil {
			v = m[1] // the default is what runs when nobody sets the variable
		}
		m := traefikExactPatch.FindStringSubmatch(v)
		if m == nil {
			t.Errorf("%s:%d (%s) names %s. Pin Traefik to an exact release at or above %s, such as "+
				"traefik:v3.7.14: a minor tag like v3.0 moves between builds, and a digest or a variable with no "+
				"default names no version this can check", s.file, s.line, s.service, s.ref, floor)
			continue
		}
		var got [3]int
		for i := range got {
			got[i] = atoi(t, []byte(m[i+1]))
		}
		if slices.Compare(got[:], traefikMinimum[:]) < 0 {
			t.Errorf("%s:%d (%s) names %s, below %s. Docker Engine 29 refuses the API version Traefik "+
				"before v3.6.1 asks for, so on a server with current Docker it builds no routers and every "+
				"hostname answers 404; v3.6.4 to v3.6.6 also reject encoded characters in paths",
				s.file, s.line, s.service, s.ref, floor)
		}
	}
	if found == 0 {
		t.Fatal("no compose file names a traefik image, so this guard checks nothing. If the proxy moved " +
			"elsewhere, move the floor with it")
	}
}

// agentRequirement is one pinned line of livekit-agent/requirements.txt: a
// package name, optional extras, then == and one exact version.
var agentRequirement = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(\[[A-Za-z0-9._,-]+\])?==[A-Za-z0-9][A-Za-z0-9.+!_-]*$`)

// TestTheAgentRequirementsArePinned keeps every line of the call agent's
// requirements.txt at an exact version. With the livekit packages unpinned,
// pip on a fresh image backtracks through their releases for 40 minutes and
// more (the v2.81.1 VM proof), so `make stt_up`, and an install that turns
// local AI on, never finishes. Offline: it reads the file and nothing else.
func TestTheAgentRequirementsArePinned(t *testing.T) {
	const path = "../livekit-agent/requirements.txt"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	checked := 0
	for i, line := range strings.Split(string(raw), "\n") {
		req := strings.TrimSpace(line)
		if hash := strings.Index(req, "#"); hash >= 0 {
			req = strings.TrimSpace(req[:hash])
		}
		if req == "" {
			continue
		}
		checked++
		if !agentRequirement.MatchString(req) {
			t.Errorf("%s:%d: %q is not name==version. Pin it to one exact version: an unpinned line lets pip "+
				"backtrack for 40+ minutes on a fresh agent build, and `make stt_up` never finishes", path, i+1, req)
		}
	}
	if checked == 0 {
		t.Fatalf("%s has no requirement lines, so this guard checks nothing", path)
	}
}
