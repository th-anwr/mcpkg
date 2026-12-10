package e2e

// Deploy gates, owned by the reviewer. They run in the go job, which the
// deploy gate requires. If one fails, fix the code, not the gate.
//   - H1: failed on main until #51.
//   - H1b (make-env.sh): failed on main until #53.
//   - Scripts' exec bits and mojibake: failed on #53.

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	h1AppEnv   = "DATABASE_URL=postgres://mcpkg_app:app-secret@db:5432/mcpkg?sslmode=disable\n"
	h1OwnerEnv = "POSTGRES_PASSWORD=owner-secret\nMIGRATOR_DATABASE_URL=postgres://mcpkg:owner-secret@db:5432/mcpkg?sslmode=disable\n"
)

// composeEnvs resolves deploy/docker-compose.yml the way a box does, with
// docker compose config. The compose file sits in deploy/ and files (such as
// .env and .env.owner) sit in the directory above it, as in /opt/mcpkg.
// envFiles go to --env-file in order, and the heavy profile is on. It returns
// each service's resolved environment, or what compose printed when it
// couldn't load the file.
func composeEnvs(t *testing.T, files map[string]string, envFiles ...string) (map[string]map[string]*string, string) {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("docker isn't installed on this runner")
		}
		t.Skip("docker isn't installed")
	}
	compose, err := os.ReadFile(filepath.Join("..", "..", "deploy", "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, d := range []string{"deploy", "sandbox"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "deploy", "docker-compose.yml"), compose, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"compose", "-f", filepath.Join(dir, "deploy", "docker-compose.yml")}
	for _, f := range envFiles {
		args = append(args, "--env-file", filepath.Join(dir, f))
	}
	args = append(args, "--profile", "heavy", "config", "--format", "json")
	cmd := exec.Command(docker, args...)
	// Only PATH and HOME: nothing from the runner's environment may stand in
	// for a value the box's own files must provide.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, strings.TrimSpace(stderr.String() + " (" + err.Error() + ")")
	}
	var cfg struct {
		Services map[string]struct {
			Environment map[string]*string `json:"environment"`
		} `json:"services"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("docker compose config printed no JSON: %v\n%s", err, out)
	}
	envs := map[string]map[string]*string{}
	for name, s := range cfg.Services {
		envs[name] = s.Environment
	}
	return envs, ""
}

// TestM1_OwnerCredentialsOnlyReachDbAndMigrate (H1): the owner's database
// credentials reach the db and migrate services and nothing else. The compose
// file also loads on every kind of box:
//   - a worker, which has no owner credentials at all;
//   - the core before the roll-out, with the owner credentials still in .env;
//   - the core after the roll-out, with them in .env.owner.
//
// And .env.example, the template for every box's .env, carries none, and git
// ignores .env.owner: deploy/aws/push.sh ships every file git doesn't ignore
// to every box, and the repository is public.
func TestM1_OwnerCredentialsOnlyReachDbAndMigrate(t *testing.T) {
	leaks := func(t *testing.T, envs map[string]map[string]*string) {
		t.Helper()
		for svc, env := range envs {
			if svc == "db" || svc == "migrate" {
				continue
			}
			for k, v := range env {
				if k == "POSTGRES_PASSWORD" || k == "MIGRATOR_DATABASE_URL" || (v != nil && strings.Contains(*v, "owner-secret")) {
					t.Errorf("NOT BUILT (M1, H1): service %s gets the owner's database credential (%s)", svc, k)
				}
			}
		}
	}
	value := func(v *string) string {
		if v == nil {
			return "<unset>"
		}
		return *v
	}

	t.Run("worker", func(t *testing.T) {
		envs, failed := composeEnvs(t, map[string]string{".env": h1AppEnv}, ".env")
		if failed != "" {
			t.Fatalf("NOT BUILT (M1, H1): a worker, whose .env has no owner credentials and which has no .env.owner, can't load the compose file: %s", failed)
		}
		leaks(t, envs)
	})

	t.Run("core after the roll-out", func(t *testing.T) {
		envs, failed := composeEnvs(t, map[string]string{".env": h1AppEnv, ".env.owner": h1OwnerEnv}, ".env", ".env.owner")
		if failed != "" {
			t.Fatalf("NOT BUILT (M1, H1): the core, with the owner credentials in .env.owner, can't load the compose file: %s", failed)
		}
		leaks(t, envs)
		if v := envs["db"]["POSTGRES_PASSWORD"]; v == nil || *v != "owner-secret" {
			t.Errorf("NOT BUILT (M1, H1): db doesn't get POSTGRES_PASSWORD from .env.owner (got %s)", value(v))
		}
		if v := envs["migrate"]["MIGRATOR_DATABASE_URL"]; v == nil || !strings.Contains(*v, "mcpkg:owner-secret@") {
			t.Errorf("NOT BUILT (M1, H1): migrate doesn't get the owner's MIGRATOR_DATABASE_URL from .env.owner (got %s)", value(v))
		}
	})

	t.Run("core before the roll-out", func(t *testing.T) {
		// The roll-out's first step deploys the new code with the current
		// .env, which still holds the owner credentials, and no .env.owner.
		if _, failed := composeEnvs(t, map[string]string{".env": h1AppEnv + h1OwnerEnv}, ".env"); failed != "" {
			t.Errorf("NOT BUILT (M1, H1): the core can't load the compose file with its current .env before .env.owner exists, so the roll-out's first step can't deploy: %s", failed)
		}
	})

	t.Run(".env.example", func(t *testing.T) {
		b, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			for _, k := range []string{"POSTGRES_PASSWORD", "MIGRATOR_DATABASE_URL"} {
				if strings.HasPrefix(strings.TrimSpace(line), k+"=") {
					t.Errorf("NOT BUILT (M1, H1): .env.example, the template for every box's .env, sets %s", k)
				}
			}
		}
	})

	t.Run(".env.owner stays out of git", func(t *testing.T) {
		git, err := exec.LookPath("git")
		if err != nil {
			t.Skip("git isn't installed")
		}
		// Only the repository's own ignore rules count, not this machine's.
		home := t.TempDir()
		cmd := exec.Command(git, "check-ignore", "-q", ".env.owner")
		cmd.Dir = filepath.Join("..", "..")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "GIT_CONFIG_NOSYSTEM=1"}
		var exit *exec.ExitError
		switch err := cmd.Run(); {
		case err == nil:
		case errors.As(err, &exit) && exit.ExitCode() == 1:
			t.Errorf("NOT BUILT (M1, H1): git doesn't ignore .env.owner, so push.sh ships it to every box, workers included, and it can be committed to the public repository")
		default:
			t.Fatalf("git check-ignore .env.owner: %v", err)
		}
	})
}

// TestM1_MakeEnvKeepsOwnerCredentialsApart (H1b): scripts/make-env.sh, which
// creates a fresh setup's env files, puts the owner's database credentials in
// .env.owner only. .env, which push.sh copies to every box, gets the runtime
// role's URL and no owner credential, and the script prints no secret.
func TestM1_MakeEnvKeepsOwnerCredentialsApart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("make-env.sh runs on Linux and macOS")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("bash isn't installed on this runner")
		}
		t.Skip("bash isn't installed")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "make-env.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The script writes into the directory above its own, as in a checkout.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "make-env.sh"), script, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func() (string, error) {
		cmd := exec.Command(bash, filepath.Join(dir, "scripts", "make-env.sh"), "-y")
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run()
	if err != nil {
		t.Fatalf("make-env.sh -y failed: %v\n%s", err, out)
	}
	// read parses a generated file. Failure messages name keys, never values.
	read := func(name string) (map[string]string, string) {
		t.Helper()
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("NOT BUILT (M1, H1b): make-env.sh doesn't write %s", name)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("NOT BUILT (M1, H1b): make-env.sh leaves %s at mode %o, not 600", name, perm)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		kv := map[string]string{}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if k, v, ok := strings.Cut(line, "="); ok {
				kv[k] = v
			}
		}
		return kv, string(b)
	}
	userinfo := func(file, key, raw string) (string, string) {
		t.Helper()
		u, err := url.Parse(raw)
		if err != nil || u.User == nil {
			t.Fatalf("NOT BUILT (M1, H1b): %s in %s isn't a database URL with a user", key, file)
		}
		pw, _ := u.User.Password()
		return u.User.Username(), pw
	}

	env, envText := read(".env")
	for _, k := range []string{"POSTGRES_PASSWORD", "MIGRATOR_DATABASE_URL"} {
		if _, ok := env[k]; ok {
			t.Errorf("NOT BUILT (M1, H1b): make-env.sh puts %s in .env, which push.sh copies to every box", k)
		}
	}
	appUser, appPass := userinfo(".env", "DATABASE_URL", env["DATABASE_URL"])
	if appUser != "mcpkg_app" {
		t.Errorf("NOT BUILT (M1, H1b): .env's DATABASE_URL logs in as %q, not the runtime role mcpkg_app", appUser)
	}
	if len(appPass) < 16 {
		t.Errorf("NOT BUILT (M1, H1b): .env's DATABASE_URL has a password of %d characters, want at least 16", len(appPass))
	}
	if env["APP_DATABASE_PASSWORD"] != appPass {
		t.Errorf("NOT BUILT (M1, H1b): APP_DATABASE_PASSWORD, which bootstrap.sh sets as mcpkg_app's password, doesn't match DATABASE_URL's password")
	}

	owner, ownerText := read(".env.owner")
	ownerPass := owner["POSTGRES_PASSWORD"]
	if len(ownerPass) < 16 {
		t.Fatalf("NOT BUILT (M1, H1b): .env.owner's POSTGRES_PASSWORD has %d characters, want at least 16", len(ownerPass))
	}
	if migUser, migPass := userinfo(".env.owner", "MIGRATOR_DATABASE_URL", owner["MIGRATOR_DATABASE_URL"]); migUser != "mcpkg" || migPass != ownerPass {
		t.Errorf("NOT BUILT (M1, H1b): .env.owner's MIGRATOR_DATABASE_URL must log in as the owner mcpkg with POSTGRES_PASSWORD (user %q)", migUser)
	}
	if ownerPass == appPass {
		t.Errorf("NOT BUILT (M1, H1b): the owner and mcpkg_app share one password")
	}
	if strings.Contains(envText, ownerPass) {
		t.Errorf("NOT BUILT (M1, H1b): the owner's password appears in .env")
	}
	for name, secret := range map[string]string{"POSTGRES_PASSWORD": ownerPass, "APP_DATABASE_PASSWORD": appPass, "ADMIN_PASSWORD": env["ADMIN_PASSWORD"]} {
		if secret != "" && strings.Contains(out, secret) {
			t.Errorf("NOT BUILT (M1, H1b): make-env.sh prints the value of %s", name)
		}
	}

	if _, err := run(); err == nil {
		t.Errorf("NOT BUILT (M1, H1b): a second make-env.sh run without -f succeeds")
	}
	for name, before := range map[string]string{".env": envText, ".env.owner": ownerText} {
		if after, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(after) != before {
			t.Errorf("NOT BUILT (M1, H1b): a second make-env.sh run without -f changes %s", name)
		}
	}

	envs, failed := composeEnvs(t, map[string]string{".env": envText, ".env.owner": ownerText}, ".env", ".env.owner")
	if failed != "" {
		t.Fatalf("NOT BUILT (M1, H1b): the core can't load the compose file with make-env.sh's files: %s", failed)
	}
	for svc, vars := range envs {
		if svc == "db" || svc == "migrate" {
			continue
		}
		for k, v := range vars {
			if v != nil && strings.Contains(*v, ownerPass) {
				t.Errorf("NOT BUILT (M1, H1b): with make-env.sh's files, service %s gets the owner's password (%s)", svc, k)
			}
		}
	}
	if v := envs["db"]["POSTGRES_PASSWORD"]; v == nil || *v != ownerPass {
		t.Errorf("NOT BUILT (M1, H1b): with make-env.sh's files, db doesn't get the owner's POSTGRES_PASSWORD")
	}
}

// gitOutput runs git in the repository root with only the repository's own
// configuration and returns what it prints.
func gitOutput(t *testing.T, args ...string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("git isn't installed on this runner")
		}
		t.Skip("git isn't installed")
	}
	home := t.TempDir()
	cmd := exec.Command(git, args...)
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return string(out)
}

// TestM1_ScriptsAreExecutable: every tracked shell script that starts with #!
// is mode 100755 in git. The docs, the Makefile and the cron lines run them as
// ./scripts/..., which fails on a Linux checkout without the bit.
func TestM1_ScriptsAreExecutable(t *testing.T) {
	n := 0
	for _, entry := range strings.Split(gitOutput(t, "ls-files", "-s", "-z", "--", "*.sh"), "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) == 0 {
			t.Fatalf("can't parse git ls-files entry %q", entry)
		}
		b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		n++
		if bytes.HasPrefix(b, []byte("#!")) && fields[0] != "100755" {
			t.Errorf("NOT BUILT (M1): %s starts with #! but is mode %s in git, not 100755 (git update-index --chmod=+x %s)", path, fields[0], path)
		}
	}
	if n == 0 {
		t.Fatal("git ls-files found no shell scripts")
	}
}

// cp1252 holds the bytes of the Windows-1252 characters outside Latin-1.
var cp1252 = map[rune]byte{
	'\u20ac': 0x80, '\u201a': 0x82, '\u0192': 0x83, '\u201e': 0x84, '\u2026': 0x85,
	'\u2020': 0x86, '\u2021': 0x87, '\u02c6': 0x88, '\u2030': 0x89, '\u0160': 0x8a,
	'\u2039': 0x8b, '\u0152': 0x8c, '\u017d': 0x8e, '\u2018': 0x91, '\u2019': 0x92,
	'\u201c': 0x93, '\u201d': 0x94, '\u2022': 0x95, '\u2013': 0x96, '\u2014': 0x97,
	'\u02dc': 0x98, '\u2122': 0x99, '\u0161': 0x9a, '\u203a': 0x9b, '\u0153': 0x9c,
	'\u017e': 0x9e, '\u0178': 0x9f,
}

// mojibake returns the first run of characters in line that is UTF-8 text
// decoded as Windows-1252, such as "\u00e2\u20ac\u201d" for "\u2014".
func mojibake(line string) string {
	var run []rune
	flush := func() string {
		defer func() { run = run[:0] }()
		if len(run) < 2 {
			return ""
		}
		var b []byte
		for i, r := range run {
			c, special := cp1252[r]
			if !special {
				c = byte(r)
			}
			b = append(b, c)
			// A Windows-1252 symbol followed by a UTF-8 continuation byte read
			// as Latin-1, as in a truncated sequence.
			if special && i+1 < len(run) && run[i+1] >= 0x80 && run[i+1] <= 0xbf {
				return string(run)
			}
		}
		if utf8.Valid(b) && utf8.RuneCount(b) < len(b) {
			return string(run)
		}
		return ""
	}
	for _, r := range line {
		if _, special := cp1252[r]; special || (r >= 0x80 && r <= 0xff) {
			run = append(run, r)
			continue
		}
		if s := flush(); s != "" {
			return s
		}
	}
	return flush()
}

// TestM1_TextFilesHaveNoMojibake: no tracked text file holds UTF-8 that was
// read as Windows-1252 and saved again.
func TestM1_TextFilesHaveNoMojibake(t *testing.T) {
	if got := mojibake("a \u00e2\u20ac\u201d b"); got == "" {
		t.Fatal("the detector misses \u00e2\u20ac\u201d")
	}
	if got := mojibake("caf\u00e9 \u2014 na\u00efve \u2192 \u2026"); got != "" {
		t.Fatalf("the detector flags plain text: %q", got)
	}
	files := gitOutput(t, "ls-files", "-z", "--", "*.md", "*.go", "*.sh", "*.yml", "*.yaml", "*.json", "*.js", "*.html", "*.css", "*.sql", "*.txt", "*.example", "Makefile", "*Caddyfile", "*Dockerfile")
	n := 0
	for _, path := range strings.Split(files, "\x00") {
		if path == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(path)))
		if err != nil || !utf8.Valid(b) {
			continue
		}
		n++
		for i, line := range strings.Split(string(b), "\n") {
			if s := mojibake(line); s != "" {
				t.Errorf("NOT BUILT: %s:%d holds mojibake %q, UTF-8 read as Windows-1252", path, i+1, s)
			}
		}
	}
	if n == 0 {
		t.Fatal("git ls-files found no text files")
	}
}
