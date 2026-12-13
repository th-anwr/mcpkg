package e2e

// Deploy gates for an AWS sign-in that has run out, owned by the reviewer.
// They run in the go job. If one fails, fix the code, not the gate.
//
// On 13 December a push ran after the 12-hour `aws login` session ended:
// ensure_sg swallowed the errors and logged "created security group" with an
// empty id. launch.sh, reached the same way, would have emptied the private
// key file. Each case runs the real deploy/aws scripts against a stand-in aws
// command that records its calls.
//   - TestM1_AWSScriptsStopWhenSignInExpired and
//     TestM1_AWSHelpersNeverHideARefusal failed on main at 7c439b6.
//   - TestM1_AWSHelpersWorkWithALiveSignIn keeps the paths that worked.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeAWSScript answers like the AWS CLI. FAKE_AWS_MODE picks the account:
// expired fails every call the way an ended sign-in does; ok has the mcpkg
// security group and key pair; nogroup has no security group; nokey has no
// key pair; denied refuses new SSH rules. Every call is appended to
// FAKE_AWS_LOG, one line each.
const fakeAWSScript = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_AWS_LOG"
if [ "$FAKE_AWS_MODE" = expired ]; then
  echo "Error when retrieving credentials: Your session has expired. Please reauthenticate." >&2
  exit 255
fi
case "$*" in
  *"sts get-caller-identity"*) echo "arn:aws:iam::000000000000:user/gate" ;;
  *describe-security-groups*)
    if [ "$FAKE_AWS_MODE" = nogroup ]; then echo None; else echo sg-0123456789abcdef0; fi ;;
  *create-security-group*) echo sg-0fedcba9876543210 ;;
  *describe-key-pairs*)
    if [ "$FAKE_AWS_MODE" = nokey ]; then
      echo "An error occurred (InvalidKeyPair.NotFound) when calling the DescribeKeyPairs operation: The key pair 'mcpkg' does not exist" >&2
      exit 254
    fi
    echo mcpkg ;;
  *create-key-pair*) printf 'NEW-KEY-MATERIAL\r\n' ;;
  *"--port 22 "*)
    if [ "$FAKE_AWS_MODE" = denied ]; then
      echo "An error occurred (UnauthorizedOperation) when calling the AuthorizeSecurityGroupIngress operation: not allowed" >&2
      exit 254
    fi
    echo "An error occurred (InvalidPermission.Duplicate) when calling the AuthorizeSecurityGroupIngress operation: the rule already exists" >&2
    exit 254 ;;
esac
`

// fakeCurlScript stands in for the public-IP lookup with a documentation address.
const fakeCurlScript = "#!/usr/bin/env bash\necho 203.0.113.7\n"

// gateKey is the stand-in private key that must be left alone.
const gateKey = "EXISTING-PRIVATE-KEY\n"

// awsChangeOps starts the name of every AWS CLI operation that creates,
// changes or deletes something.
var awsChangeOps = []string{"allocate-", "associate-", "authorize-", "create-", "delete-", "import-", "modify-", "release-", "revoke-", "run-", "terminate-"}

// awsGate runs the deploy scripts against the stand-in aws and curl.
type awsGate struct {
	t       *testing.T
	bash    string
	root    string
	bin     string
	home    string
	logPath string
}

func newAWSGate(t *testing.T) *awsGate {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the deploy scripts run under bash on Linux and macOS")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("bash isn't installed on this runner")
		}
		t.Skip("bash isn't installed")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	g := &awsGate{t: t, bash: bash, root: root, bin: t.TempDir(), home: t.TempDir()}
	g.logPath = filepath.Join(g.bin, "calls.log")
	for name, body := range map[string]string{"aws": fakeAWSScript, "curl": fakeCurlScript} {
		if err := os.WriteFile(filepath.Join(g.bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// run runs a bash snippet from the repo root with deploy/aws/lib.sh at $LIB.
// HOME is a temp dir, so no real state or key file is ever touched.
func (g *awsGate) run(mode, snippet string) (string, error) {
	g.t.Helper()
	cmd := exec.Command(g.bash, "-c", snippet)
	cmd.Dir = g.root
	cmd.Env = []string{
		"PATH=" + g.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + g.home,
		"LIB=" + filepath.Join(g.root, "deploy", "aws", "lib.sh"),
		"FAKE_AWS_MODE=" + mode,
		"FAKE_AWS_LOG=" + g.logPath,
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// recorded returns the aws calls so far, one per line.
func (g *awsGate) recorded() string {
	g.t.Helper()
	b, err := os.ReadFile(g.logPath)
	if err != nil && !os.IsNotExist(err) {
		g.t.Fatal(err)
	}
	return string(b)
}

// called reports whether one recorded aws call holds every part.
func (g *awsGate) called(parts ...string) bool {
	g.t.Helper()
	for _, line := range strings.Split(g.recorded(), "\n") {
		all := line != ""
		for _, p := range parts {
			if !strings.Contains(line, p) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// changes lists the recorded aws operations that create, change or delete something.
func (g *awsGate) changes() []string {
	g.t.Helper()
	var ops []string
	for _, word := range strings.Fields(g.recorded()) {
		for _, op := range awsChangeOps {
			if strings.HasPrefix(word, op) {
				ops = append(ops, word)
			}
		}
	}
	return ops
}

// writeKey puts the stand-in private key where lib.sh looks for it.
func writeKey(t *testing.T, home string) string {
	t.Helper()
	p := filepath.Join(home, ".ssh", "mcpkg.pem")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(gateKey), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// assertKeyKept fails unless the stand-in key is still there, unchanged.
func assertKeyKept(t *testing.T, p string) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("the key file is gone: %v", err)
	}
	if string(b) != gateKey {
		t.Fatalf("the key file was changed: it now holds %d bytes", len(b))
	}
}

// TestM1_AWSScriptsStopWhenSignInExpired: with every AWS call failing as an
// ended sign-in does, each helper and script stops with a non-zero exit
// before any AWS call that changes something, says to run aws login, and
// leaves the private key file as it was.
func TestM1_AWSScriptsStopWhenSignInExpired(t *testing.T) {
	for _, c := range []struct{ name, snippet string }{
		// As push.sh and launch.sh call it: a plain assignment under set -e.
		{"ensure_sg", `set -euo pipefail; . "$LIB"; SG_ID=$(ensure_sg); echo "reached with sg=[$SG_ID]"`},
		{"ensure_key", `set -euo pipefail; . "$LIB"; ensure_key; echo reached`},
		{"allow-my-ip.sh", `bash deploy/aws/allow-my-ip.sh && echo reached`},
		{"launch.sh", `bash deploy/aws/launch.sh core && echo reached`},
		{"teardown.sh", `bash deploy/aws/teardown.sh workers && echo reached`},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newAWSGate(t)
			key := writeKey(t, g.home)
			out, err := g.run("expired", c.snippet)
			if err == nil || strings.Contains(out, "reached") {
				t.Fatalf("it went on without a live AWS sign-in:\n%s", out)
			}
			if ops := g.changes(); len(ops) > 0 {
				t.Errorf("it called %s without a live sign-in", strings.Join(ops, ", "))
			}
			if strings.Contains(out, "created security group") {
				t.Errorf("it logged a security group it never created:\n%s", out)
			}
			if !strings.Contains(out, "aws login") {
				t.Errorf("the failure doesn't say to run aws login:\n%s", out)
			}
			assertKeyKept(t, key)
		})
	}
}

// TestM1_AWSHelpersWorkWithALiveSignIn: with a live sign-in, the existing
// group is used as it is, a missing group is created with its three rules, a
// missing key is written private and without CR, and an SSH rule that
// already exists is fine.
func TestM1_AWSHelpersWorkWithALiveSignIn(t *testing.T) {
	t.Run("existing group", func(t *testing.T) {
		g := newAWSGate(t)
		out, err := g.run("ok", `set -euo pipefail; . "$LIB"; SG_ID=$(ensure_sg); echo "sg=[$SG_ID]"`)
		if err != nil {
			t.Fatalf("ensure_sg failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "sg=[sg-0123456789abcdef0]") {
			t.Errorf("ensure_sg didn't print the existing group id:\n%s", out)
		}
		if ops := g.changes(); len(ops) > 0 {
			t.Errorf("ensure_sg called %s although the group exists", strings.Join(ops, ", "))
		}
	})
	t.Run("missing group", func(t *testing.T) {
		g := newAWSGate(t)
		out, err := g.run("nogroup", `set -euo pipefail; . "$LIB"; SG_ID=$(ensure_sg); echo "sg=[$SG_ID]"`)
		if err != nil {
			t.Fatalf("ensure_sg failed to create a missing group: %v\n%s", err, out)
		}
		if !strings.Contains(out, "created security group sg-0fedcba9876543210") || !strings.Contains(out, "sg=[sg-0fedcba9876543210]") {
			t.Errorf("ensure_sg didn't create and print the new group:\n%s", out)
		}
		for _, rule := range [][]string{
			{"--port 80", "--cidr 0.0.0.0/0"},
			{"--port 443", "--cidr 0.0.0.0/0"},
			{"--port 5432", "--source-group sg-0fedcba9876543210"},
		} {
			if !g.called(append([]string{"authorize-security-group-ingress", "--group-id sg-0fedcba9876543210"}, rule...)...) {
				t.Errorf("the new group didn't get its %s rule", rule[0])
			}
		}
	})
	t.Run("missing key", func(t *testing.T) {
		g := newAWSGate(t)
		out, err := g.run("nokey", `set -euo pipefail; . "$LIB"; ensure_key`)
		if err != nil {
			t.Fatalf("ensure_key failed to create a missing key: %v\n%s", err, out)
		}
		p := filepath.Join(g.home, ".ssh", "mcpkg.pem")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != "NEW-KEY-MATERIAL\n" {
			t.Errorf("the key file holds %q, want the key with a final newline and no CR", b)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("the key file mode is %v, want 0600", info.Mode().Perm())
		}
	})
	t.Run("SSH rule already there", func(t *testing.T) {
		g := newAWSGate(t)
		out, err := g.run("ok", `bash deploy/aws/allow-my-ip.sh`)
		if err != nil {
			t.Fatalf("allow-my-ip.sh failed on a rule that already exists: %v\n%s", err, out)
		}
	})
}

// TestM1_AWSHelpersNeverHideARefusal: ensure_key never writes over a key
// file, even when AWS has no key pair of that name, since the boxes may
// accept only that key. An SSH rule AWS refuses stops the script with the
// AWS error, where it used to pass silently.
func TestM1_AWSHelpersNeverHideARefusal(t *testing.T) {
	t.Run("key file in place", func(t *testing.T) {
		g := newAWSGate(t)
		key := writeKey(t, g.home)
		out, err := g.run("nokey", `set -euo pipefail; . "$LIB"; ensure_key; echo reached`)
		if err == nil || strings.Contains(out, "reached") {
			t.Fatalf("ensure_key went on with a key file already in place:\n%s", out)
		}
		assertKeyKept(t, key)
		if g.called("create-key-pair") {
			t.Error("ensure_key created a key pair over an existing key file")
		}
	})
	t.Run("SSH rule refused", func(t *testing.T) {
		g := newAWSGate(t)
		out, err := g.run("denied", `bash deploy/aws/allow-my-ip.sh`)
		if err == nil {
			t.Fatalf("allow-my-ip.sh passed although AWS refused the SSH rule:\n%s", out)
		}
		if !strings.Contains(out, "UnauthorizedOperation") {
			t.Errorf("the failure doesn't show the AWS error:\n%s", out)
		}
	})
}
