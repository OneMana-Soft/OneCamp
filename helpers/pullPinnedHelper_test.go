package helpers

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scripts/pull-pinned.sh pulls an image pinned by digest alone and, when the publisher has pruned
// that manifest, the floating tag floatingOnlyImages lists for it instead. Nothing else falls back.
//
// V-1382 (21 Nov 2026) and V-1637 (30 Nov 2026): the bundled Whisper image's publisher keeps only
// floating tags and prunes the manifests it replaces, so `make stt_up` failed at the pull on every host
// without a cached copy, twice in ten days. Re-pinning is a release away; the install is not.
//
// The interface these tests hold it to:
//
//	scripts/pull-pinned.sh <compose file> <VARIABLE> <command> [args...]
//
// It reads the pin from the compose file's ${<VARIABLE>:-<repository>@sha256:...} line, makes sure that
// image is present, and runs the command with <VARIABLE> exported:
//   - <VARIABLE> already set, non-empty, in the environment or the env file compose reads: the
//     operator's choice, so nothing is pulled and the command runs as it is;
//   - the pin is present or pulls: silent, and the command gets the pin (or <VARIABLE> left unset,
//     which compose reads as the same pin);
//   - the pull says the digest is gone, in either of Docker's forms: the classic image store's
//     "manifest for <pin> not found: manifest unknown", or the containerd image store's (Docker 29's
//     default) "failed to resolve reference "docker.io/<pin>": docker.io/<pin>: not found". ONE plain
//     line naming the pinned digest and the tag it used, <repository>:<floating tag> is pulled, and the
//     command gets <VARIABLE>=<repository>:<floating tag>;
//   - any other failure (no network, a TLS timeout, a refused connection, a "not found" that does not
//     name the digest): it fails with exit 1 as an install fails today, with docker's reason, and
//     neither falls back nor runs the command. A network fault is
//     not a pruned image, and pulling a different image because the registry was unreachable would
//     change what runs for a reason nobody chose.
const pullPinnedScript = "../scripts/pull-pinned.sh"

const (
	stubPinDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	stubRepo      = "hwdsl2/whisper-server"
	stubVariable  = "WHISPER_IMAGE"
)

// stubDocker stands in for docker. It records every call with the value of $VARNAME the caller
// exported, answers `image inspect`/`inspect`/`images -q` from $CACHED, answers a pull of $PIN as
// $MODE says, and pulls $FLOAT. Its successful pulls print docker's progress lines, which the helper
// has to keep to itself.
const stubDocker = `#!/bin/bash
printf 'CALL [%s] %s=%s\n' "$*" "$VARNAME" "${!VARNAME-<unset>}" >> "$WORLD/calls"
args=("$@")
[ "$1" = image ] && args=("${@:2}")
case "${args[0]}" in
  inspect)
    for a in "${args[@]:1}"; do [ "$a" = "$CACHED" ] && { echo '[{"Id":"sha256:cached"}]'; exit 0; }; done
    echo "Error response from daemon: No such image: ${args[-1]}" >&2; exit 1 ;;
  images)
    for a in "${args[@]:1}"; do [ "$a" = "$CACHED" ] && { echo "0123456789ab"; exit 0; }; done
    exit 0 ;;
  pull)
    ref="${args[-1]}"
    if [ "$ref" = "$PIN" ]; then
      case "$MODE" in
        ok) echo "${PIN%@*}: Pulling from ${PIN%@*}"; echo "Digest: ${PIN#*@}"
            echo "Status: Downloaded newer image for $PIN"; echo "docker.io/$PIN"; exit 0 ;;
        pruned) echo "Error response from daemon: manifest for $PIN not found: manifest unknown: manifest unknown" >&2; exit 1 ;;
        pruned-containerd) echo "Error response from daemon: failed to resolve reference \"docker.io/$PIN\": docker.io/$PIN: not found" >&2; exit 1 ;;
        bare-not-found) echo 'Error response from daemon: Get "https://registry-1.docker.io/v2/": 404 page not found' >&2; exit 1 ;;
        refused) echo 'Error response from daemon: Get "https://registry-1.docker.io/v2/": dial tcp 127.0.0.1:443: connect: connection refused' >&2; exit 1 ;;
        tls) echo 'Error response from daemon: Get "https://registry-1.docker.io/v2/": net/http: TLS handshake timeout' >&2; exit 1 ;;
      esac
    fi
    if [ "$ref" = "$FLOAT" ]; then
      echo "${FLOAT##*:}: Pulling from ${FLOAT%:*}"; echo "Status: Downloaded newer image for $FLOAT"
      echo "docker.io/$FLOAT"; exit 0
    fi
    echo "Error response from daemon: pull access denied for $ref" >&2; exit 1 ;;
  compose) exit 0 ;;
esac
echo "stub docker: unexpected: $*" >&2; exit 2
`

type pullRun struct {
	err    error
	output string   // the helper's stdout and stderr together; the wrapped command prints nothing
	calls  []string // every docker call, "CALL [args] VAR=value"
}

// pullWorld makes the test's own directory under the tree's testdata (never /tmp), with the stub
// first on PATH, and returns it.
func pullWorld(t *testing.T) string {
	t.Helper()
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("testdata", ".pull-pinned-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(abs, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(abs, "bin", "docker"), []byte(stubDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	return abs
}

// runPullPinned runs the helper against compose, with the pin's pull answering as mode. extra is
// added to its environment (an operator's own WHISPER_IMAGE, say).
func runPullPinned(t *testing.T, world, compose, pin, float, mode, cached string, extra ...string) pullRun {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	script, err := filepath.Abs(pullPinnedScript)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, script, compose, stubVariable,
		"docker", "compose", "-f", compose, "--profile", "transcription", "up", "-d", "whisper")
	cmd.Dir = world
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, stubVariable+"=") && !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env,
		"PATH="+filepath.Join(world, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"WORLD="+world, "VARNAME="+stubVariable, "PIN="+pin, "FLOAT="+float, "MODE="+mode, "CACHED="+cached)
	cmd.Env = append(cmd.Env, extra...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	run := pullRun{err: cmd.Run(), output: out.String()}
	raw, _ := os.ReadFile(filepath.Join(world, "calls"))
	for _, l := range strings.Split(string(raw), "\n") {
		if l != "" {
			run.calls = append(run.calls, l)
		}
	}
	os.Remove(filepath.Join(world, "calls"))
	return run
}

// composeCalls returns the wrapped command's calls (the stub records docker compose as one).
func (r pullRun) composeCalls() []string {
	var out []string
	for _, c := range r.calls {
		if strings.HasPrefix(c, "CALL [compose ") {
			out = append(out, c)
		}
	}
	return out
}

// pulled says whether the helper ran `docker pull ... <ref>` (or `docker image pull ... <ref>`).
func (r pullRun) pulled(ref string) bool {
	for _, c := range r.calls {
		args, _, ok := strings.Cut(strings.TrimPrefix(c, "CALL ["), "] ")
		f := strings.Fields(args)
		if !ok || len(f) < 2 || f[len(f)-1] != ref {
			continue
		}
		if f[0] == "pull" || (f[0] == "image" && f[1] == "pull") {
			return true
		}
	}
	return false
}

func (r pullRun) String() string {
	return fmt.Sprintf("err=%v\noutput:\n%s\ndocker calls:\n  %s", r.err, r.output, strings.Join(r.calls, "\n  "))
}

// floatingRefFor reads the floating tag the registry lists for repo, as the helper must.
func floatingRefFor(t *testing.T, repo string) string {
	t.Helper()
	registry, problems := readFloatingOnlyImages()
	if len(problems) > 0 {
		t.Fatalf("the fallback has no list to read:\n  %s", strings.Join(problems, "\n  "))
	}
	tag, ok := registry[repo]
	if !ok {
		t.Fatalf("%s does not list %s, so the helper has no tag to fall back to", floatingOnlyImages, repo)
	}
	return repo + ":" + tag
}

func writeStubCompose(t *testing.T, world, pin string) string {
	t.Helper()
	path := filepath.Join(world, "compose.yml")
	body := "services:\n  whisper:\n    image: ${" + stubVariable + ":-" + pin + "}\n    profiles: [\"transcription\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// assertFellBack holds a pruned pin's run to the contract: one plain line naming both references,
// the floating tag pulled, and the command run with the variable set to it.
func assertFellBack(t *testing.T, r pullRun, pin, float string) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("a pruned pin must not fail the install while %s is published:\n%s", float, r)
	}
	lines := strings.Split(strings.TrimRight(r.output, "\n"), "\n")
	if len(lines) != 1 || strings.TrimSpace(lines[0]) == "" {
		t.Errorf("want exactly one line saying what happened, got %d:\n%s", len(lines), r)
	} else {
		l := lines[0]
		if !strings.Contains(l, pin[strings.Index(pin, "@")+1:]) || !strings.Contains(l, float) {
			t.Errorf("the line must name the pinned digest (%s) AND the tag used (%s): %q", pin, float, l)
		}
		if strings.ContainsAny(l, "\x1b\r") {
			t.Errorf("the line must be plain text: %q", l)
		}
	}
	if !r.pulled(float) {
		t.Errorf("%s was not pulled:\n%s", float, r)
	}
	calls := r.composeCalls()
	want := stubVariable + "=" + float
	if len(calls) != 1 || !strings.HasSuffix(calls[0], " "+want) {
		t.Errorf("the command must run once with %s exported:\n%s", want, r)
	}
}

func TestPullPinnedFallsBackOnlyWhenThePinIsPruned(t *testing.T) {
	if _, err := os.Stat(pullPinnedScript); err != nil {
		t.Fatalf("%s is missing (%v): nothing stands between a pruned digest and a failed install. "+
			"Write it to the interface at the top of this file", pullPinnedScript, err)
	}
	pin := stubRepo + "@" + stubPinDigest
	float := floatingRefFor(t, stubRepo)

	// Docker says a pruned digest two ways: the classic image store's "manifest unknown", and the
	// containerd image store's "<ref>: not found" (the default on a fresh Docker 29 install), which
	// has no "manifest unknown" in it. Each must fall back.
	for _, c := range []struct{ mode, store string }{
		{"pruned", "classic image store"},
		{"pruned-containerd", "containerd image store"},
	} {
		t.Run("pruned pin falls back to the floating tag ("+c.store+")", func(t *testing.T) {
			world := pullWorld(t)
			r := runPullPinned(t, world, writeStubCompose(t, world, pin), pin, float, c.mode, "")
			assertFellBack(t, r, pin, float)
		})
	}

	t.Run("published pin is used, silently", func(t *testing.T) {
		world := pullWorld(t)
		r := runPullPinned(t, world, writeStubCompose(t, world, pin), pin, float, "ok", "")
		if r.err != nil || strings.TrimSpace(r.output) != "" {
			t.Fatalf("a pin that pulls must pass silently:\n%s", r)
		}
		if r.pulled(float) {
			t.Errorf("%s was pulled although the pin is published:\n%s", float, r)
		}
		calls := r.composeCalls()
		if len(calls) != 1 || !(strings.HasSuffix(calls[0], " "+stubVariable+"="+pin) ||
			strings.HasSuffix(calls[0], " "+stubVariable+"=<unset>")) {
			t.Errorf("the command must run once with the pin:\n%s", r)
		}
	})

	t.Run("a cached pin needs no registry", func(t *testing.T) {
		// Today an offline host with the image cached starts it: compose pulls only what is missing.
		// The helper must not turn that into a failure by insisting on a pull.
		world := pullWorld(t)
		r := runPullPinned(t, world, writeStubCompose(t, world, pin), pin, float, "refused", pin)
		if r.err != nil || strings.TrimSpace(r.output) != "" {
			t.Fatalf("a cached pin must start without the registry, silently:\n%s", r)
		}
		if r.pulled(float) {
			t.Errorf("%s was pulled although the pin is cached:\n%s", float, r)
		}
		calls := r.composeCalls()
		if len(calls) != 1 || !(strings.HasSuffix(calls[0], " "+stubVariable+"="+pin) ||
			strings.HasSuffix(calls[0], " "+stubVariable+"=<unset>")) {
			t.Errorf("the command must run once with the cached pin:\n%s", r)
		}
	})

	// An operator who names the image (in the environment, or in the env file compose reads) has
	// chosen it: the helper neither pulls the pin nor falls back, and compose runs their choice.
	const chosen = "registry.example.org/ops/whisper-server:7"
	for _, c := range []struct {
		name, env, dotenv, want string
	}{
		{name: "in the environment", env: stubVariable + "=" + chosen, want: chosen},
		{name: "in .env", dotenv: "# ours\nexport " + stubVariable + "=\"" + chosen + "\"  # pinned by us\n", want: "<unset>"},
	} {
		t.Run("an operator's image "+c.name+" is used as it is", func(t *testing.T) {
			world := pullWorld(t)
			compose := writeStubCompose(t, world, pin)
			if c.dotenv != "" {
				if err := os.WriteFile(filepath.Join(world, ".env"), []byte(c.dotenv), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var extra []string
			if c.env != "" {
				extra = append(extra, c.env)
			}
			r := runPullPinned(t, world, compose, pin, float, "pruned", "", extra...)
			if r.err != nil || strings.TrimSpace(r.output) != "" {
				t.Fatalf("the operator's image must start, silently:\n%s", r)
			}
			if r.pulled(pin) || r.pulled(float) {
				t.Errorf("the helper pulled although the operator chose the image:\n%s", r)
			}
			if calls := r.composeCalls(); len(calls) != 1 || !strings.HasSuffix(calls[0], " "+stubVariable+"="+c.want) {
				t.Errorf("the command must run once with %s=%s:\n%s", stubVariable, c.want, r)
			}
		})
	}

	t.Run("an empty value in .env is no choice: compose runs the pin, so it still falls back", func(t *testing.T) {
		world := pullWorld(t)
		compose := writeStubCompose(t, world, pin)
		if err := os.WriteFile(filepath.Join(world, ".env"), []byte(stubVariable+"=\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		assertFellBack(t, runPullPinned(t, world, compose, pin, float, "pruned", ""), pin, float)
	})

	t.Run("a compose file without the variable's line runs the command as it is", func(t *testing.T) {
		// An operator's own compose.yml, or one copied before the ${NAME:-...} form: nothing to fall
		// back from, and refusing to run would stop an update the helper cannot help.
		world := pullWorld(t)
		compose := filepath.Join(world, "compose.yml")
		if err := os.WriteFile(compose, []byte("services:\n  whisper:\n    image: "+pin+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r := runPullPinned(t, world, compose, pin, float, "pruned", "")
		if r.err != nil || strings.TrimSpace(r.output) != "" || r.pulled(pin) || r.pulled(float) {
			t.Fatalf("the command must run untouched, silently:\n%s", r)
		}
		if calls := r.composeCalls(); len(calls) != 1 {
			t.Errorf("the command must run once:\n%s", r)
		}
	})

	// "not found" alone is not a pruned pin: a registry answering 404 for its own API root has
	// said nothing about the digest, so only a "not found" that names the digest may fall back.
	for _, c := range []struct{ mode, reason string }{
		{"refused", "connection refused"},
		{"tls", "TLS handshake timeout"},
		{"bare-not-found", "404 page not found"},
	} {
		t.Run(c.reason+" fails as today, with no fallback", func(t *testing.T) {
			world := pullWorld(t)
			r := runPullPinned(t, world, writeStubCompose(t, world, pin), pin, float, c.mode, "")
			var exit *exec.ExitError
			if !errors.As(r.err, &exit) || exit.ExitCode() != 1 {
				t.Errorf("%s must fail the pull with exit 1, got %v:\n%s", c.reason, r.err, r)
			}
			if !strings.Contains(r.output, c.reason) {
				t.Errorf("the failure must carry docker's reason (%q):\n%s", c.reason, r)
			}
			if r.pulled(float) {
				t.Errorf("%s fell back to %s: only a pull that says the digest is gone may:\n%s", c.reason, float, r)
			}
			if calls := r.composeCalls(); len(calls) != 0 {
				t.Errorf("the command ran after a failed pull:\n%s", r)
			}
		})
	}

	// The compose files stt_up starts: the dev Makefile's final-compose.yml and the customer's
	// distribute-compose.yml (sample-compose.yml in the zip). The helper must read their real line.
	for _, file := range []string{"final-compose.yml", "distribute-compose.yml"} {
		t.Run("pruned pin in "+file, func(t *testing.T) {
			var pinned string
			for _, s := range imageSites(t) {
				if s.file == file && s.repository() == stubRepo {
					if v, ok := s.version(); ok && strings.HasPrefix(v, "sha256:") {
						pinned = stubRepo + "@" + v
					}
				}
			}
			if pinned == "" {
				t.Fatalf("%s has no %s pinned by digest", file, stubRepo)
			}
			world := pullWorld(t)
			compose, err := filepath.Abs(filepath.Join("..", file))
			if err != nil {
				t.Fatal(err)
			}
			assertFellBack(t, runPullPinned(t, world, compose, pinned, float, "pruned", ""), pinned, float)
		})
	}
}
