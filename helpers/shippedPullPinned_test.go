package helpers

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The pruned-pin fallback, as the customer gets it.
//
// scripts/pull-pinned.sh and scripts/floating-only-images.txt are this repository's; the release
// archive is an allowlist (releaseArchive) and scripts/ is not on it. So the Makefile a customer runs
// (Makefile-distribute, shipped as Makefile) carries the same steps itself: PULL_PINNED_SH, and the
// list it reads, FLOATING_ONLY_IMAGES. These tests hold that copy to the same behaviour, run from a
// copy of the archive's layout, so a fallback that only works inside this repository fails here.

// shippedFloatingOnlyImages is the FLOATING_ONLY_IMAGES block in Makefile-distribute.
var shippedFloatingOnlyImages = regexp.MustCompile(`(?ms)^define FLOATING_ONLY_IMAGES\n(.*?)^endef\s*$`)

// The shipped Makefile's list of floating tags must be scripts/floating-only-images.txt's: the same
// repositories, the same tags. A repository on one list only falls back in one of the two installs.
func TestShippedFallbackListsTheSameFloatingTags(t *testing.T) {
	registry, problems := readFloatingOnlyImages()
	if len(problems) > 0 {
		t.Fatalf("%s:\n  %s", floatingOnlyImages, strings.Join(problems, "\n  "))
	}
	raw, err := os.ReadFile("../Makefile-distribute")
	if err != nil {
		t.Fatal(err)
	}
	m := shippedFloatingOnlyImages.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("Makefile-distribute has no `define FLOATING_ONLY_IMAGES` ... `endef` block, so a customer's "+
			"install has no floating tag to fall back to when a publisher prunes a pin (%s lists %d)",
			floatingOnlyImages, len(registry))
	}
	shipped := map[string]string{}
	for _, line := range strings.Split(string(m[1]), "\n") {
		if c := strings.Index(line, "#"); c >= 0 {
			line = line[:c]
		}
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case len(f) != 2 || !plainRepository.MatchString(f[0]) || !plainTag.MatchString(f[1]):
			problems = append(problems, fmt.Sprintf("FLOATING_ONLY_IMAGES: %q is not \"<repository> <floating tag>\"",
				strings.TrimSpace(line)))
		case shipped[f[0]] != "":
			problems = append(problems, fmt.Sprintf("FLOATING_ONLY_IMAGES lists %s twice", f[0]))
		default:
			shipped[f[0]] = f[1]
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(registry)) {
		if got, ok := shipped[repo]; !ok {
			problems = append(problems, fmt.Sprintf("%s lists %s %s; Makefile-distribute does not",
				floatingOnlyImages, repo, registry[repo]))
		} else if got != registry[repo] {
			problems = append(problems, fmt.Sprintf("%s falls back to %s in %s but to %s in Makefile-distribute",
				repo, registry[repo], floatingOnlyImages, got))
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(shipped)) {
		if _, ok := registry[repo]; !ok {
			problems = append(problems, fmt.Sprintf("Makefile-distribute lists %s %s; %s does not",
				repo, shipped[repo], floatingOnlyImages))
		}
	}
	if len(problems) > 0 {
		t.Errorf("the two lists of floating tags differ:\n  %s", strings.Join(problems, "\n  "))
	}
}

// shippedLayout copies the archive's files (not its directories, which stt_up does not read) into
// dir under their shipped names, with a .env an install would have written.
func shippedLayout(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for src, dst := range releaseArchive {
		info, err := os.Stat(filepath.Join("..", src))
		if err != nil {
			t.Fatal(err)
		}
		if info.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("..", src))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, dst), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := "SERVER_IP=203.0.113.7\nTURN_DOMAIN=turn.example.org\nBACKEND_DOMAIN=api.example.org\nSTT_LOCAL=0\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runShippedSttUp runs `make stt_up` in a copy of the archive's layout, with the stub docker first on
// PATH and the pin's pull answering as mode.
func runShippedSttUp(t *testing.T, world, pin, float, mode string) pullRun {
	t.Helper()
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Skip("no make")
	}
	zip := filepath.Join(world, "zip")
	shippedLayout(t, zip)
	if _, err := os.Stat(filepath.Join(zip, "scripts")); err == nil {
		t.Fatal("the layout has a scripts/ directory, which the archive does not ship")
	}
	cmd := exec.Command(makeBin, "stt_up")
	cmd.Dir = zip
	env := []string{}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "PATH", "TMPDIR", "MAKEFLAGS", "MFLAGS", "MAKELEVEL", "STT_LOCAL", stubVariable:
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env,
		"PATH="+filepath.Join(world, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TMPDIR="+world,
		"WORLD="+world, "VARNAME="+stubVariable, "PIN="+pin, "FLOAT="+float, "MODE="+mode, "CACHED=")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	run := pullRun{err: cmd.Run(), output: out.String()}
	raw, _ := os.ReadFile(filepath.Join(world, "calls"))
	for _, l := range strings.Split(string(raw), "\n") {
		if l != "" {
			run.calls = append(run.calls, l)
		}
	}
	return run
}

// whisperUps are the compose calls that start whisper.
func (r pullRun) whisperUps() []string {
	var out []string
	for _, c := range r.composeCalls() {
		if strings.Contains(c, " up ") && strings.Contains(c, " whisper") {
			out = append(out, c)
		}
	}
	return out
}

func TestShippedSttUpFallsBackOnlyWhenThePinIsPruned(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	var pin string
	for _, s := range imageSites(t) {
		if s.file == "distribute-compose.yml" && s.repository() == stubRepo {
			if v, ok := s.version(); ok && strings.HasPrefix(v, "sha256:") {
				pin = stubRepo + "@" + v
			}
		}
	}
	if pin == "" {
		t.Fatalf("distribute-compose.yml has no %s pinned by digest", stubRepo)
	}
	digest := pin[strings.Index(pin, "@")+1:]
	float := floatingRefFor(t, stubRepo)

	// Both of Docker's answers for a pruned digest: the classic image store's "manifest unknown",
	// and the containerd image store's "<ref>: not found" (Docker 29's default), which has no
	// "manifest unknown" in it.
	for _, c := range []struct{ mode, store string }{
		{"pruned", "classic image store"},
		{"pruned-containerd", "containerd image store"},
	} {
		t.Run("pruned pin: one line, the floating tag ("+c.store+")", func(t *testing.T) {
			r := runShippedSttUp(t, pullWorld(t), pin, float, c.mode)
			if r.err != nil {
				t.Fatalf("a pruned pin must not fail the customer's stt_up while %s is published:\n%s", float, r)
			}
			var said []string
			for _, l := range strings.Split(r.output, "\n") {
				if strings.Contains(l, digest) {
					said = append(said, l)
				}
			}
			if len(said) != 1 {
				t.Errorf("want exactly one line naming the pinned digest, got %d:\n%s", len(said), r)
			} else if !strings.Contains(said[0], float) || strings.ContainsAny(said[0], "\x1b\r") {
				t.Errorf("the line must name the tag used (%s), in plain text: %q", float, said[0])
			}
			if !r.pulled(float) {
				t.Errorf("%s was not pulled:\n%s", float, r)
			}
			ups := r.whisperUps()
			if len(ups) != 1 || !strings.HasSuffix(ups[0], " "+stubVariable+"="+float) {
				t.Errorf("whisper must start once with %s=%s:\n%s", stubVariable, float, r)
			}
		})
	}

	// A "not found" that does not name the digest (a registry answering 404 for its API root) is
	// not a pruned pin, any more than a refused connection is.
	for _, c := range []struct{ mode, reason string }{
		{"refused", "connection refused"},
		{"bare-not-found", "404 page not found"},
	} {
		t.Run(c.reason+": stt_up fails, with no fallback", func(t *testing.T) {
			r := runShippedSttUp(t, pullWorld(t), pin, float, c.mode)
			if r.err == nil {
				t.Errorf("%s must fail stt_up:\n%s", c.reason, r)
			}
			if !strings.Contains(r.output, c.reason) {
				t.Errorf("the failure must carry docker's reason (%q):\n%s", c.reason, r)
			}
			if r.pulled(float) {
				t.Errorf("%s fell back to %s: only a pull that says the digest is gone may:\n%s", c.reason, float, r)
			}
			if ups := r.whisperUps(); len(ups) != 0 {
				t.Errorf("whisper was started after a failed pull:\n%s", r)
			}
		})
	}
}
