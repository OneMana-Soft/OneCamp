package helpers

// A .env line is edited where it lives: one writer keeps the file, its mode,
// its symlink and its last line (V-1558, V-1559; bug audit C19, 25 Nov 2026).
//
// Every target of the customer Makefile that set a .env line did it with its
// own copy of a temp file from mktemp, sed or awk into it, and mv over .env, or
// appended with printf. mv replaces the directory entry, so a .env kept as a
// symlink (into a secrets directory or a mounted volume) became a plain file
// and the real one went stale, to come back with old secrets at the next
// restore; mktemp's file is 0600, so a 0640 .env lost its group read; an
// append onto a last line with no final newline joined it (LAST=a and BAR=b
// became LAST=aBAR=b: LAST wrong, BAR unset, no error); and sed took the value
// into its s|..|..| command, so a value holding |, & or \ broke the edit. Every
// self-hosted install runs these targets.
//
// ENV_WRITER in Makefile-distribute is the one writer now: it edits the file a
// symlink points at, keeps its mode, owner and group (never what others may
// do: .env holds the install's secrets), ends the last line, takes the value
// as it is, and changes nothing when a step fails. set_env and
// set_env_sh go through it, and TestEnvIsWrittenOnlyByTheWriter keeps every
// other shipped line from writing .env its own way.

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const (
	envNew = "new-value-5e1b"
	envOld = "old-value-0d3f"
	// envHash is what the htpasswd stand-in answers: a made-up bcrypt shape.
	envHash = `$2y$10$abcdefghijklmnopqrstuu.ABCDEFGHIJKLMNOPQRSTUVWXYZ01234`
	// envPlaceholders is a template .env as make secrets finds it, made up.
	envPlaceholders = "DB_PASSWORD=__CHANGE_ME_STRONG_DB_PASSWORD__\n" +
		"DATABASE_URL=postgres://onecamp:__CHANGE_ME_STRONG_DB_PASSWORD__@postgres:5432/onecamp\n" +
		"INTERNAL_SECRET=__PLACEHOLDER__\nMINIO_ACCESS_KEY_ID=__PLACEHOLDER__\nREDIS_PASSWORD=\n" +
		"LIVEKIT_API_KEY_NAME=onecamp\nLIVEKIT_API_PASS=lk-pass-made-up-1\nLIVEKIT_API_KEY=__PLACEHOLDER__\n" +
		"RESEND_API_KEY=__PLACEHOLDER__\nGOOGLE_CLIENT_ID=__PLACEHOLDER__\nGOOGLE_CLIENT_SECRET=__PLACEHOLDER__\nLAST=a"
)

// linkEnv makes dir/.env a relative symlink to dir/secrets/onecamp.env and
// returns the file it points at.
func linkEnv(t *testing.T, dir string) string {
	t.Helper()
	sec := filepath.Join(dir, "secrets")
	if err := os.MkdirAll(sec, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, ".env")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("secrets", "onecamp.env"), filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(sec, "onecamp.env")
}

// envInstall is a scratch install whose .env holds body at mode 0640, as a
// plain file or (linked) as a symlink to secrets/onecamp.env. It returns the
// install and the file that holds the body.
func envInstall(t *testing.T, body string, linked bool) (dir, file string) {
	t.Helper()
	dir = scratchInstall(t)
	file = filepath.Join(dir, ".env")
	if linked {
		file = linkEnv(t, dir)
	}
	if err := os.WriteFile(file, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o640); err != nil { // past the umask
		t.Fatal(err)
	}
	return dir, file
}

// envMake runs make in dir with stand-ins on PATH for what the writing targets
// call outside the file: curl answers the public IP, htpasswd a bcrypt hash.
func envMake(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not installed")
	}
	bin := t.TempDir()
	for name, body := range map[string]string{
		"curl":     "#!/bin/sh\necho 203.0.113.7\n",
		"htpasswd": "#!/bin/sh\ncat > /dev/null\necho 'x:" + envHash + "'\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("make", append([]string{"--no-print-directory"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH")), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// recipe is the make arguments that run lines as a one-off target of the
// customer Makefile.
func recipe(lines string) []string {
	return []string{"--eval", "envw-check:\n\t" + lines, "envw-check"}
}

// envLineWriters are the ways a target sets one .env line: the two canned
// recipes every other target calls, and the targets that set a line of their
// own. Each sets key to value.
var envLineWriters = []struct {
	name       string
	args       []string
	key, value string
}{
	{"set_env", recipe("$(call set_env,FOO," + envNew + ")"), "FOO", envNew},
	{"set_env_sh", recipe("@v=" + envNew + "; $(call set_env_sh,FOO,$$v)"), "FOO", envNew},
	{"update-server-ip", []string{"update-server-ip"}, "SERVER_IP", "203.0.113.7"},
	{"create-traefik-password", []string{"create-traefik-password", "PASSWORD=pw-made-up-71c2"},
		"TRAEFIK_HASHED_PASSWORD", strings.ReplaceAll(envHash, "$", "$$")},
}

// envCases are a .env holding the key (the writer replaces its line) and one
// without it (the writer appends a line), with the file each must leave.
func envCases(key, value string) []struct{ name, body, want string } {
	return []struct{ name, body, want string }{
		{"replace", "A=1\n" + key + "=" + envOld + "\nZ=9\n", "A=1\n" + key + "=" + value + "\nZ=9\n"},
		{"append", "A=1\nZ=9\n", "A=1\nZ=9\n" + key + "=" + value + "\n"},
	}
}

func TestEnvWriterKeepsASymlinkedEnv(t *testing.T) {
	for _, w := range envLineWriters {
		for _, c := range envCases(w.key, w.value) {
			t.Run(w.name+"/"+c.name, func(t *testing.T) {
				dir, file := envInstall(t, c.body, true)
				if out, err := envMake(t, dir, nil, w.args...); err != nil {
					t.Fatalf("make failed: %v\n%s", err, out)
				}
				if fi, err := os.Lstat(filepath.Join(dir, ".env")); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
					t.Errorf(".env is no longer a symlink: the file it pointed at went stale")
				}
				if got, _ := os.ReadFile(file); string(got) != c.want {
					t.Errorf("the file .env points at doesn't hold the new %s line in place of the old", w.key)
				}
				if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
					t.Errorf("the file .env points at is no longer 0640")
				}
			})
		}
	}
}

func TestEnvWriterKeepsTheMode(t *testing.T) {
	for _, w := range envLineWriters {
		for _, c := range envCases(w.key, w.value) {
			t.Run(w.name+"/"+c.name, func(t *testing.T) {
				dir, file := envInstall(t, c.body, false)
				if out, err := envMake(t, dir, nil, w.args...); err != nil {
					t.Fatalf("make failed: %v\n%s", err, out)
				}
				fi, err := os.Stat(file)
				if err != nil {
					t.Fatal(err)
				}
				if fi.Mode().Perm() != 0o640 {
					t.Errorf(".env's mode is %v after the write, want 0640 as it was", fi.Mode().Perm())
				}
				if got, _ := os.ReadFile(file); string(got) != c.want {
					t.Errorf(".env doesn't hold the new %s line in place of the old", w.key)
				}
			})
		}
	}
}

func TestEnvWriterEndsTheLastLineBeforeAppending(t *testing.T) {
	for _, w := range envLineWriters {
		t.Run(w.name, func(t *testing.T) {
			dir, file := envInstall(t, "A=1\nLAST=a", false) // no final newline
			if out, err := envMake(t, dir, nil, w.args...); err != nil {
				t.Fatalf("make failed: %v\n%s", err, out)
			}
			got, _ := os.ReadFile(file)
			if want := "A=1\nLAST=a\n" + w.key + "=" + w.value + "\n"; string(got) != want {
				t.Errorf("after appending %s, .env is\n%q\nwant\n%q", w.key, got, want)
			}
		})
	}
}

// envOddValue holds every character a sed replacement or a shell quote treats
// as its own: the writer has to put it into .env exactly as given.
const envOddValue = `x|y&z\w'q`

func TestEnvWriterWritesTheValueAsGiven(t *testing.T) {
	for _, w := range []struct {
		name string
		args []string
		env  []string
	}{
		{"set_env", recipe("$(call set_env,FOO," + envOddValue + ")"), nil},
		{"set_env_sh", recipe("@$(call set_env_sh,FOO,$$ENVW_TEST_VALUE)"), []string{"ENVW_TEST_VALUE=" + envOddValue}},
	} {
		for _, c := range envCases("FOO", envOddValue) {
			t.Run(w.name+"/"+c.name, func(t *testing.T) {
				dir, file := envInstall(t, c.body, false)
				out, err := envMake(t, dir, w.env, w.args...)
				if err != nil {
					t.Fatalf("make failed: %v\n%s", err, out)
				}
				if got, _ := os.ReadFile(file); string(got) != c.want {
					t.Errorf(".env is\n%q\nwant\n%q", got, c.want)
				}
			})
		}
	}
}

// TestSecretsFillsTheEnvASymlinkPointsAt runs the install's secrets step on a
// symlinked 0640 .env with every kind of placeholder it fills or clears.
func TestSecretsFillsTheEnvASymlinkPointsAt(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	dir, file := envInstall(t, envPlaceholders, true)
	if out, err := envMake(t, dir, nil, "secrets"); err != nil {
		t.Fatalf("make secrets failed: %v\n%s", err, out)
	}
	if fi, err := os.Lstat(filepath.Join(dir, ".env")); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Errorf(".env is no longer a symlink: the file it pointed at still holds the placeholders")
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("the file .env points at is no longer 0640")
	}
	raw, _ := os.ReadFile(file)
	got := string(raw)
	db := envValue(got, "DB_PASSWORD")
	for _, c := range []struct {
		what string
		ok   bool
	}{
		{"no placeholder is left", !strings.Contains(got, "__")},
		{"DB_PASSWORD is 40 generated characters", regexp.MustCompile(`^[A-Za-z0-9]{40}$`).MatchString(db)},
		{"DATABASE_URL has the same password", envValue(got, "DATABASE_URL") == "postgres://onecamp:"+db+"@postgres:5432/onecamp"},
		{"INTERNAL_SECRET is 64 generated characters", regexp.MustCompile(`^[A-Za-z0-9]{64}$`).MatchString(envValue(got, "INTERNAL_SECRET"))},
		{"MINIO_ACCESS_KEY_ID is 20 generated characters", regexp.MustCompile(`^[A-Za-z0-9]{20}$`).MatchString(envValue(got, "MINIO_ACCESS_KEY_ID"))},
		{"REDIS_PASSWORD is 40 generated characters", regexp.MustCompile(`^[A-Za-z0-9]{40}$`).MatchString(envValue(got, "REDIS_PASSWORD"))},
		{"LIVEKIT_API_KEY is the name and the secret", envValue(got, "LIVEKIT_API_KEY") == "onecamp: lk-pass-made-up-1"},
		{"RESEND_API_KEY is cleared", strings.Contains(got, "\nRESEND_API_KEY=\n")},
		{"the Google pair is cleared", strings.Contains(got, "\nGOOGLE_CLIENT_ID=\nGOOGLE_CLIENT_SECRET=\n")},
		{"no GitHub line was added", !strings.Contains(got, "GITHUB_")},
		{"the last line is kept and ended", strings.HasSuffix(got, "\nLAST=a\n")},
	} {
		if !c.ok {
			t.Errorf("after make secrets: want %s", c.what)
		}
	}
}

func TestRotateLivekitKeyKeepsASymlinkedEnv(t *testing.T) {
	services := "postgres redis livekit egress go-service web"
	t.Run("rotated", func(t *testing.T) {
		r := runRotateLivekitKeyAt(t, services, services, true)
		if r.err != nil {
			t.Fatalf("make rotate-livekit-key failed: %v\n%s%s", r.err, r.stdout, r.stderr)
		}
		if fi, err := os.Lstat(filepath.Join(r.dir, ".env")); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			t.Errorf(".env is no longer a symlink: the file it pointed at keeps the old secret")
		}
		file := filepath.Join(r.dir, "secrets", "onecamp.env")
		got, _ := os.ReadFile(file)
		if p := envValue(string(got), "LIVEKIT_API_PASS"); p == "" || p == lkOldSecret {
			t.Errorf("the file .env points at doesn't hold the new secret")
		}
		if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
			t.Errorf("the file .env points at is no longer 0640")
		}
	})
	t.Run("put back", func(t *testing.T) {
		r := runRotateLivekitKeyAt(t, services, "postgres redis egress go-service web", true) // livekit never runs
		if r.err == nil {
			t.Fatalf("make rotate-livekit-key succeeded with LiveKit down")
		}
		if fi, err := os.Lstat(filepath.Join(r.dir, ".env")); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			t.Errorf(".env is no longer a symlink after it was put back")
		}
		if got, _ := os.ReadFile(filepath.Join(r.dir, "secrets", "onecamp.env")); !bytes.Equal(got, r.original) {
			t.Errorf("the file .env points at isn't as it was after the failure")
		}
	})
}

// installRunLine is the recipe line of install_run that holds what.
func installRunLine(t *testing.T, what string) string {
	t.Helper()
	mk, err := os.ReadFile(filepath.Join(repoRoot(t), "Makefile-distribute"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(mk), "\ninstall_run:\n")
	for _, l := range strings.Split(rest, "\n") {
		if !ok || !strings.HasPrefix(l, "\t") {
			break
		}
		if strings.Contains(l, what) {
			return strings.TrimPrefix(strings.TrimSpace(l), "@")
		}
	}
	t.Fatalf("install_run has no recipe line with %q", what)
	return ""
}

// A fresh install makes .env by copying the template, which ships 0644, and
// then fills it with the secrets it generates. The copy is made under umask
// 077, so the file is never readable by others, not even between the copy and
// the first write (CR-633 F1: the writer keeps the mode it finds, and kept
// cp's 0644).
func TestAFreshEnvIsNotReadableByOthers(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	dir := scratchInstall(t)
	env := filepath.Join(dir, ".env")
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	sample := filepath.Join(dir, ".sample.env")
	if err := os.WriteFile(sample, []byte(envPlaceholders), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sample, 0o644); err != nil { // as the zip ships it, past the umask
		t.Fatal(err)
	}
	others := func(when string) {
		t.Helper()
		fi, err := os.Stat(env)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if fi.Mode().Perm()&0o007 != 0 {
			t.Errorf("a fresh .env is %v %s: others can read the secrets in it", fi.Mode().Perm(), when)
		}
	}
	// an operator's shell umask, as most distributions set it
	if out, err := envMake(t, dir, nil, recipe("@umask 022; "+installRunLine(t, "./.sample.env ./.env"))...); err != nil {
		t.Fatalf("install_run's copy failed: %v\n%s", err, out)
	}
	others("after install_run copies the template")
	if out, err := envMake(t, dir, nil, "secrets"); err != nil {
		t.Fatalf("make secrets failed: %v\n%s", err, out)
	}
	others("after make secrets fills it")
}

// A .env others can read (one an operator made with cp by hand, as the
// writer's own ERROR line tells them to) loses that at its next write; what
// the owner and the group may do is kept as it was.
func TestEnvWriterLeavesOthersNothing(t *testing.T) {
	for _, c := range []struct{ before, want fs.FileMode }{
		{0o644, 0o640}, {0o664, 0o660}, {0o666, 0o660}, {0o604, 0o600},
		{0o640, 0o640}, {0o600, 0o600}, {0o660, 0o660},
	} {
		t.Run(strconv.FormatUint(uint64(c.before), 8), func(t *testing.T) {
			dir, file := envInstall(t, "A=1\n", false)
			if err := os.Chmod(file, c.before); err != nil {
				t.Fatal(err)
			}
			if out, err := envMake(t, dir, nil, recipe("$(call set_env,FOO,"+envNew+")")...); err != nil {
				t.Fatalf("make failed: %v\n%s", err, out)
			}
			fi, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != c.want {
				t.Errorf(".env was %v and is %v after a write, want %v: others keep nothing, the owner and group keep theirs", c.before, fi.Mode().Perm(), c.want)
			}
		})
	}
}

// A write that can't be made says so, stops its recipe line and leaves .env
// byte for byte as it was, with no temp file beside it: a value holding a
// newline (it would add a line of its own, a key nobody set), on a plain and
// on a symlinked .env, and a .env that isn't there.
func TestEnvWriterRefusesAndStops(t *testing.T) {
	const body = "A=1\nFOO=" + envOld + "\nZ=9\n"
	for _, c := range []struct {
		name           string
		exists, linked bool
		env            []string
		line           string
	}{
		{"set_env_sh with a newline", true, false, []string{"ENVW_TEST_V=a\nB=2"}, "@$(call set_env_sh,FOO,$$ENVW_TEST_V); echo REACHED"},
		{"set_env_sh with a newline, linked", true, true, []string{"ENVW_TEST_V=a\nB=2"}, "@$(call set_env_sh,FOO,$$ENVW_TEST_V); echo REACHED"},
		{"set_env with no .env", false, false, nil, "$(call set_env,FOO," + envNew + "); echo REACHED"},
		{"set_env_sh with no .env", false, false, nil, "@v=" + envNew + "; $(call set_env_sh,FOO,$$v); echo REACHED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, file := envInstall(t, body, c.linked)
			if !c.exists {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			}
			out, err := envMake(t, dir, c.env, recipe(c.line)...)
			if err == nil {
				t.Errorf("make succeeded: want the failed write to fail the recipe")
			}
			if !strings.Contains(out, "ERROR") {
				t.Errorf("the output doesn't say ERROR: the operator isn't told .env wasn't written")
			}
			if strings.Contains(out, "REACHED") {
				t.Errorf("the recipe line went on after the failed write")
			}
			got, rerr := os.ReadFile(file)
			switch {
			case c.exists && (rerr != nil || string(got) != body):
				t.Errorf(".env changed although the write failed")
			case !c.exists && !os.IsNotExist(rerr):
				t.Errorf("a .env was made although there was none to write")
			}
			for _, d := range []string{dir, filepath.Dir(file)} {
				if left, _ := filepath.Glob(filepath.Join(d, "*.writing.*")); len(left) > 0 {
					t.Errorf("a temp file was left beside .env: %v", left)
				}
			}
		})
	}
}

// A second operator, a member of .env's group but not its owner, can't chown
// the new file to .env's owner, so the file would take their own group and
// the group .env was shared with (a container's, another operator's) would
// lose its read. The writer then sets the group alone; where it can't do even
// that, the new file gives no group anything, so no group the old file didn't
// name can read it. chown and chgrp are refused here by stand-ins that fail,
// since only root can make a file another user owns.
func TestEnvWriterKeepsTheGroupWhenChownIsRefused(t *testing.T) {
	gid := -1
	if gs, err := os.Getgroups(); err == nil {
		for _, g := range gs {
			if g != os.Getgid() {
				gid = g
				break
			}
		}
	}
	if gid < 0 {
		t.Skip("the user is in no group but their own")
	}
	for _, c := range []struct {
		name    string
		refused []string
		keeps   bool
	}{
		{"chown refused", []string{"chown"}, true},
		{"chown and chgrp refused", []string{"chown", "chgrp"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, file := envInstall(t, "A=1\n", false)
			if err := os.Chown(file, -1, gid); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			for _, n := range c.refused {
				if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\necho \"$0: Operation not permitted\" >&2\nexit 1\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			path := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
			if out, err := envMake(t, dir, path, recipe("$(call set_env,FOO,"+envNew+")")...); err != nil {
				t.Fatalf("make failed: %v\n%s", err, out)
			}
			fi, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			got, perm := int(fi.Sys().(*syscall.Stat_t).Gid), fi.Mode().Perm()
			if c.keeps && (got != gid || perm != 0o640) {
				t.Errorf(".env is group %d mode %v after the write, want group %d mode 0640 as it was", got, perm, gid)
			}
			if !c.keeps && got != gid && perm&0o077 != 0 {
				t.Errorf(".env is group %d mode %v after the write: group %d, which the old file didn't name, may read it", got, perm, got)
			}
		})
	}
}

// rawEnvWrite is a shell line that writes .env itself rather than through
// ENV_WRITER: a redirect into it (>, >> or >|), mv or tee onto it, or a sed
// with -i (or --in-place) anywhere among its options on it; .env by any path
// (.env, ./.env, $(CURDIR)/.env, any dir/.env), quoted or not. A sed's -i is
// looked for anywhere after the sed, since its script may hold |, ; or &.
var rawEnvWrite = regexp.MustCompile(`(?:>[>|]?\s*|\b(?:mv|tee)\b[^;&|]*\s|\bsed\b.*?\s(?:-[A-Za-z]*i|--in-place)\b.*?\s)["']?(?:[^\s"'<>;&|]*/)?\.env["']?(?:[\s;)&|]|$)`)

// envWriterFloor is how many calls of the writer the customer Makefile makes:
// 35 of set_env, 25 of set_env_sh and 14 of $(ENV_WRITER) itself (two of them
// in those defines) on 25 Nov 2026. Fewer means a writer was renamed or
// bypassed and the count went blind; lower it only with a site that went.
// without-ai's own count: its Makefile has no use_local_ai, the AI edition's
// one set_env of AI_PROVIDER (74 on main).
const envWriterFloor = 73

func TestEnvIsWrittenOnlyByTheWriter(t *testing.T) {
	root := repoRoot(t)
	var raw []string
	scan := func(path string) {
		b, err := os.ReadFile(path)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			return
		}
		rel, _ := filepath.Rel(root, path)
		for i, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
			if rawEnvWrite.MatchString(l) {
				raw = append(raw, rel+":"+strconv.Itoa(i+1)+": "+strings.TrimSpace(l))
			}
		}
	}
	for src := range releaseArchive { // what ships: helpers/releaseArchiveGuard_test.go
		p := filepath.Join(root, src)
		_ = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if !d.IsDir() {
				scan(path)
			}
			return nil
		})
	}
	for _, r := range raw {
		t.Errorf("writes .env itself, not through ENV_WRITER (a symlinked .env becomes a plain file, the mode resets, an append joins the last line): %s", r)
	}

	mkb, err := os.ReadFile(filepath.Join(root, "Makefile-distribute"))
	if err != nil {
		t.Fatal(err)
	}
	mk := string(mkb)
	if n := len(regexp.MustCompile(`(?m)^ENV_WRITER\s*=`).FindAllString(mk, -1)); n != 1 {
		t.Fatalf("ENV_WRITER is defined %d times in Makefile-distribute, want once", n)
	}
	for _, d := range []string{"set_env", "set_env_sh"} {
		m := regexp.MustCompile(`(?s)\ndefine ` + d + `\n(.*?)\nendef`).FindStringSubmatch(mk)
		if m == nil || !strings.Contains(m[1], "$(ENV_WRITER) env_set ") {
			t.Errorf("%s doesn't write through $(ENV_WRITER) env_set", d)
		}
	}
	uses := strings.Count(mk, "$(call set_env,") + strings.Count(mk, "$(call set_env_sh,") + strings.Count(mk, "$(ENV_WRITER)")
	if uses < envWriterFloor {
		t.Errorf("found %d writer calls in Makefile-distribute, want at least %d: a writer was renamed or bypassed", uses, envWriterFloor)
	}
}

// The guard's pattern knows every way a shell line writes .env: a redirect,
// mv, tee or a sed with -i anywhere among its options, with the file named
// .env, ./.env, quoted, $(CURDIR)/.env or any dir/.env; and it passes a line
// that only reads .env or writes another file (CR-633 F3).
func TestRawEnvWriteKnowsEveryForm(t *testing.T) {
	for _, l := range []string{
		`printf 'X=1\n' >> .env`,
		`printf 'X=1\n' > .env`,
		`echo X=1 >>.env`,
		`echo X=1 >> ./.env`,
		`echo X=1 >> ".env"`,
		`echo X=1 >> '.env'`,
		`echo X=1 >| .env`,
		`printf 'X=1\n' >> "$(CURDIR)/.env"`,
		`printf 'X=1\n' >> $(CURDIR)/.env`,
		`printf 'X=1\n' > "$$dir/.env"; true`,
		`mv "$$tmp" .env`,
		`mv -f "$$tmp" ./.env && echo ok`,
		`mv "$$tmp" "$(CURDIR)/.env"`,
		`printf 'X=1\n' | tee -a .env > /dev/null`,
		`printf 'X=1\n' | tee "$(CURDIR)/.env"`,
		`sed -i 's/^X=.*/X=1/' .env`,
		`sed -i.bak 's/^X=.*/X=1/' ./.env`,
		`sed -e 's/^X=.*/X=1/' -i .env`,
		`sed -e 's|^X=.*|X=1|' -i .env`,
		`sed -E -i 's|^X=.*|X=1|' .env`,
		`sed -Ei 's/^X=.*/X=1/;s/a/b/' "$(CURDIR)/.env"`,
		`sed --in-place 's/^X=.*/X=1/' .env`,
		`sed -n -i '/^X=/!p' .env`,
	} {
		if !rawEnvWrite.MatchString(l) {
			t.Errorf("the guard misses a line that writes .env: %s", l)
		}
	}
	for _, l := range []string{
		`if [ ! -f .env ]; then echo "ERROR: .env not found"; exit 1; fi`,
		`grep -q '^X=' .env 2>/dev/null`,
		`v=$$(sed -n 's/^X=//p' .env)`,
		`. ./.env`,
		`cp .env "$$backup"`,
		`awk -F= '{ print $$1 }' .env > "$$keys"`,
		`printf 'X=1\n' >> .env.incoming`,
		`printf 'X=1\n' > .sample.env`,
		`mv "$$tmp" .env.rotate.bak`,
		`sed -i 's/a/b/' other.conf`,
		`$(ENV_WRITER) env_set FOO "$$v"`,
	} {
		if rawEnvWrite.MatchString(l) {
			t.Errorf("the guard flags a line that doesn't write .env: %s", l)
		}
	}
}
