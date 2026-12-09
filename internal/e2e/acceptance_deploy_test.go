package e2e

// H1 gate, owned by the reviewer. It failed on main until H1 was fixed (#51),
// and it passes since then, so it runs in the go job and the deploy gate
// guards it. If it fails, fix the code, not the gate.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
