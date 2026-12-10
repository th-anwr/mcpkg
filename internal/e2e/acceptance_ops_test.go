// Gates for H4 and H5 (M1, ADR-0012): the restore drill, the encrypted
// second-provider backup, and external alerts.
//
// They run scripts/backup.sh, scripts/restore-drill.sh and scripts/alerts.sh
// in a sandbox shaped like a checkout, with fakes for docker, aws, rsync, age,
// curl, df and openssl first on PATH. A fake postgres container is a database
// on the test server, and the psql and pg_dump that run "in" it are the real
// ones, so the dumps, restores, policies and grants are real.
package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/db"
)

const gateRecipient = "age1gatefakerecipientfortheopsgates"

const gateHeartbeat = "https://heartbeat.gate.invalid/ping/ops"

const gateAlertURL = "https://alerts.gate.invalid/hook"

const gateDomain = "gate.example.invalid"

// opsFakeDocker: "docker run" of a postgres image creates the database
// GATE_DB_NAME, "docker exec" runs psql and pg_dump against it, and
// "docker rm" records what it holds in restored.txt before dropping it.
// "docker compose exec db" runs against GATE_COMPOSE_DB. With GATE_ON_CORE=1,
// "docker ps" reports a running compose db service.
const opsFakeDocker = `#!/usr/bin/env bash
set -u
log() { printf '%s\n' "$*" >> "$GATE_LOG/docker.log"; }

# pgrun DB TOOL ARGS: run TOOL against DB. The container's -U/-d/-h/-p go:
# the PG* variables name the test server.
pgrun() {
  local db="$1" tool="$2" a
  shift 2
  log "exec $tool $*"
  local args=()
  while [ $# -gt 0 ]; do
    a="$1"
    shift
    case "$a" in
      -U|-d|-h|-p|--username|--dbname|--host|--port) if [ $# -gt 0 ]; then shift; fi ;;
      -U?*|-d?*|-h?*|-p?*|--username=*|--dbname=*|--host=*|--port=*) ;;
      *) args+=("$a") ;;
    esac
  done
  case "$tool" in
    pg_isready) exit 0 ;;
    psql|pg_dump) PGDATABASE="$db" exec "$tool" ${args[@]+"${args[@]}"} ;;
    *) echo "fake docker: can't run $tool" >&2; exit 1 ;;
  esac
}

# snapshot DB: the policies, table grants and row counts in DB.
snapshot() {
  local t
  PGDATABASE="$1" psql -X -qtA -c "SELECT 'policies ' || count(*) FROM pg_policies WHERE schemaname = 'public'"
  PGDATABASE="$1" psql -X -qtA -c "SELECT 'acl ' || relname::text || ' ' || coalesce(relacl::text, '-') FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind = 'r' ORDER BY 1"
  for t in $(PGDATABASE="$1" psql -X -qtA -c "SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY 1"); do
    printf 'rows %s %s\n' "$t" "$(PGDATABASE="$1" psql -X -qtA -c "SELECT count(*) FROM public.$t")"
  done
}

sub="${1:-}"
if [ $# -gt 0 ]; then shift; fi
case "$sub" in
  ps)
    log "ps $*"
    if [ "${GATE_ON_CORE:-}" = 1 ]; then
      case "$*" in *db*) echo 4f2a9c1d7e3b ;; esac
    fi ;;
  info)
    log "info $*"
    echo /var/lib/docker ;;
  run)
    name="" image=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --name) name="$2"; shift 2 ;;
        --name=*) name="${1#--name=}"; shift ;;
        -e|--env|-p|--publish|--network|-v|--volume|-u|--user|--entrypoint|-w|--workdir) shift 2 ;;
        -*) shift ;;
        *) image="$1"; shift; break ;;
      esac
    done
    case "$image" in
      postgres*)
        db="${GATE_DB_NAME:?GATE_DB_NAME}"
        psql -X -q -d postgres -c "CREATE DATABASE \"$db\"" >/dev/null || exit 1
        mkdir -p "$GATE_LOG/containers"
        printf '%s\n' "$db" > "$GATE_LOG/containers/$name"
        log "postgres $name $image"
        echo 9b1c0de5f00d ;;
      *)
        log "app $image $*"
        exit "${GATE_MIGRATE_EXIT:-0}" ;;
    esac ;;
  exec)
    while [ $# -gt 0 ]; do
      case "$1" in
        -u|--user|-e|--env|-w|--workdir) shift 2 ;;
        -*) shift ;;
        *) break ;;
      esac
    done
    target="${1:-}"
    shift
    if [ ! -f "$GATE_LOG/containers/$target" ]; then
      echo "Error response from daemon: No such container: $target" >&2
      exit 1
    fi
    pgrun "$(cat "$GATE_LOG/containers/$target")" "$@" ;;
  rm)
    for a in "$@"; do
      case "$a" in -*) continue ;; esac
      f="$GATE_LOG/containers/$a"
      if [ ! -f "$f" ]; then
        echo "Error response from daemon: No such container: $a" >&2
        exit 1
      fi
      db="$(cat "$f")"
      snapshot "$db" > "$GATE_LOG/restored.txt"
      psql -X -q -d postgres -c "DROP DATABASE IF EXISTS \"$db\" WITH (FORCE)" >/dev/null
      rm -f "$f"
      log "rm $a"
    done ;;
  compose)
    while [ $# -gt 0 ]; do
      case "$1" in
        -f|--file|--env-file|--profile|-p|--project-name|--project-directory) shift 2 ;;
        -*) shift ;;
        *) break ;;
      esac
    done
    csub="${1:-}"
    if [ $# -gt 0 ]; then shift; fi
    case "$csub" in
      ps)
        log "compose ps $*"
        if [ "${GATE_ON_CORE:-}" = 1 ]; then echo 4f2a9c1d7e3b; fi ;;
      exec)
        while [ $# -gt 0 ]; do
          case "$1" in
            -u|--user|-e|--env|-w|--workdir|--index) shift 2 ;;
            -*) shift ;;
            *) break ;;
          esac
        done
        if [ "${1:-}" != db ]; then
          echo "fake docker: no service ${1:-}" >&2
          exit 1
        fi
        shift
        pgrun "${GATE_COMPOSE_DB:?GATE_COMPOSE_DB}" "$@" ;;
      *)
        log "compose $csub $*"
        echo "fake docker: compose $csub isn't faked" >&2
        exit 1 ;;
    esac ;;
  *)
    log "$sub $*"
    echo "fake docker: $sub isn't faked" >&2
    exit 1 ;;
esac
`

// opsFakeAWS: s3://BUCKET/KEY is GATE_S3_ROOT/BUCKET/KEY.
const opsFakeAWS = `#!/usr/bin/env bash
set -u
printf '%s\n' "$*" >> "$GATE_LOG/aws.log"
s3path() { printf '%s/%s' "$GATE_S3_ROOT" "${1#s3://}"; }
if [ "${1:-}" != s3 ]; then echo "fake aws: only s3 is faked" >&2; exit 1; fi
sub="$2"
shift 2
args=()
while [ $# -gt 0 ]; do
  case "$1" in
    --storage-class|--sse|--sse-kms-key-id|--region|--profile|--endpoint-url|--acl|--expected-size|--content-type|--cache-control) shift 2 ;;
    --*) shift ;;
    *) args+=("$1"); shift ;;
  esac
done
case "$sub" in
  ls)
    dir="$(s3path "${args[0]}")"
    found=0
    if [ -d "$dir" ]; then
      for f in "$dir"/*; do
        [ -f "$f" ] || continue
        found=1
        printf '2026-12-10 03:15:01 %10d %s\n' "$(wc -c < "$f")" "${f##*/}"
      done
    fi
    [ "$found" = 1 ] || exit 1 ;;
  cp)
    src="${args[0]}"
    dst="${args[1]}"
    case "$src" in s3://*) src="$(s3path "$src")" ;; esac
    case "$dst" in s3://*) dst="$(s3path "$dst")"; mkdir -p "$(dirname "$dst")" ;; esac
    if [ ! -f "$src" ]; then
      echo "fatal error: An error occurred (404) when calling the HeadObject operation: Key does not exist" >&2
      exit 1
    fi
    cp "$src" "$dst" ;;
  *)
    echo "fake aws: s3 $sub isn't faked" >&2
    exit 1 ;;
esac
`

// opsFakeRsync: HOST:PATH is GATE_RSYNC_ROOT/HOST/PATH. Each listing and
// transfer is recorded in rsync-transfers.log.
const opsFakeRsync = `#!/usr/bin/env bash
set -u
printf '%s\n' "$*" >> "$GATE_LOG/rsync.log"
local_path() {
  case "$1" in
    /*) printf '%s' "$1" ;;
    *:*) printf '%s/%s/%s' "$GATE_RSYNC_ROOT" "${1%%:*}" "${1#*:}" ;;
    *) printf '%s' "$1" ;;
  esac
}
# group N: N with thousands separators, as rsync prints sizes.
group() {
  local n="$1" out=""
  while [ "${#n}" -gt 3 ]; do
    out=",${n: -3}$out"
    n="${n:0:${#n}-3}"
  done
  printf '%s%s' "$n" "$out"
}
list=0
paths=()
while [ $# -gt 0 ]; do
  case "$1" in
    --list-only) list=1; shift ;;
    -e|--rsh) shift 2 ;;
    -*) shift ;;
    *) paths+=("$1"); shift ;;
  esac
done
if [ "${#paths[@]}" = 0 ]; then echo "rsync: no source" >&2; exit 1; fi
if [ "$list" = 1 ] || [ "${#paths[@]}" = 1 ]; then
  src="$(local_path "${paths[0]}")"
  if [ ! -e "$src" ]; then echo "rsync: change_dir failed: No such file or directory (2)" >&2; exit 23; fi
  printf 'list %s\n' "${paths[0]}" >> "$GATE_LOG/rsync-transfers.log"
  if [ -d "$src" ]; then
    printf 'drwxr-xr-x %14s 2026/12/10 03:15:01 .\n' 4,096
    for f in "$src"/*; do
      [ -f "$f" ] || continue
      printf -- '-rw-r--r-- %14s 2026/12/10 03:15:01 %s\n' "$(group "$(wc -c < "$f")")" "${f##*/}"
    done
  else
    printf -- '-rw-r--r-- %14s 2026/12/10 03:15:01 %s\n' "$(group "$(wc -c < "$src")")" "${src##*/}"
  fi
  exit 0
fi
dst="$(local_path "${paths[${#paths[@]}-1]}")"
for src in "${paths[@]:0:${#paths[@]}-1}"; do
  from="$(local_path "$src")"
  if [ -d "$from" ]; then
    printf 'copy-dir %s\n' "$src" >> "$GATE_LOG/rsync-transfers.log"
    mkdir -p "$dst" || exit 23
    cp -R "$from"/. "$dst"/ || exit 23
    continue
  fi
  if [ ! -f "$from" ]; then echo "rsync: link_stat failed: No such file or directory (2)" >&2; exit 23; fi
  printf 'copy %s\n' "$src" >> "$GATE_LOG/rsync-transfers.log"
  to="$dst"
  if [ -d "$dst" ]; then to="$dst/${from##*/}"; fi
  if [ ! -d "$(dirname "$to")" ]; then echo "rsync: mkdir failed: No such file or directory (2)" >&2; exit 11; fi
  cp "$from" "$to" || exit 23
done
`

// opsFakeAge "encrypts" to a recipient by base64 under an age-like header,
// and decrypts only with an identity file naming that recipient.
const opsFakeAge = `#!/usr/bin/env bash
set -u
printf '%s\n' "$*" >> "$GATE_LOG/age.log"
decrypt=0 out="" in="" recipient="" identity=""
while [ $# -gt 0 ]; do
  case "$1" in
    -d|--decrypt) decrypt=1; shift ;;
    -r|--recipient) recipient="$2"; shift 2 ;;
    -i|--identity) identity="$2"; shift 2 ;;
    -o|--output) out="$2"; shift 2 ;;
    -*) echo "fake age: $1 isn't faked" >&2; exit 1 ;;
    *) in="$1"; shift ;;
  esac
done
if [ -z "$in" ]; then echo "fake age: give an input file" >&2; exit 1; fi
if [ "$decrypt" = 0 ]; then
  if [ -z "$recipient" ]; then echo "age: error: missing recipients" >&2; exit 1; fi
  { printf 'age-encryption.org/v1\n-> gate-fake %s\n---\n' "$recipient"; base64 -w0 < "$in"; echo; } > "${out:-/dev/stdout}"
  exit 0
fi
if [ ! -f "$identity" ]; then echo "age: error: reading identity file failed" >&2; exit 1; fi
want="$(sed -n 's/^# public key: //p' "$identity")"
got="$(sed -n '2s/^-> gate-fake //p' "$in")"
if [ -z "$want" ] || [ "$got" != "$want" ]; then echo "age: error: no identity matched any of the recipients" >&2; exit 1; fi
sed -n '4p' "$in" | base64 -d > "${out:-/dev/stdout}"
`

// opsFakeCurl records each call; a /healthz URL answers unless GATE_HEALTH
// says down.
const opsFakeCurl = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GATE_LOG/curl.log"
url=""
for a in "$@"; do
  case "$a" in http://*|https://*) url="$a" ;; esac
done
case "$url" in
  */healthz)
    if [ "${GATE_HEALTH:-up}" != up ]; then echo "curl: (7) Failed to connect" >&2; exit 7; fi ;;
esac
exit 0
`

// opsFakeDF reports GATE_DF_AVAIL_KB free and GATE_DF_USE percent used.
const opsFakeDF = `#!/usr/bin/env bash
avail="${GATE_DF_AVAIL_KB:-1000000000}"
use="${GATE_DF_USE:-10}"
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
n=0
for a in "$@"; do
  case "$a" in -*) continue ;; esac
  echo "gatefs 2000000000 1000000 $avail $use% /"
  n=$((n + 1))
done
if [ "$n" = 0 ]; then echo "gatefs 2000000000 1000000 $avail $use% /"; fi
`

// opsFakeOpenssl finds no certificate, so the certificate check is skipped.
const opsFakeOpenssl = `#!/usr/bin/env bash
exit 1
`

// opsFixture is a small database shaped like mcpkg's: a catalogue, applied
// migrations, and a table under row security whose policy and grant name the
// role {role}. Some rows hold text a dump parser could take for its own lines.
const opsFixture = `
CREATE TABLE schema_migrations (version text PRIMARY KEY);
INSERT INTO schema_migrations VALUES ('001_init.sql'), ('002_more.sql');
CREATE TABLE tools (id bigserial PRIMARY KEY, name text NOT NULL);
INSERT INTO tools (name) SELECT 'tool-' || g FROM generate_series(1, 25) g;
CREATE TABLE workspaces (id bigserial PRIMARY KEY, name text NOT NULL);
INSERT INTO workspaces (name) VALUES ('one'), ('two');
CREATE TABLE accounts (id bigserial PRIMARY KEY, email text NOT NULL);
INSERT INTO accounts (email) VALUES ('owner@gate.invalid');
CREATE TABLE notes (id bigserial PRIMARY KEY, workspace_id bigint NOT NULL, body text NOT NULL);
INSERT INTO notes (workspace_id, body) VALUES (1, E'two\nlines'), (1, E'a\ttab'), (2, E'\\.'), (2, 'plain');
CREATE TABLE labels (label text PRIMARY KEY);
INSERT INTO labels VALUES ('-- mcpkg-manifest rows public.labels 99');
ALTER TABLE notes ENABLE ROW LEVEL SECURITY;
CREATE POLICY notes_tenant ON notes FOR SELECT TO {role} USING (workspace_id = 1);
GRANT SELECT ON notes TO {role};
`

// opsJobsTable is the jobs table of migration 001, without its foreign key.
const opsJobsTable = `
CREATE TABLE jobs (
  id           BIGSERIAL PRIMARY KEY,
  stage        TEXT NOT NULL,
  tool_id      BIGINT NOT NULL,
  payload      JSONB NOT NULL DEFAULT '{}',
  state        TEXT NOT NULL DEFAULT 'queued',
  attempts     INT NOT NULL DEFAULT 0,
  max_attempts INT NOT NULL DEFAULT 3,
  run_after    TIMESTAMPTZ NOT NULL DEFAULT now(),
  locked_by    TEXT,
  locked_until TIMESTAMPTZ,
  last_error   TEXT,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
`

var opsDumpStamp = regexp.MustCompile(`mcpkg-[0-9]{8}T[0-9]{6}Z`)

// opsBox is the sandbox: a checkout with this repository's scripts/, the
// fakes, the fakes' remote storage, and the test server.
type opsBox struct {
	// dir is the checkout: scripts/, .env and backups/.
	dir string

	// bin holds the fakes.
	bin string

	// s3 holds the fake S3 buckets.
	s3 string

	// rsync holds the fake rsync hosts.
	rsync string

	// tag names the role, and prefixes the databases, that the gate creates.
	tag string

	bash string

	admin *sql.DB

	server *url.URL

	// pgEnv points psql and pg_dump at the test server.
	pgEnv []string
}

func newOpsBox(t *testing.T, kind string) *opsBox {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the ops scripts run on Linux")
	}
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set TEST_DATABASE_URL to run database integration tests")
	}
	b := &opsBox{dir: t.TempDir(), bin: t.TempDir(), s3: t.TempDir(), rsync: t.TempDir()}
	for _, tool := range []string{"bash", "psql", "pg_dump", "gzip", "base64", "timeout", "diff", "cmp"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("%s isn't installed on this runner, and the ops gates need it", tool)
			}
			t.Skipf("%s isn't installed", tool)
		}
		if tool == "bash" {
			b.bash = p
		}
	}
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	b.server = server
	password, _ := server.User.Password()
	port := server.Port()
	if port == "" {
		port = "5432"
	}
	b.pgEnv = []string{"PGHOST=" + server.Hostname(), "PGPORT=" + port, "PGUSER=" + server.User.Username(), "PGPASSWORD=" + password, "PGCONNECT_TIMEOUT=10"}
	if mode := server.Query().Get("sslmode"); mode != "" {
		b.pgEnv = append(b.pgEnv, "PGSSLMODE="+mode)
	}
	b.admin, err = db.Open(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	b.tag = "gate_" + kind + "_" + hex.EncodeToString(suffix)
	t.Cleanup(func() {
		b.dropAll(t)
		b.admin.Close()
	})

	scripts := filepath.Join("..", "..", "scripts")
	entries, err := os.ReadDir(scripts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.dir, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(scripts, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b.dir, "scripts", e.Name()), data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fakes := map[string]string{"docker": opsFakeDocker, "aws": opsFakeAWS, "rsync": opsFakeRsync, "age": opsFakeAge, "curl": opsFakeCurl, "df": opsFakeDF, "openssl": opsFakeOpenssl}
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(b.bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// opsRun is one run of a script: its output and exit, and the fakes' logs.
type opsRun struct {
	out string

	err error

	logs string
}

func (r opsRun) log(name string) string {
	b, err := os.ReadFile(filepath.Join(r.logs, name))
	if err != nil {
		return ""
	}
	return string(b)
}

// run runs scripts/name in the sandbox with a cron-like environment: PATH and
// HOME, the fakes' settings and the test server's PG* variables, and env.
func (b *opsBox) run(t *testing.T, name string, env ...string) opsRun {
	t.Helper()
	logs := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.bash, filepath.Join(b.dir, "scripts", name))
	cmd.Dir = b.dir
	cmd.Env = append([]string{
		"PATH=" + b.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + b.dir,
		"GATE_LOG=" + logs,
		"GATE_S3_ROOT=" + b.s3,
		"GATE_RSYNC_ROOT=" + b.rsync,
	}, b.pgEnv...)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return opsRun{out: string(out), err: err, logs: logs}
}

// createDB creates the database name on the test server and connects to it.
func (b *opsBox) createDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	ctx := context.Background()
	if _, err := b.admin.ExecContext(ctx, `CREATE DATABASE "`+name+`"`); err != nil {
		t.Fatal(err)
	}
	u := *b.server
	u.Path = "/" + name
	conn, err := db.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// fixture creates the role b.tag and a source database holding opsFixture.
func (b *opsBox) fixture(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	if _, err := b.admin.ExecContext(ctx, `CREATE ROLE `+b.tag+` NOLOGIN`); err != nil {
		t.Fatal(err)
	}
	name := b.tag + "_src"
	conn := b.createDB(t, name)
	if _, err := conn.ExecContext(ctx, strings.ReplaceAll(opsFixture, "{role}", b.tag)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	return name
}

// dropAll drops the databases and the role the gate created, as on a machine
// that never had them.
func (b *opsBox) dropAll(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	rows, err := b.admin.QueryContext(ctx, `SELECT datname FROM pg_database WHERE left(datname, $1) = $2`, len(b.tag), b.tag)
	if err != nil {
		t.Error(err)
		return
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Error(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Error(err)
	}
	rows.Close()
	for _, n := range names {
		if _, err := b.admin.ExecContext(ctx, `DROP DATABASE IF EXISTS "`+n+`" WITH (FORCE)`); err != nil {
			t.Error(err)
		}
	}
	if _, err := b.admin.ExecContext(ctx, `DROP ROLE IF EXISTS `+b.tag); err != nil {
		t.Error(err)
	}
}

// opsFiles lists the regular files in dir, sorted.
func opsFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(files)
	return files
}

// opsNewest is the newest dump in dir, by the timestamp in its name.
func opsNewest(t *testing.T, dir string) string {
	t.Helper()
	var newest string
	for _, f := range opsFiles(t, dir) {
		if opsDumpStamp.MatchString(filepath.Base(f)) {
			newest = f
		}
	}
	if newest == "" {
		t.Fatalf("no dump in %s", dir)
	}
	return newest
}

// opsOlderCopies puts a copy of each dump in dir under an older timestamp.
func opsOlderCopies(t *testing.T, dir string) {
	t.Helper()
	for _, f := range opsFiles(t, dir) {
		name := filepath.Base(f)
		if !opsDumpStamp.MatchString(name) {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		older := opsDumpStamp.ReplaceAllString(name, "mcpkg-20200101T000000Z")
		if err := os.WriteFile(filepath.Join(dir, older), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// opsGunzip is the text of a gzip file, every member of it.
func opsGunzip(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// opsLine is the first line of s that starts with prefix.
func opsLine(s, prefix string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// opsHasLine reports whether one of the lines of s is line.
func opsHasLine(s, line string) bool {
	for _, l := range strings.Split(s, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

// opsCutLine removes the line of text that starts at the first "\n"+prefix.
func opsCutLine(text, prefix string) (string, bool) {
	i := strings.Index(text, "\n"+prefix)
	if i < 0 {
		return text, false
	}
	start := i + 1
	end := strings.Index(text[start:], "\n")
	if end < 0 {
		return text, false
	}
	return text[:start] + text[start+end+1:], true
}

func TestM1_RestoreDrillCatchesABrokenRestore(t *testing.T) {
	b := newOpsBox(t, "h4")
	src := b.fixture(t)
	remote := filepath.Join(b.rsync, "gatehost", "srv", "backups", "mcpkg")
	if err := os.MkdirAll(remote, 0o700); err != nil {
		t.Fatal(err)
	}
	backup := b.run(t, "backup.sh", "GATE_COMPOSE_DB="+src, "BACKUP_S3_URL=s3://gate-bucket/drill", "BACKUP_RSYNC_HOST=gatehost:/srv/backups", "BACKUP_AGE_RECIPIENT="+gateRecipient)
	if backup.err != nil {
		t.Fatalf("backup.sh failed: %v\n%s", backup.err, backup.out)
	}
	dump := opsNewest(t, filepath.Join(b.dir, "backups"))
	sent := filepath.Base(opsNewest(t, remote))
	bucket := filepath.Join(b.s3, "gate-bucket", "drill")
	opsOlderCopies(t, bucket)
	opsOlderCopies(t, remote)
	identity := filepath.Join(b.dir, "age-identity.txt")
	if err := os.WriteFile(identity, []byte("# public key: "+gateRecipient+"\n# a stand-in identity for the fake age\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Each drill runs where the role the dump names doesn't exist, as on a
	// fresh machine.
	drill := func(t *testing.T, scenario string, env ...string) opsRun {
		t.Helper()
		b.dropAll(t)
		return b.run(t, "restore-drill.sh", append([]string{"GATE_DB_NAME=" + b.tag + "_" + scenario, "MCPKG_IMAGE=gate.invalid/mcpkg:drill"}, env...)...)
	}
	// complete checks the drill's database as the fake docker saw it just
	// before the drill removed it.
	complete := func(t *testing.T, r opsRun) {
		t.Helper()
		got := r.log("restored.txt")
		if got == "" {
			t.Errorf("NOT BUILT (M1, H4): the drill passed without restoring into a throwaway postgres container\n%s", r.out)
			return
		}
		for _, want := range []string{"policies 1", "rows tools 25", "rows workspaces 2", "rows accounts 1", "rows notes 4", "rows labels 1", "rows schema_migrations 2"} {
			if !opsHasLine(got, want) {
				t.Errorf("NOT BUILT (M1, H4): the drill passed, but the restored database lacks %q. It has:\n%s\nA restore without the roles the dump names loses their policies and grants, and psql carries on unless ON_ERROR_STOP is set.", want, got)
			}
		}
		if acl := opsLine(got, "acl notes "); !strings.Contains(acl, b.tag+"=r/") {
			t.Errorf("NOT BUILT (M1, H4): the drill passed, but the restored notes table lost its grant to %s: %q", b.tag, acl)
		}
	}
	// tampered puts an edited copy of the dump under s3://gate-bucket/prefix.
	tampered := func(t *testing.T, prefix string, edit func(string) (string, bool)) {
		t.Helper()
		text, ok := edit(opsGunzip(t, dump))
		if !ok {
			t.Fatalf("can't make the %s dump: the dump isn't laid out as pg_dump's", prefix)
		}
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(b.s3, "gate-bucket", prefix)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(dump)), buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("a good backup restores completely", func(t *testing.T) {
		r := drill(t, "good", "RESTORE_SRC=s3://gate-bucket/drill")
		if r.err != nil {
			t.Fatalf("the drill failed on a good backup: %v\n%s", r.err, r.out)
		}
		complete(t, r)
		if !strings.Contains(r.log("aws.log"), filepath.Base(dump)) {
			t.Errorf("the drill didn't fetch the newest dump, %s:\n%s", filepath.Base(dump), r.log("aws.log"))
		}
		if !strings.Contains(r.log("docker.log"), "migrate") {
			t.Errorf("the drill didn't run the migrations:\n%s", r.log("docker.log"))
		}
	})

	t.Run("the second provider's encrypted copy restores, listed without downloading", func(t *testing.T) {
		r := drill(t, "rsync", "RESTORE_SRC=gatehost:/srv/backups/mcpkg", "RESTORE_AGE_IDENTITY="+identity)
		transfers := r.log("rsync-transfers.log")
		if strings.Contains(transfers, "copy-dir ") {
			t.Errorf("NOT BUILT (M1, H4): the drill downloaded the whole backup directory to find the newest dump; list it with rsync --list-only:\n%s", transfers)
		}
		if n := strings.Count(transfers, "copy "); n != 1 || !strings.Contains(transfers, sent) {
			t.Errorf("NOT BUILT (M1, H4): the drill made %d file transfers; want one, of the newest dump %s:\n%s", n, sent, transfers)
		}
		if r.err != nil {
			t.Fatalf("the drill failed on the second provider's copy: %v\n%s", r.err, r.out)
		}
		complete(t, r)
	})

	t.Run("a statement that fails fails the drill", func(t *testing.T) {
		tampered(t, "broken", func(text string) (string, bool) {
			i := strings.Index(text, "\nCREATE TABLE ")
			if i < 0 {
				return text, false
			}
			return text[:i+1] + "SELECT gate_h4_no_such_function();\n" + text[i+1:], true
		})
		r := drill(t, "broken", "RESTORE_SRC=s3://gate-bucket/broken")
		if r.err == nil {
			t.Errorf("NOT BUILT (M1, H4): the drill passed a dump in which a statement fails; run psql with ON_ERROR_STOP=1, so any error fails the restore\n%s", r.out)
		}
	})

	t.Run("a dump that lost a row fails the drill", func(t *testing.T) {
		tampered(t, "lossy", func(text string) (string, bool) {
			i := strings.Index(text, "\nCOPY public.tools ")
			if i < 0 {
				return text, false
			}
			header := strings.Index(text[i+1:], "\n")
			if header < 0 {
				return text, false
			}
			row := i + 1 + header + 1
			end := strings.Index(text[row:], "\n")
			if end < 0 || strings.HasPrefix(text[row:], "\\.") {
				return text, false
			}
			return text[:row] + text[row+end+1:], true
		})
		r := drill(t, "lossy", "RESTORE_SRC=s3://gate-bucket/lossy")
		if r.err == nil {
			t.Errorf("NOT BUILT (M1, H4): the drill passed a dump that lost a tools row after the backup; compare the row counts with those recorded at dump time\n%s", r.out)
		}
	})

	t.Run("a dump that lost a policy fails the drill", func(t *testing.T) {
		tampered(t, "nopolicy", func(text string) (string, bool) {
			return opsCutLine(text, "CREATE POLICY ")
		})
		r := drill(t, "nopolicy", "RESTORE_SRC=s3://gate-bucket/nopolicy")
		if r.err == nil {
			t.Errorf("NOT BUILT (M1, H4): the drill passed a dump that lost its policy after the backup; compare the policy count with the one recorded at dump time\n%s", r.out)
		}
	})

	t.Run("the drill refuses to run on the core", func(t *testing.T) {
		r := drill(t, "core", "RESTORE_SRC=s3://gate-bucket/drill", "GATE_ON_CORE=1")
		if r.err == nil {
			t.Errorf("NOT BUILT (M1, H4): the drill ran on a machine that runs the compose db service, the core; it must refuse, since a restore can fill the core's disk (N43)\n%s", r.out)
		}
		if strings.Contains(r.log("aws.log"), " cp ") || strings.Contains(r.log("docker.log"), "postgres ") {
			t.Errorf("NOT BUILT (M1, H4): on the core, the drill fetched the dump or started postgres before refusing")
		}
	})

	t.Run("the drill refuses to fill the disk", func(t *testing.T) {
		r := drill(t, "disk", "RESTORE_SRC=s3://gate-bucket/drill", "GATE_DF_AVAIL_KB=1")
		if r.err == nil {
			t.Errorf("NOT BUILT (M1, H4): with 1 KB free, the drill ran anyway; it must refuse below 3x the dump's size\n%s", r.out)
		}
		if strings.Contains(r.log("aws.log"), " cp ") || strings.Contains(r.log("docker.log"), "postgres ") {
			t.Errorf("NOT BUILT (M1, H4): with 1 KB free, the drill downloaded the dump or started postgres before refusing")
		}
	})
}

func TestM1_SecondProviderBackupIsEncrypted(t *testing.T) {
	b := newOpsBox(t, "h5b")
	src := b.fixture(t)
	remote := filepath.Join(b.rsync, "gatehost", "srv", "backups", "mcpkg")
	if err := os.MkdirAll(remote, 0o700); err != nil {
		t.Fatal(err)
	}
	r := b.run(t, "backup.sh", "GATE_COMPOSE_DB="+src, "BACKUP_RSYNC_HOST=gatehost:/srv/backups", "BACKUP_AGE_RECIPIENT="+gateRecipient)
	if r.err != nil {
		t.Fatalf("backup.sh failed: %v\n%s", r.err, r.out)
	}
	dump, err := os.ReadFile(opsNewest(t, filepath.Join(b.dir, "backups")))
	if err != nil {
		t.Fatal(err)
	}
	sent := opsFiles(t, remote)
	if len(sent) == 0 {
		t.Fatalf("backup.sh sent nothing to BACKUP_RSYNC_HOST\n%s", r.out)
	}
	for _, p := range sent {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(got, dump) || bytes.HasPrefix(got, []byte{0x1f, 0x8b}) {
			t.Errorf("NOT BUILT (M1, H5): %s on the second provider is the plain gzip dump; encrypt it with age for BACKUP_AGE_RECIPIENT", filepath.Base(p))
		}
	}
	if !strings.Contains(r.log("age.log"), gateRecipient) {
		t.Errorf("NOT BUILT (M1, H5): backup.sh didn't encrypt for BACKUP_AGE_RECIPIENT; age ran with %q", r.log("age.log"))
	}

	// Without a recipient the second provider gets nothing, and the run fails
	// so that the backup-age alert fires.
	for _, p := range sent {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	r = b.run(t, "backup.sh", "GATE_COMPOSE_DB="+src, "BACKUP_RSYNC_HOST=gatehost:/srv/backups")
	if left := opsFiles(t, remote); len(left) != 0 {
		t.Errorf("NOT BUILT (M1, H5): with no BACKUP_AGE_RECIPIENT, backup.sh sent %d unencrypted file(s) to the second provider", len(left))
	}
	if r.err == nil {
		t.Errorf("NOT BUILT (M1, H5): with BACKUP_RSYNC_HOST but no BACKUP_AGE_RECIPIENT, backup.sh exits 0; it must fail, so the backup-age alert fires\n%s", r.out)
	}
}

func TestM1_AlertsAreExternalAndRecover(t *testing.T) {
	b := newOpsBox(t, "h5a")
	ctx := context.Background()
	jobsDB := b.tag + "_jobs"
	jobs := b.createDB(t, jobsDB)
	if _, err := jobs.ExecContext(ctx, opsJobsTable); err != nil {
		t.Fatal(err)
	}
	// Cron's environment has none of the settings: alerts.sh must read .env.
	settings := "ALERT_URL=" + gateAlertURL + "\nALERT_HEARTBEAT_URL=" + gateHeartbeat + "\nDOMAIN=" + gateDomain + "\n"
	if err := os.WriteFile(filepath.Join(b.dir, ".env"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.dir, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, "backups", "last-backup.ts"), []byte(strconv.FormatInt(time.Now().Unix(), 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	run := func(health string) opsRun {
		return b.run(t, "alerts.sh", "GATE_COMPOSE_DB="+jobsDB, "GATE_HEALTH="+health, "STATE_DIR="+state)
	}
	// posts is what reached ALERT_URL in a run.
	posts := func(r opsRun) string {
		var out []string
		for _, line := range strings.Split(r.log("curl.log"), "\n") {
			if strings.Contains(line, gateAlertURL) {
				out = append(out, line)
			}
		}
		return strings.Join(out, "\n")
	}
	pinged := func(r opsRun) bool { return strings.Contains(r.log("curl.log"), gateHeartbeat) }
	addJob := func(stage string) {
		t.Helper()
		if _, err := jobs.ExecContext(ctx, `INSERT INTO jobs (stage, tool_id, run_after) VALUES ($1, 1, now() - interval '2 hours')`, stage); err != nil {
			t.Fatal(err)
		}
	}

	r := run("up")
	if r.err != nil {
		t.Errorf("NOT BUILT (M1, H5): with every check passing, alerts.sh exits with %v, want 0\n%s", r.err, r.out)
	}
	if probe := "https://" + gateDomain + "/healthz"; !strings.Contains(r.log("curl.log"), probe) {
		t.Errorf("NOT BUILT (M1, H5): alerts.sh didn't probe %s (DOMAIN from .env); localhost:8080 isn't published on the host. curl ran with:\n%s", probe, r.log("curl.log"))
	}
	if !pinged(r) {
		t.Errorf("NOT BUILT (M1, H5): a run with every check passing must ping ALERT_HEARTBEAT_URL (from .env), the dead-man switch that notices when the core goes silent")
	}
	if p := posts(r); p != "" {
		t.Errorf("a run with every check passing sent alerts:\n%s", p)
	}

	r = run("down")
	if r.err == nil {
		t.Errorf("NOT BUILT (M1, H5): with healthz down, alerts.sh exits 0")
	}
	if !strings.Contains(posts(r), "healthz") {
		t.Errorf("NOT BUILT (M1, H5): with healthz down, no healthz alert reached ALERT_URL (from .env)\n%s", r.out)
	}
	if pinged(r) {
		t.Errorf("NOT BUILT (M1, H5): with healthz down, alerts.sh still pinged the dead-man switch")
	}

	r = run("down")
	if r.err == nil {
		t.Errorf("NOT BUILT (M1, H5): with healthz still down, alerts.sh exits 0; it must exit non-zero while any check fails, inside the repeat window too")
	}
	if p := posts(r); p != "" {
		t.Errorf("alerts.sh repeated an alert inside ALERT_REPEAT_HOURS:\n%s", p)
	}

	r = run("up")
	if r.err != nil || !pinged(r) {
		t.Errorf("NOT BUILT (M1, H5): once healthz recovered, alerts.sh exits with %v and pinged the dead-man switch: %v; want 0 and a ping", r.err, pinged(r))
	}

	r = run("down")
	if !strings.Contains(posts(r), "healthz") {
		t.Errorf("NOT BUILT (M1, H5): healthz recovered and failed again, but no new alert went out; recovery must reset the alert state")
	}
	run("up")

	// Heavy-stage jobs wait for spot workers, which are off by default.
	addJob("security")
	r = run("up")
	if r.err != nil || strings.Contains(posts(r), "queue") {
		t.Errorf("NOT BUILT (M1, H5): a security job waiting for the heavy workers, which are off, raised the queue alert (exit %v); alert only on stages whose workers are meant to run\n%s", r.err, r.out)
	}

	// The core's light worker is always meant to run.
	addJob("render")
	r = run("up")
	if r.err == nil || !strings.Contains(posts(r), "queue") {
		t.Errorf("NOT BUILT (M1, H5): a render job queued for two hours didn't raise the queue alert (exit %v)\n%s", r.err, r.out)
	}
	if _, err := jobs.ExecContext(ctx, `DELETE FROM jobs WHERE stage = 'render'`); err != nil {
		t.Fatal(err)
	}
	run("up")

	// While heavy workers are meant to run, their stuck jobs alert too.
	if err := os.WriteFile(filepath.Join(b.dir, ".env"), []byte(settings+"ALERT_QUEUE_STAGES=health,enrich,render,security,smoke\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = run("up")
	if r.err == nil || !strings.Contains(posts(r), "queue") {
		t.Errorf("NOT BUILT (M1, H5): with security in ALERT_QUEUE_STAGES, a security job queued for two hours didn't raise the queue alert (exit %v)\n%s", r.err, r.out)
	}
}
