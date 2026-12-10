# Deployment issues

Problems found while deploying mcpkg to AWS, with the output that shows each one. Code-review findings stay in `docs/ISSUES-NEW.md`; the issue numbers (N15 to N24) are the same in both files.

No secrets, account IDs or private keys belong in this file: the repository is public.

## Deployments so far

| Date (UTC) | Release | Boxes | Run from | Result |
|---|---|---|---|---|
| 2026-11-11 09:42 | `v0.1.0` (`a6dab94`) | core t4g.small on-demand, 2 × c7a.xlarge spot workers | Windows 11, Git Bash | Up. Needed four manual workarounds (N15 to N18). |
| 2026-11-11 10:44 | `v0.1.1` (`d0a207c`) | core only | Windows 11, Git Bash | Up on the first try with no workarounds. Database container untouched. |
| 2026-11-11 11:45 | `v0.1.2` (`fe01f26`, PR #2) | core and the remaining spot worker, in parallel | Windows 11, Git Bash | Up. Fixes N22, N20 and N24, all verified in production (see below). 328 wrongly failed tools re-queued. |
| 2026-11-11 12:32 | `v0.1.3` (`19fd7b8`) | core and the worker, in parallel | Windows 11, Git Bash | Up. Fixes N25, verified in production (see below). 355 `install_failed` tools queued for a new smoke test. |
| 2026-11-23 20:53 | `v0.1.3`, restored from snapshot | core only; no workers yet | Windows 11, Git Bash | Up. AWS had suspended the account (identity verification) and terminated both boxes; the core was relaunched from AWS's snapshot of its disk. See "Account suspension and restore". |
| 2026-11-24 10:53 | `v0.1.4` (`8c7ae64`) | core only; spot workers refused (N30) | Windows 11, Git Bash | Core up. Ships N26, N28 and N29. 9,330 jobs the full disk killed re-queued, plus 173 more `install_failed` smoke tests. No workers, so security and smoke are paused. See "`v0.1.4` deploy". |
| 2026-11-24 12:40 | `v0.1.5` (`5de9310`) | core only; still no workers (N30) | Windows 11, Git Bash | Up. Fixes N31 and N32, both verified in production. Database container untouched. See "`v0.1.5` deploy". |
| 2026-12-01 08:05 | `v0.1.5` (`5de9310`) | 2 × c7a.xlarge spot workers, both in us-east-1a | Windows 11, Git Bash | Up. AWS accepts spot launches again (N30). Both workers took security and smoke jobs within a minute. See "Workers back". |
| 2026-12-01 09:37 | `v0.1.5`, configuration only | core | Windows 11, Git Bash | Up on **https://mcpkglabs.com** (and www) with a Let's Encrypt certificate. HTTP redirects to HTTPS; the bare IP no longer serves the site. See "Domain and HTTPS". |
| 2026-12-01 10:01 | `v0.1.6` (`07d397c`) | core only, deployed from a separate checkout (`.wt/v016`) so the worker loops keep their `v0.1.5` checkout | Windows 11, Git Bash | Up. Fixes N34: home page server time from 3–5 s to about the same as `/healthz`. Workers stay on `v0.1.5` (the change is web-only). |
| 2026-12-01 15:21 | `v0.1.7` (`42b45a2`) | core only, deployed from a separate checkout (`.wt/sitefix`, own `.env` with v0.1.7 images); workers stay on `v0.1.5` | Windows 11, Git Bash | Up. Readable README tables, parsed front matter, badges load, "License not confirmed", honest labels; N35 fixed. |
| 2026-12-01 16:32 | `v0.1.8` (`68c7236`) | core only, from a separate checkout (`.wt/gateway`, own `.env` with v0.1.8 images and the OAuth client settings); workers stay on `v0.1.5` | Windows 11, Git Bash | Up. Sign-in with GitHub and Google, /privacy, gateway tables (004) and sessions (005) created, still empty. |
| 2026-12-01 17:16 | `v0.1.9` (`e70a15b`) | core only, from `.wt/gateway` (same `.env`, v0.1.9 images); workers stay on `v0.1.5` | Windows 11, Git Bash | Up. Management API under /api/v1/ (workspaces, invites, groups, connections, gateways, grants, access preview); row-level security on 10 tables. |
| 2026-12-01 19:01–19:04 | `v0.1.10` (`fb45b17`) | the 3 workers only, one at a time, from `.wt/workers` (worker `.env`, v0.1.10 images, no sign-in secrets); core stays on `v0.1.9` | Windows 11, Git Bash | Up. 4 smoke slots and 1 security slot per worker (was 2 and 2); restart-safe idle guard installed first. |
| 2026-12-02 06:25 | `v0.1.11` (`0a030a1`) | core only, from `.wt/gateway` (its `.env` now holds `CUSTODY_KEY`); workers stay on `v0.1.10` | Windows 11, Git Bash | Up after one retry (N39). Gateway call path, MCP OAuth, console, discovery mode, rate limits, N37/N38 fixes; migrations 007–009. |
| 2026-12-02 20:22 | `v0.1.13` (`dcfdc72`) | core only, from `.wt/gateway`; no workers running | Windows 11, Git Bash | Up, but the home page and `/api/stats` answered 500 (N40). Site redesign: sidebar dashboard with dialogs, toasts and inline errors; light/dark theme; brand gradient; new sign-in, account and consent pages; README tables scroll. |
| 2026-12-02 20:40 | `v0.1.14` (`94b6d15`) | core only, from `.wt/gateway` | Windows 11, Git Bash | Up. N40 fixed: home 200 in about 1.2 s, `/api/stats` 200. |

Site: `http://23.23.102.237` (plain HTTP, no domain yet). Checks after each deploy:

```
$ curl -fsS http://23.23.102.237/healthz
ok
```

## Status

| # | Severity | Issue | Status |
|---|---|---|---|
| N22 | **High** | Smoke installs fail for every npm and PyPI server under gVisor | Fixed in `v0.1.2`, verified in production |
| N20 | Medium | npm downloads API rate limits (HTTP 429) | Fixed in `v0.1.2`: 429s down from 293–465 to 62 per 10 minutes |
| N23 | Medium | Spot worker reclaimed 38 minutes after launch | **Open**: one worker left |
| N24 | Low | `status.sh` counts install failures as "broken" | Fixed in `v0.1.2` |
| N25 | Medium | Sandbox Python 3.11 fails packages that need Python 3.12 or newer | Fixed in `v0.1.3`, verified in production |
| N26 | Medium | Proxy blocks GitHub release downloads, so npm packages with prebuilt native modules fail to install | Fixed in `v0.1.4`; to verify on the first worker |
| N27 | Low | Smoke test picks a CLI entry point that prints help and exits, recorded as "broken" | **Open** |
| N28 | **High** | Worker disk fills with pulled OCI images; a full disk then kills thousands of jobs | Fixed in `v0.1.4`; 9,330 killed jobs re-queued; to verify on the first worker |
| N29 | Low | GitHub GraphQL sometimes returns an empty success response; all 25 tools in that batch fail once | Fixed in `v0.1.4`, live on the core: no empty-response errors in its first 30 minutes |
| N30 | **High** | Spot launches refused (`MaxSpotInstanceCountExceeded`) although the spot quota is 8 vCPUs, so there are no workers | Resolved 2026-12-01: spot launches succeed again (the quota case is still open) |
| N31 | Low | A health job dies when fetched text contains a NUL byte, which Postgres rejects | Fixed in `v0.1.5`, verified in production: all 3 READMEs saved |
| N32 | Low | `push.sh` uploads untracked and git-excluded local folders (`ops/`, `.wt/`) to the box | Fixed in `v0.1.5`, verified in production: no stray copies after the deploy |
| N33 | Low | A worker takes jobs before its egress proxy is up, so its first few sandbox jobs wait 10 minutes | **Open**: harmless, no attempts lost |
| N34 | Medium | Home page takes about 3 seconds of server time and loads the core box on every visit | Fixed in `v0.1.6`, verified in production |
| N35 | Medium | The first home-page visit after each minute waits for the snapshot rebuild (4.8 s to first byte) | Fixed in `v0.1.7`, verified in production |
| N36 | Medium | Smoke tests capped the scan at about 3,300 servers an hour (2 slots per worker) while security slots were about to sit idle | Fixed in `v0.1.10` (4 smoke, 1 security per worker) |
| N37 | Low | First home-page visit after every core restart took 17–19 s (snapshot built on demand) | Fixed in `v0.1.11`: built at server start (still slow for the first ~15 s after a restart) |
| N38 | Medium | Search for a broad term took about 3 s (42k matches ranked, then counted exactly) | Fixed in `v0.1.11`: count capped at 1,000+, popular searches cached 5 min (repeat "github": 3.2 s → 1.1 s) |
| N39 | Low | Core bootstrap failed: unattended-upgrades held the dpkg lock | Retried once the lock was free; bootstrap now waits for the lock (`9060c4a`) |
| N21 | Medium | Deploy gate skipped its checkout checks on Windows | Fixed in `879312b` |
| N15 | Medium | Git Bash rewrote AWS parameter names | Fixed in `879312b` |
| N16 | Medium | SSH key saved with Windows line endings | Fixed in `8aba0db` |
| N17 | Medium | Scripts checked out with Windows line endings | Fixed in `8aba0db` |
| N18 | Low | `python3` is the Microsoft Store alias on Windows | Fixed in `8aba0db` |
| N19 | Low | Parallel pushes race on `~/.ssh/known_hosts` | Fixed in `8aba0db` |
| N40 | High | After the v0.1.13 restart the home page and `/api/stats` answered 500: the per-source count in the catalog snapshot read about 2 GB of TOAST and took 44 s on a cold cache, past the snapshot's 30 s timeout | Fixed in `v0.1.14`: counted in the background at most hourly; snapshots use the plain counts (0.3 s) |
| N43 | High | The core's disk filled: 14 kept backups, old images and Caddy's unlimited log. Postgres could not write from 2026-12-06 17:00 UTC; `/healthz` answered 503 until space was freed | Space freed 2026-12-08 11:37 UTC; fix on branch `fix/n43-disk-full` |

## Open issues

### N22 (High): smoke installs fail for every npm and PyPI server under gVisor

**Symptom.** No npm or PyPI server has passed a smoke test. Only remote servers, which need no install, pass. Each failure is written to the catalog as `install_failed` and shows on the tool's public page.

```
 smoke_status   | method | count
----------------+--------+-------
 install_failed | npm    |    97
 install_failed | pypi   |    97
 skipped        | none   |    35
 auth_required  | remote |    14
 works          | remote |    10
 broken         | remote |     3
 broken         | oci    |     1
```

Every npm failure has the same cause:

```
install failed: exit status 1 | //registry.npmjs.org/exa-mcp-server failed, reason: getaddrinfo EAI_AGAIN egress-proxy
install failed: exit status 1 | /registry.npmjs.org/@hostinger%2fmcp failed, reason: getaddrinfo EAI_AGAIN egress-proxy
```

**Cause.** Install containers run on the internal `mcpkg-egress` network with `HTTPS_PROXY=http://egress-proxy:3128` (`internal/sandbox/docker.go` line 97). Docker resolves `egress-proxy` with its embedded DNS server, and that server does not answer inside gVisor (`runsc`). The same lookup on a worker, with the runner image:

```
SANDBOX_RUNTIME=runsc
SANDBOX_EGRESS_NETWORK=mcpkg-egress
SANDBOX_PROXY=http://egress-proxy:3128
--- proxy container networks: mcpkg-egress=172.18.0.2 mcpkg_default=172.19.0.3
runc   lookup egress-proxy -> 172.18.0.2      egress-proxy
runsc  lookup egress-proxy -> LOOKUP-FAILED
```

**Fix.** Give the `egress` network a fixed subnet and `egress-proxy` a fixed `ipv4_address` in `deploy/docker-compose.yml`. Have `DockerRunner.InstallArgs` add `--add-host egress-proxy:<that address>`, since gVisor does read `/etc/hosts`. Or set `SANDBOX_PROXY` to the IP literal. Then re-queue smoke for every tool with `smoke_status = 'install_failed'`.

Do not work around it with `SANDBOX_RUNTIME=` (plain `runc`). Workers hold the database password in `.env`, so a package that escapes the container could rewrite the catalog.

**How to verify the fix.** On a worker, the `runsc` lookup above returns the proxy address. Within an hour of redeploying, `works` grows for the `npm` and `pypi` methods.

**What was changed (PR #2).** A different route from the one proposed above, with no compose, network or `.env` change on the boxes. `DockerRunner` asks Docker which container on the egress network answers to the proxy name, and gives the sandbox `HTTPS_PROXY`/`HTTP_PROXY` with that address, so nothing inside the sandbox needs DNS. The address is cached for a minute and looked up again after any failed install. Setting `SANDBOX_PROXY` to an address still works and skips the lookup.

Two cases are now retried as infrastructure errors and no longer written to the tool's page as `install_failed`: the proxy cannot be found while the runtime is gVisor, or the install output shows the proxy itself was unreachable.

**Test.** The new CI job `sandbox-e2e` installs gVisor the way `bootstrap.sh` does, starts the proxy image on an internal network next to the default one, and installs `semver` (npm) and `wheel` (PyPI) in the sandbox. Run 43011725542, Docker 28.0.4, runsc release-20261102.0:

```
runc    by name:     install works
runc    by address:  installed semver@7.6.3, wheel==0.45.1
runsc   by name:     npm error request to https://registry.npmjs.org/semver failed, reason: getaddrinfo EAI_AGAIN egress-proxy
runsc   by address:  installed semver@7.6.3, wheel==0.45.1
```

The `runsc by name` line is the production failure, reproduced. This was not tested on the AWS worker itself.

**After deploying to the workers,** re-queue the tools that were marked wrongly (about 194 at the time of writing):

```
./scripts/mcpkg.sh enqueue -stage smoke -smoke-status install_failed
```

### N20 (Medium): npm downloads API rate limits

**Symptom.** The light worker on the core box logs a steady stream of:

```
level=WARN msg="rate limited" component=http host=api.npmjs.org status=429 until=2026-11-11T10:00:22Z
```

**What `v0.1.1` changed.** The health stage asks npm for up to 128 unscoped packages per request instead of one request per tool. Measured on the core box:

| 10-minute window | npm 429 warnings | Health checks completed |
|---|---|---|
| Before `v0.1.1` | 293 | about 4,550 |
| After `v0.1.1` | 465 | about 3,575 |

Share of checked npm tools that got a download count:

```
 utc_10min | npm_tools_checked | with_downloads | pct
-----------+-------------------+----------------+------
 10:00     |               419 |            395 | 94.3
 10:10     |               428 |            394 | 92.1
 10:20     |               421 |            384 | 91.2
 10:30     |               367 |            351 | 95.6
 10:40     |               431 |            392 | 91.0    <- v0.1.1 deployed at 10:44
 10:50     |               408 |            345 | 84.6
```

**Cause.** Most npm MCP packages are scoped, and npm's bulk endpoint does not accept scoped names:

```
 npm_tools | scoped | pct_scoped
-----------+--------+------------
     22339 |  12794 |       57.3
```

So more than half the lookups are still one request each. They are now sent back to back at the start of each batch of 25 tools, which is burstier than before. The worst second saw three 429 responses.

**Fix.** `httpx.New` already keeps a minimum gap between requests for `crates.io`, `pypi.org` and `api.github.com`, but has none for `api.npmjs.org`. Add one, for example one request per second, and keep the bulk path for unscoped names. Measure again with the coverage query in `docs/ISSUES-NEW.md` section 7.

**What was changed (PR #2).** `httpx.New` paces `api.npmjs.org` at one request per second. Demand is about 0.4 scoped lookups per second, so this spreads the bursts without slowing the stage. `NPM_API_GAP_MS` in `.env` overrides the gap without a release. npm does not publish the limit, so one per second is a first guess: after deploying to the core box, count the 429 warnings and run the coverage query again.

### N23 (Medium): spot worker reclaimed

```
LaunchTime              StateTransitionReason                          StateReason
2026-11-11T09:55:16Z    Service initiated (2026-11-11 10:33:45 GMT)    Server.SpotInstanceTermination
```

AWS reclaimed the worker 38 minutes after launch. Both workers had been placed in us-east-1a, which was not the cheapest zone at launch time:

```
us-east-1f   0.078700
us-east-1c   0.080500
us-east-1a   0.090500
```

Nothing was lost: the database is on the core box, and the worker's jobs go back to the queue when their leases expire. `~/.mcpkg/workers.list` on the deploying machine still lists the dead worker.

**Fix.** Let `launch.sh` pick the cheapest zone, or fall back across c7a, c6a and m7a. Drop dead entries from `workers.list`.

### N24 (Low): install failures counted as "broken"

`status.sh` printed `smoke: 10 works, 14 need key/auth, 198 broken`, which read as 198 broken servers. 194 of them were the sandbox install failures from N22. Report `install_failed` as its own count.

**What was changed (PR #2).** `mcpkg stats`, which `status.sh` prints, now reads `smoke: 10 works, 14 need key/auth, 4 broken, 194 install failed`. The home page still shows the two together as "fail to start".

## Fixed issues

All five were tested on Windows 11 with Git Bash against the real AWS account, then by the `v0.1.1` deploy, which needed no workarounds.

### N15: Git Bash rewrote AWS parameter names

```
$ aws ssm get-parameter --name /aws/service/canonical/ubuntu/server/24.04/stable/current/arm64/hvm/ebs-gp3/ami-id ...
aws: [ERROR]: An error occurred (ParameterNotFound) when calling the GetParameter operation
```

Git Bash turns arguments that start with `/` into Windows paths before they reach the native `aws.exe`. Fixed in `879312b`: `aws_` in `deploy/aws/lib.sh` sets `MSYS_NO_PATHCONV=1` for each AWS call only.

### N21: deploy gate skipped its checkout checks on Windows

The first fix for N15 exported `MSYS_NO_PATHCONV=1` for the whole script. That also stopped the `/c/...` path translation that the native `git.exe` needs, so the gate's "checkout is exactly `GATE_SHA` and clean" check silently returned early:

```
+ require_lf_scripts
+ command -v git
+ git -C /c/Users/.../crlf-old rev-parse --git-dir
+ return 0
```

The first deploy ran with the variable exported by hand, so those checks did not run then. The checkout was in fact clean at `v0.1.0`. After the fix in `879312b`, the gate refuses both cases on Windows:

```
xx this checkout is not at v0.1.0: run 'git checkout v0.1.0' first
xx uncommitted changes in the checkout: commit and push them so CI tests what you deploy
```

### N16: SSH key saved with Windows line endings

```
Load key "/c/Users/anwr/.ssh/mcpkg.pem": invalid format
ubuntu@23.23.102.237: Permission denied (publickey).
CR bytes: 8
```

The Windows AWS CLI prints the new key with CRLF line endings. Fixed in `8aba0db`: `ensure_key` strips `\r`. Tested by creating and then deleting a real key pair: 0 carriage returns, and `ssh-keygen -y` parses it.

### N17: scripts checked out with Windows line endings

Git for Windows defaults to `core.autocrlf=true` (`C:/Program Files/Git/etc/gitconfig`), and the repository had no `.gitattributes`. A normal clone gets CRLF scripts, and `push.sh` uploads the working tree as it is:

```
CR bytes in old clone push.sh: 67
```

Fixed in `8aba0db`: `.gitattributes` (`* text=auto eol=lf`), plus `require_lf_scripts`, which refuses an older CRLF clone:

```
xx Windows line endings in: .github/workflows/ci.yml .github/workflows/release.yml .golangci.yml deploy/Caddyfile deploy/aws/allow-my-ip.sh ...
```

A new clone with `core.autocrlf=true` now has 0 carriage returns in every script.

### N18: `python3` is the Microsoft Store alias

```
Python was not found; run without arguments to install from the Microsoft Store, or disable this shortcut from Settings > Apps > Advanced app settings > App execution aliases.
```

`require_green_ci` needs Python to read GitHub's check runs. Fixed in `8aba0db`: it falls back to `python` when `python3` does not run.

```
deploy gate green for v0.1.0: go, docker, bench-gate
```

### N19: parallel pushes race on `~/.ssh/known_hosts`

```
update_known_hosts: hostfile_replace_entries failed for /c/Users/anwr/.ssh/known_hosts: Permission denied
```

Harmless, but it appeared when two workers were pushed at once. Fixed in `8aba0db` with `UpdateHostKeys=no`. Five rounds of four parallel connections, each starting from an empty known-hosts file:

```
old: 6 known_hosts warnings in 5 rounds of 4 parallel connections
new: 0 known_hosts warnings in 5 rounds of 4 parallel connections
```

## `v0.1.2` deploy and production checks (2026-11-11 11:45 UTC)

CI on `fe01f26` was green for `go`, `docker`, `bench-gate` and the new `sandbox-e2e` job. The `release` workflow published all three images for amd64 and arm64. The core box and the worker were deployed in parallel with `GATE_SHA=v0.1.2 ./deploy/aws/push.sh`, and the database container was not restarted.

### N22: sandbox installs under gVisor

The install path, tested on the worker with the `v0.1.2` runner image under `runsc` on the egress network, with the proxy given by address as the new code does:

```
--- gVisor + proxy by address: npm
7.0.0                                   <- npm view is-number version
--- gVisor + proxy by address: PyPI
pypi http 200
--- host not on allowlist, through proxy (expect refusal)
example.com refused: <urlopen error Tunnel connection failed: 403 Forbidden>
--- direct, no proxy (expect no route)
direct refused: <urlopen error [Errno -3] Temporary failure in name resolution>
```

Smoke results in the first 20 minutes after the deploy. Before it, npm and PyPI had no `works` at all:

```
 method |   smoke_status    | count
--------+-------------------+-------
 npm    | broken            |    11
 npm    | install_failed    |     1
 npm    | needs_credentials |     3
 npm    | works             |     9
 pypi   | broken            |    13
 pypi   | install_failed    |     7
 pypi   | needs_credentials |     3
 pypi   | works             |     9
```

None of the new failures are the proxy problem. One PyPI failure with a DNS error, `iflow-mcp-asaotomo-fofamap`, was checked at 11:45:58, before the worker restarted on `v0.1.2` at 11:47:02. The others are dependency or build failures in the packages themselves, plus N25 below.

The tools that had been marked wrongly were re-queued on the core box:

```
$ ./scripts/mcpkg.sh enqueue -stage smoke -smoke-status install_failed
level=INFO msg=enqueued stage=smoke matched=328 new_jobs=328
```

They share the smoke queue (about 15,650 jobs) with everything else, so with one worker at two jobs at a time they are worked off over the following days, not hours.

### N20: npm pacing

| 10-minute window | npm 429 warnings | Health checks completed |
|---|---|---|
| Before `v0.1.1` | 293 | about 4,550 |
| After `v0.1.1` (batching only) | 465 | about 3,575 |
| After `v0.1.2` (batching plus one request per second) | 62 | about 2,450 |

Share of checked npm tools that got a download count: 95.2% to 98.6% per 10-minute window after `v0.1.2`.

To watch: health checks per 10 minutes were lower in the first window after `v0.1.2`. The cause is not measured. If it stays low, try `NPM_API_GAP_MS=500` in `.env` and compare.

### N24: install failures counted separately

```
smoke: 35 works, 50 need key/auth, 32 broken, 334 install failed; 7 blocked, 249 unmaintained
```

### N25 (Medium, open): sandbox Python is too old for some PyPI servers

The runner image has Python 3.11.2 (`uv 0.5.11`, Node `v22.23.4`). Packages that require Python 3.12 or newer fail to resolve and are recorded as `install_failed`, which reads as a broken package:

```
× No solution found when resolving dependencies:
╰─▶ Because the current Python version (3.11.2) does not satisfy Python>=3.12 and basic-memory==1.0.0
    depends on Python>=3.12, we can conclude that basic-memory==1.0.0 cannot be used.
```

6 of the 36 PyPI smoke results in the first 20 minutes after `v0.1.2` failed this way, about 1 in 6.

**Fix.** Install a newer Python into the runner image at build time (for example `uv python install 3.13 3.12`), and have the PyPI install use it: pass `--python 3.13`, or retry with a newer Python when uv reports `does not satisfy Python>=`. Then re-queue the affected tools with `enqueue -stage smoke -smoke-status install_failed`.

## `v0.1.3` deploy: N25 fixed (2026-11-11 12:32 UTC)

**Change** (`37285e2`, `19fd7b8`). The runner image ships uv-managed Python 3.12 and 3.13 next to the system Python 3.11. A PyPI install still tries 3.11 first, named explicitly, so packages that worked before install exactly as before. Only when uv reports that the package needs a newer Python does the install retry with 3.13, then 3.12. Any other failure stops at once with the original error.

**Caught in CI before release.** The first version never retried: uv wraps its message across lines, so the text did not match.

```
╰─▶ Because the current Python version (3.11.2) does not satisfy
    Python>=3.12 and django==6.0 depends on Python>=3.12, we can conclude
```

`19fd7b8` matches on whitespace-collapsed output. `sandbox-e2e` now installs `django==6.0` (requires Python 3.12 or newer) and checks that the retry happens for it and not for `wheel`:

```
installed wheel==0.45.1 under docker+runsc, bin=wheel
installed django==6.0 under docker+runsc, bin=django-admin
--- PASS: TestDockerInstallThroughProxy/pypi-needs-py312 (6.26s)
```

**Production checks on the worker.** The worker's runner image:

```
Python 3.11.2
cpython-3.13.1-linux-x86_64-gnu    (managed)
cpython-3.12.8-linux-x86_64-gnu    (managed)
cpython-3.11.2-linux-x86_64-gnu    /usr/bin/python3.11
```

The deployed install script, run the way the sandbox runs it (gVisor, egress network, proxy by address). `basic-memory` is a catalog server that had failed with the error above:

```
basic-memory==1.0.0: exit=0 in 28s, venv=Python 3.13.1, retried=1, bins=MCPKG_BINS=["basic-memory", "bm"]
wheel==0.45.1:       exit=0 in 1s,  venv=Python 3.11.2, retried=0, bins=MCPKG_BINS=["wheel"]
```

The run phase (gVisor, `--network none`, `--read-only`, all capabilities dropped) starts the server installed with 3.13:

```
$ /work/venv/bin/basic-memory --version
Basic Memory version: 1.0.0
```

**Re-queue.** Every tool marked `install_failed` now has a smoke job waiting:

```
level=INFO msg=enqueued stage=smoke matched=355 new_jobs=27
 install_failed_tools | with_smoke_job_waiting
                  355 |                    355
```

## Retries and queue order

- Failed installs are retried automatically every week. After rendering a tool, the pipeline schedules its next full check, smoke test included, seven days later (`recheck.health_every_days` in `pipeline.json`). This applies to every tool that is not blocked.
- Jobs queued by hand with `./scripts/mcpkg.sh enqueue` get priority 0, the lowest. New tools are ordered by popularity, and within a priority level older jobs go first, so re-queued failures run after everything already waiting and do not hold up the worker.

## Checks after `v0.1.3` (2026-11-11, about 13:00 UTC)

No errors or panics on either box since the deploy. The site returned no 5xx responses, and no sandbox containers or volumes were left behind. Core: disk 26% used, 1 GB of memory free, load 0.3. Worker: disk 32% used, load about 5 on 4 vCPUs, so the worker is fully busy and running more smoke jobs per worker would not help much. One security job died on `extract wheel: archive exceeds extraction limits`, which is the size cap working as intended.

Smoke results in the first 30 minutes after `v0.1.3`:

```
 npm    works 53   broken 13   needs_credentials 3   install_failed 7
 pypi   works  7   broken 33   needs_credentials 3   install_failed 3
 oci    works  3   broken  2
 remote works  4   broken  1   auth_required 8
```

### N26 (Medium): proxy blocks GitHub release downloads

npm packages with native modules (`better-sqlite3`, `keytar`) download a prebuilt binary from a GitHub release during install. GitHub now redirects release downloads to `release-assets.githubusercontent.com`, which is not on the allowlist, so the proxy refuses it. The install then falls back to compiling from source, which fails because the runner image has no compiler:

```
npm error path /work/app/node_modules/better-sqlite3
npm error command sh -c prebuild-install || node-gyp rebuild --release
npm error prebuild-install warn install tunneling socket could not be established, statusCode=403
```

Refused hosts in the proxy log since the deploy:

```
     13 release-assets.githubusercontent.com
      7 nodejs.org
```

`nodejs.org` is the source-build fallback fetching Node headers. It would not help without a compiler. Affected so far: 5 of 76 npm smoke results (about 7%), all marked `install_failed` although the package is fine.

**Fix.** Add `release-assets.githubusercontent.com` to the `registries` ACL in `sandbox/squid.conf`. It serves the same release files that `objects.githubusercontent.com` (already allowed) used to serve. Then release, deploy the worker, and re-queue with `enqueue -stage smoke -smoke-status install_failed`. Not needed: `nodejs.org` or a compiler in the runner image, which would widen the sandbox for the fallback path only.

### N27 (Low, open): CLI entry points that need a subcommand

Many of the 33 PyPI "broken" results are real package problems, such as a pydantic `TypeError` inside the package, or a tool that refuses to start without a `.gitignore`. Some, though, are command-line tools whose chosen entry point prints its help and exits, because the MCP server is behind a subcommand such as `serve` or `mcp`:

```
Commands: fetch  Fetch market data and save to CSV.  list-strategies ...  run  Run a backtest ...
```

These are recorded as `broken` ("server closed the connection") although the server may work. **Fix.** When the process exits after printing a command list, retry with the package's declared arguments from the registry entry, or with a common subcommand (`serve`, `mcp`, `stdio`), before deciding `broken`. Needs care to avoid running arbitrary subcommands.

## Account suspension and restore (2026-11-11 to 2026-11-23)

**What happened.** AWS suspended the account for identity verification at about 16:47 UTC on 2026-11-11. The site was unreachable from then on (checked from Hong Kong, India, Iran and Singapore). AWS terminated both instances, and their disks were deleted with them. The owner had the suspension lifted on 2026-11-23.

What survived, checked 2026-11-23 20:50 UTC:

```
instances:        none
EBS volumes:      none
snapshot:         snap-036446467042cadfe  30 GB  2026-11-11T16:58:07Z  "AWS EBS triggered volume snapshot"  (the core's disk)
Elastic IP:       23.23.102.237, not attached
security group:   sg-0db485a12b20b3ae3
key pair:         mcpkg
account:          Paid plan, active, $132.14 credits; November usage $2.00, all covered by credits
```

**Restore.** The core was rebuilt from the snapshot, with no changes to the code or `.env`:

1. Registered an arm64 AMI from the snapshot, with the boot settings of the official Ubuntu 24.04 arm64 image (UEFI, ENA, IMDSv2).
2. Launched a t4g.small from it in us-east-1f with the old private IP `172.31.76.5`, so the database binding (`DB_BIND`) and the workers' `DATABASE_URL` stay valid.
3. Attached the Elastic IP 23.23.102.237.
4. Updated `~/.mcpkg/core.env` with the new instance ID, removed the old SSH host key, and allowed SSH from the laptop's new IP.

Docker started the whole stack on boot. Postgres had been shut down cleanly before the snapshot, so it needed no recovery:

```
LOG:  database system was shut down at 2026-11-11 16:47:54 UTC
LOG:  database system is ready to accept connections
```

```
$ curl -fsS http://23.23.102.237/healthz
ok
 total  | fully_checked
 161958 |          6859
smoke: 1198 works, 493 need key/auth, 858 broken, 528 install failed; 25 blocked, 613 unmaintained
```

Discovery resumed by itself and added about 9,400 servers in its first run.

**Rules this adds.** Copy a database backup off AWS regularly: the only off-AWS copy was from the first hour. Keep the Elastic IP, because the site's address survived only because of it. A suspended account loses its instances; a snapshot is not guaranteed.

### N28 (High): worker disk fills, then a full disk kills thousands of jobs

**Evidence.** In the restored database, 9,494 security jobs and 1,278 smoke jobs were dead, all from a four-minute window just before the suspension:

```
 stage    | err                                                               | count | first_at            | last_at
 smoke    | sandbox infrastructure error: docker volume create: exit status 1 |  1278 | 2026-11-11 16:43:28 | 2026-11-11 16:47:50
 security | mkdir /tmp/mcpkg-sec-3436782377: no space left on device          |     1 | 2026-11-11 16:45:27 | 2026-11-11 16:45:27
 ... (about 9,480 more, one per temporary directory name)
```

The worker's 40 GB disk was 32% used at 13:00 and full by 16:43.

**Causes.**
1. Every smoke test of an OCI server runs `docker pull` on the server's image, and `Cleanup` removed only the job's containers and volume, never the image. 68 OCI servers had been tested, and their images filled the remaining 26 GB. 655 more OCI servers are queued.
2. Smoke treated sandbox infrastructure errors as "retry later", but the retry still used an attempt; security did the same for a full disk. Because every job failed instantly, each one used up its attempts within minutes and was marked dead.

**Fix** (`af90c76`, CI green):
- `DockerRunner.Cleanup` removes the job's OCI image afterwards. It is not forced, so an image another container still uses stays, and it never removes the runner image.
- Sandbox infrastructure errors and `ENOSPC` defer the job for 10 minutes through the existing rate-limit path, which gives the attempt back (`attempts = attempts - 1`). A sick worker now delays jobs instead of killing them.
- The pipeline's deferral warning includes the reason.

Tests: unit tests for the cleanup commands and for the deferral. `sandbox-e2e` pulls `busybox:1.36.1` as an OCI job and checks that `Cleanup` removes it, under runc and gVisor:

```
pulled and removed busybox:1.36.1 under docker
pulled and removed busybox:1.36.1 under docker+runsc
--- PASS: TestDockerInstallThroughProxy/oci-image-removed
```

**To finish.** Release `v0.1.4` (N26 + N28), deploy the core and relaunch the workers, then re-queue the jobs the full disk killed:

```sql
UPDATE jobs SET state = 'queued', attempts = 0, run_after = now(), last_error = NULL
WHERE state = 'dead'
  AND (last_error LIKE '%no space left on device%'
       OR last_error LIKE 'sandbox infrastructure error: docker volume create%');
```

### N29 (Low): empty GitHub GraphQL responses fail a whole batch

The health stage asks GitHub's GraphQL API about 25 repositories in one request. About 2% of these requests come back with a success status and an empty body, and the JSON decode then fails all 25 tools:

```
level=WARN msg="stage failed" stage=health tool=ai2finlive.ai2fin-tax-mcp attempt=1 err="github: unexpected end of JSON input"
```

Not a quota problem (4,928 of 5,000 GraphQL points left) and not new: 196 jobs hit it on 2026-11-11 before the suspension, 75 after the restore. No job has failed with it twice: each retries in a new batch and succeeds. Likely cause: GitHub's server-side time limit on these heavy queries, which also fetch README text.

**Fix** (`8c7ae64`, CI green). `queryWithSplit` retries an empty answer once, then splits the batch in half until the failing part is found, so only a repository that keeps getting empty answers fails. GitHub errors are tracked per repository; rate limits and other errors keep their whole-batch behaviour. Tests cover a one-off empty answer (2 calls, all 25 succeed), one repository that always gets empty answers (24 succeed, only it fails), and a 502 (no retry, no split).

## 30-minute watch of the restored core (2026-11-23 21:07 to 21:39 UTC)

`ops/monitor/watch.sh` (in the owner's git-ignored `ops/` folder) sampled the core box every 5 minutes and saved every container's full logs for each window. Result: **0 alerts, no redeploy needed.**

| Sample (UTC) | healthz | Health done / failed | New dead jobs | Disk | Memory free | Load |
|---|---|---|---|---|---|---|
| 21:07 | 200, 0.66 s | 800 / 50 | 0 | n/a | n/a | n/a |
| 21:12 | 200, 0.63 s | 775 / 0 | 0 | 29% | 1,038 MB | 0.35 |
| 21:17 | 200, 0.59 s | 926 / 24 | 0 | 29% | 1,042 MB | 0.33 |
| 21:22 | 200, 0.62 s | 700 / 0 | 0 | 29% | 1,018 MB | 0.42 |
| 21:28 | 200, 0.59 s | 900 / 0 | 0 | 29% | 1,037 MB | 0.50 |
| 21:33 | 200, 0.67 s | 925 / 0 | 0 | 29% | 1,014 MB | 0.62 |
| 21:38 | 200, 0.62 s | 800 / 50 | 0 | 29% | 1,018 MB | 0.35 |

No container restarted, nothing logged an error or a panic, and Caddy returned no 5xx. All health failures were N29. Other warnings, all handled by backoff: npm 429s (3 to 14 per 5 minutes, N20) and three GitHub 403 secondary rate limits. The first sample has no system figures because of a bug in the watch script (fixed): `docker compose exec` read the script's own stdin.

Without workers, the security queue grew from 58,482 to 63,797 as health checks finished. The catalog grew from 174,538 to 177,451 servers while discovery ran.

## `v0.1.4` deploy (2026-11-24 10:53 UTC)

Release `v0.1.4` on `8c7ae64` ships N26, N28 and N29. All three images are public for amd64 and arm64. The core runs it:

```
$ ./deploy/aws/ssh.sh core '... docker compose ps --format "{{.Service}} {{.Image}} {{.Status}}"'
caddy caddy:2.8-alpine Up 14 hours
db postgres:16-alpine Up About a minute (healthy)
scheduler ghcr.io/th-anwr/mcpkg:v0.1.4 Up About a minute
web ghcr.io/th-anwr/mcpkg:v0.1.4 Up About a minute (healthy)
worker-light ghcr.io/th-anwr/mcpkg:v0.1.4 Up About a minute
$ curl -fsS http://23.23.102.237/healthz
ok
```

The deploy restarted the database container, which came back healthy.

### Jobs the full disk killed (N28), re-queued

The UPDATE under N28 would fail on the `jobs_one_active` unique index wherever a tool already has a queued or running job for that stage. So the revival takes the newest dead job per tool and stage, and skips it if a newer job for that tool and stage is active or already done. A first version, with `OR` inside `NOT EXISTS`, ran for over two minutes on the t4g.small (there is no index on `tool_id`) and was cancelled. Rewritten as joins, it finishes in seconds.

Dry run, then the revival:

```
  stage   | dead_infra | revivable | tools
----------+------------+-----------+-------
 security |       9484 |      8052 |  9484
 smoke    |       1278 |      1278 |  1278

  stage   | revived
----------+---------
 security |    8052
 smoke    |    1278
```

The 1,432 skipped security jobs already have a newer job. Only 13 other dead jobs remain: 8 archives over the extraction limits, 2 killed `git clone` runs, and 3 health jobs (N31).

N26 failures queued for a new smoke test:

```
$ sudo /opt/mcpkg/scripts/mcpkg.sh enqueue -stage smoke -smoke-status install_failed
level=INFO msg=enqueued stage=smoke matched=528 new_jobs=173
```

Queue afterwards: security 149,523 queued, smoke 27,548, health 4,552.

### N29 on the core

In the 30 minutes after the deploy, the light worker logged 128 lines. All were INFO, and none was an empty-response error. That's a small sample; check again after a day.

### N30 (High, open): spot launches refused

```
$ ./deploy/aws/launch.sh worker
==> launching worker (c7a.xlarge, amd64) in us-east-1
aws: [ERROR]: An error occurred (MaxSpotInstanceCountExceeded) when calling the RunInstances operation: Max spot instance count exceeded
```

Both launches failed the same way, though nothing else is using the quota:

```
All Standard (A, C, D, H, I, M, R, T, Z) Spot Instance Requests     8.0  (AWS default 5.0)
Running On-Demand Standard (A, C, D, H, I, M, R, T, Z) instances   8.0
open or active spot requests: none
running instances: the core only (t4g.small, on-demand)
```

A c7a.xlarge needs 4 vCPUs, so two fit the quota, and spot worked on 2026-11-11. Most likely AWS has enforced a lower limit since it reinstated the account. At 11:00 UTC, 16 spot vCPUs were requested through Service Quotas (status PENDING).

Until a worker runs, security and smoke make no progress. Fallback, if the user agrees: one on-demand c7a.xlarge at $0.2053 an hour, about $4.93 a day. Only one fits next to the core under the 8-vCPU on-demand quota.

### N31 (Low): a NUL byte kills a health job

```
health | 3 | pq: invalid byte sequence for encoding "UTF8": 0x00 (22021)
```

Postgres text values can't hold a NUL byte, and jsonb can't hold `\u0000`. When a fetched value contains one, the whole save fails and the job dies after 3 attempts. All three failing tools have a README with raw NUL bytes on GitHub; they are not UTF-16, just stray bytes:

```
srimanikantaBattu/livekit-backend  README.md 7185 bytes, 19 NUL bytes
karlesmarin/synapse-protocol       README.md 1398 bytes, 40 NUL bytes
SAM-protocol/SAM-Protocol          README.md 6770 bytes, 1070 NUL bytes
```

**Fix (`5de9310`):** `store.UpdateFields` and `store.SaveStage`, which every stage saves through, now drop NUL bytes and replace invalid UTF-8 in text values and arrays. In JSON values they drop real NUL characters but keep an escaped literal `\u0000`. Large numbers stay exact. `TestSaveStageCleansText` saves a README, a description, categories, notes and a JSON result containing NUL bytes and invalid UTF-8 into Postgres. Takes effect with the next release; then re-queue the 3 dead health jobs.

### N32 (Low): the deploy uploads local files that are not in the repo

`push.sh` tarred the whole checkout except `.env`, `.git`, `bin` and `backups`. That also sent git-excluded local folders to `/opt/mcpkg` on the box: `ops/` (private notes, 16 files, the newest uploaded with `v0.1.4`) and `.wt/` (a worktree from 2026-11-11, 135 files). Nothing on the box used them.

**Fix (`5de9310`):** `push.sh` now uploads what `git ls-files --cached --others --exclude-standard` lists: tracked files plus new files git does not ignore. Anything ignored or git-excluded stays local. Outside a git checkout it falls back to the old tar. Checked locally: the archive holds the 138 tracked files plus the new test, none of `ops/`, `.wt/`, `.env`, `bin/`, `backups/` or `logs/`, and the scripts keep their executable bit. The stray `ops/` and `.wt/` copies were removed from the core box on 2026-11-24. The fix applies to deploys run from a checkout that contains it, so `v0.1.4` checkouts still use the old upload.

## `v0.1.5` deploy: N31 and N32 verified (2026-11-24 12:40 UTC)

Release `v0.1.5` on `5de9310`. The core runs it, and this deploy left the database container running. The new upload carried no `ops/` or `.wt/` (N32):

```
scheduler ghcr.io/th-anwr/mcpkg:v0.1.5 Up 15 seconds
web ghcr.io/th-anwr/mcpkg:v0.1.5 Up 16 seconds (healthy)
worker-light ghcr.io/th-anwr/mcpkg:v0.1.5 Up 16 seconds
$ ls -A /opt/mcpkg | grep -cE '^(ops|\.wt)$'
0
```

The 3 health jobs that died on NUL bytes (N31) were re-queued and finished within a minute. The READMEs saved without their NUL bytes, and the tools moved on to security:

```
   id   |               name                | readme_chars | has_fffd | last_health | security_queued
--------+-----------------------------------+--------------+----------+-------------+-----------------
  34229 | srimanikantaBattu/livekit-backend |         7163 | f        | continue    |               1
 129420 | karlesmarin/synapse-protocol      |         1323 | f        | continue    |               1
 133772 | SAM-protocol/SAM-Protocol         |         5676 | f        | continue    |               1

 dead_health
-------------
           0
```

## Workers back (2026-12-01)

AWS support said they were working on spot availability. The quota request (8 → 16 spot vCPUs) still shows `CASE_OPENED` and the quota still reads 8, but spot launches succeed again (N30). A retry script tried every 10 minutes (spot only) and deployed each worker as it started. Both worked on the first try:

```
2026-12-01T08:00Z LAUNCHED worker 18.234.242.134, deploying v0.1.5
2026-12-01T08:05Z DEPLOYED worker 18.234.242.134
2026-12-01T08:05Z LAUNCHED worker 3.230.151.86, deploying v0.1.5
2026-12-01T08:06Z DEPLOYED worker 3.230.151.86
2026-12-01T08:06Z DONE: 2 workers running
```

Within a minute each worker had two security and two smoke jobs running, and 66 jobs finished in the first few minutes, none dead:

```
  stage   | running | done_15m | retrying_15m | dead_15m | queued
----------+---------+----------+--------------+----------+--------
 security |       4 |       31 |            0 |        0 | 157913
 smoke    |       4 |       35 |            0 |        0 |  27536
```

Worker disks were at 18% and 19% of 38 GB. N26 and N28 still need checking as their jobs come up: npm packages with prebuilt native modules, and the worker disk staying flat while OCI images are pulled and removed.

Both workers landed in us-east-1a, so a single spot event can reclaim both (N23). The retry script now runs in keep-two mode for the length of the AWS sign-in (until about 19:10 UTC) and replaces and deploys any worker that spot takes back.

At 08:14 UTC the user approved two more spot workers once AWS raises the limit to 16 vCPUs, so the script now aims for four. A third launch is still refused (`MaxSpotInstanceCountExceeded`), so it retries every 10 minutes until about 19:14 UTC. Four workers cost about $9.60 a day on spot, which will trip the $6 daily budget alert.

#### Speed push with a spend cap (2026-12-01 08:40 UTC)

Goal from the owner: reach a full public launch as fast as possible, but keep 50–60% of the credits. AWS showed $130.55 remaining on 2026-12-01, so the push may spend at most about $55 (expected).

- **One on-demand c7a.xlarge worker** was added (us-east-1a). It is the only one that fits the 8-vCPU on-demand limit next to the core. The spot loop now counts spot workers only.
- **On-demand limit request, 8 → 24 vCPUs** (status `CASE_OPENED`, like the spot one). A second script watches the limit. If it rises, the script adds on-demand workers, but only as many as keep the expected total under $55 (with about 150k jobs left, that is 3 more). It then pulls every worker's hard stop in to the projected finish plus 15% and an hour.
- **Guards on every worker, enforced by the box itself** (they keep working after the operator's AWS sign-in expires): a systemd timer shuts the worker down after 60 minutes without a finished job, and another shuts it down at a hard deadline (2026-12-06 02:00 UTC for now). Workers terminate on shutdown, so their cost stops completely.

With 2 spot + 1 on-demand workers, the first pass should take about 4 days for about $43. The queue already takes popular tools first, so the ~20k notable tools (10+ stars or 100+ weekly downloads) are done within about 12 hours.

### N33 (Low, open): a worker takes jobs before its egress proxy is up

```
level=WARN msg="rate limited, deferring" stage=smoke job=310846 until=2026-12-01T08:15:12Z err="worker problem, retrying without using an attempt: sandbox infrastructure error: egress proxy: no container is running on network mcpkg-egress (is egress-proxy up?) ..."
worker-heavy started 08:05:12.647Z, egress-proxy started 08:05:12.766Z, first deferral 08:05:12.864Z
```

Both containers start together, and the worker claims its first sandbox jobs about 0.1 seconds before the proxy is attached to its network. Two smoke jobs on each worker waited 10 minutes. The N28 deferral did its job: no attempts were used. Fix when convenient: have the worker wait for the proxy at startup (compose `depends_on` with a health check), or treat "no container is running" as a short retry.

## Domain and HTTPS (2026-12-01)

The owner bought **mcpkglabs.com** at Hostinger. DNS: an A record for `@` pointing to `23.23.102.237`, and a CNAME `www` → `mcpkglabs.com`, with no AAAA record. In `.env`: `SITE_URL=https://mcpkglabs.com`, `DOMAIN="mcpkglabs.com, www.mcpkglabs.com"`, and `META_NAMESPACE=com.mcpkglabs` (it was the placeholder `local.mcpkg`; it is only used in API responses). Then `GATE_SHA=v0.1.5 ./deploy/aws/push.sh core`:

```
$ curl -fsS https://mcpkglabs.com/healthz
ok
$ curl -s -o /dev/null -w '%{http_code} %{redirect_url}' http://mcpkglabs.com/
308 https://mcpkglabs.com/
issuer=C=US, O=Let's Encrypt, CN=YE2   subject=CN=mcpkglabs.com   notAfter=Mar  1 08:37:15 2027 GMT
API _meta key: "com.mcpkglabs/trust"
```

Caddy renews the certificate by itself. `www` got its certificate a few seconds later.

### N34 (Medium, open): the home page is slow

The home page took 3.0–5.3 seconds of server time, and a handful of visits pushed the t4g.small's load to 4–10. It runs seven queries over the whole `tools` table (185k rows) on every visit, with no caching:

```
stats counts                         147 ms
per-source counts (jsonb_object_keys) 1103 ms   <- not shown on any web page; only `mcpkg stats` uses it
top 8 by score: count + page         176 + 153 ms
recent 8: count + page               144 + 156 ms
category counts                      185 ms
```

Fix: compute per-source counts only for the CLI, and cache the home page's data for a minute or so. That should bring the page well under 100 ms on most visits, and it needs a release.

### N34 fixed in `v0.1.6` (2026-12-01 10:01 UTC)

The home page, `/api/stats` and `/llms.txt` now share one catalog snapshot, rebuilt at most once a minute (`07d397c`, CI green, test `TestCatalogSnapshotIsShared`). Measured from the owner's laptop in India after the deploy:

```
/healthz:   connect 0.280s, tls 0.567s, first byte 0.836s
/:          connect 0.274s, tls 0.557s, first byte 0.820s   (before: 3.0–5.3 s of server time)
/api/stats: connect 0.283s, tls 0.577s, first byte 0.851s
core load average afterwards: 0.39
```

The home page now answers as fast as `/healthz`. What's left is about three round trips of ~280 ms between India and us-east-1. The first visit after each minute waits for the rebuild (about 1–2 s; 6.8 s on the very first visit after the restart, with cold caches). A CDN in front of the site would cut the remaining distance for visitors far from Virginia.

### N35 (Medium): the home page still stalls once a minute; README and label fixes

Measured 2026-12-01 14:28 UTC from India with `curl`, two runs each:

```
/                          first byte 4.79 s, then 0.84 s   (snapshot rebuilt inside the request)
/tool/hhc-doc-mineru-mcp   first byte 0.84-0.88 s
/search?q=github           first byte 2.9-3.1 s             (about 2.4 s of server time; next to fix)
```

Fixed on branch `fix/site-readme-render` (not merged or deployed yet):

- **N35:** once a snapshot exists, a stale one is served at once while a single background rebuild runs. Only the first request after a restart waits.
- **Crushed README table columns (SITE-01):** `.markdown { overflow-wrap: anywhere }` let the browser's table layout shrink a column to one character. It is now `break-word`, and each table sits in its own labelled scroll region. Checked on the live DOM: `aws_refresh_if_expiring_soon` was split over about 5 lines at 360 px and 2 lines at 688 px; it now stays on one line, with no page-wide overflow.
- **Broken badges (SITE-02):** our own CSP `img-src` allowlist blocked `static.pepy.tech`, Colab and jsDelivr images. The allowlist now lives in one list shared by the CSP and the renderer, with reviewed badge hosts added. Any other image renders as a labelled text chip instead of a broken image.
- **Giant `name: mineru ...` heading (SITE-03):** leading YAML front matter was rendered as a rule plus a Setext heading. It is now parsed and kept in a collapsed "README metadata" block.
- **`NOASSERTION` license badge (SITE-07):** it now shows "License not confirmed", and the GitHub GraphQL health path no longer stores it.
- **Overclaiming labels (SITE-05/06):** "Works" is now "Discovery passed" (the server started in the sandbox and answered `tools/list`). The headline and "Top verified" no longer claim blanket checks. The home page shows fully-checked and waiting counts, with the snapshot time.

### v0.1.7 deploy (2026-12-01 15:21 UTC)

Core only, deployed from a separate checkout (`.wt/sitefix`, with its own `.env` set to the v0.1.7 images). Workers stay on `v0.1.5`.

The first gated attempt stopped at 15:19Z with "GATE_SHA=v0.1.7 is not a commit in this checkout": the new tag hadn't been fetched into that worktree. Nothing was deployed. After `git fetch --tags origin` the gate passed (go, docker, bench-gate) and the core came up at 15:21Z.

Checked in production:

```
first visit after restart     18.3 s to first byte (snapshot built once, while workers load the database)
next visit                     0.83 s
after the snapshot expired     0.83-0.86 s, three visits 15:23:24-26   (N35: was 4.8 s once a minute)
tool page                      0.91 s
```

- Home page: new headline, plus "passed MCP discovery", "still waiting for checks" and "Top scored".
- `hhc-doc-mineru-mcp` README: front matter sits in a collapsed block, 7 tables are in scroll regions, the pepy Downloads badges load (the CSP now allows them), and the license reads "License not confirmed" instead of `NOASSERTION`.

Follow-up: the very first visit after a restart still waits for the snapshot build. Building it once at startup would remove that wait.

### v0.1.8 deploy (2026-12-01 16:32 UTC)

Core only, from a separate checkout (`.wt/gateway`). Its `.env` holds the v0.1.8 images, the OAuth client settings from the owner's private `ops/oauth.env`, and a new random `SESSION_SECRET`. Workers stay on `v0.1.5`.

The gate passed (go, docker, bench-gate). Migrations 004 (gateway tenancy) and 005 (sessions) applied; both tables are still empty.

Checked in production:

- `/signin` offers GitHub and Google. `/account` sends signed-out visitors to `/signin`. `/privacy` is up and linked from the footer.
- Starting sign-in with GitHub redirects to github.com with the callback `https://mcpkglabs.com/auth/github/callback`.
- Starting sign-in with Google redirects to accounts.google.com with PKCE (S256) and the callback `https://mcpkglabs.com/auth/google/callback`.
- The owner signed in with both GitHub and Google (16:40Z). Production has one account per provider, each with a verified email, and sign-out removed the sessions.
- The first home-page visit after the restart took 17.3 s while the snapshot was built (the follow-up noted under v0.1.7).

CI note: the golangci-lint check ST1003 reported `fakeIdP` in one run and the `IdP` fields only in the next, so one change took two fix-ups (`b6de8fa`, `68c7236`).

### v0.1.9 deploy (2026-12-01 17:16 UTC)

Core only, from `.wt/gateway` (the same `.env`, with v0.1.9 images). Workers stay on `v0.1.5`.

Before shipping, we checked that the app's database role can create roles. All 12 app connections use the database superuser, so migration 006 could create `mcpkg_tenant`. The release commit `e70a15b` merges `main`'s two docs commits into the CI-green API commit `80630e5`; `main`'s own CI passed on it before the gate ran.

Checked in production:

- Migration 006 applied. `mcpkg_tenant` exists, and 10 tables have row-level security.
- `GET /api/v1/me` without a session answers 401. A cross-site `POST /api/v1/workspaces` answers 403.
- `/api/v1/` sends no `Access-Control-Allow-Origin` header; the public `/api/search` still sends `*`.
- `/signin` and `/privacy` still answer 200.
- The first home-page visit after the restart again took 18.9 s (the snapshot follow-up from v0.1.7).

### N36: smoke tests were the bottleneck; v0.1.10 on the workers (2026-12-01 19:04 UTC)

Measured at 18:43Z on the core database:

- In the past hour: 3,313 smoke, 14,146 security, 3,313 render and 3,315 enrich jobs finished.
- In the queue: 114,265 smoke jobs and 24,728 security jobs. The security queue would have drained in about 2 hours, leaving its slots idle.
- The hourly dip to 2,563 at 16:00 was the v0.1.8 core restart; the next hour caught up with 6,226.
- Of the 1,460 dead jobs, 1,432 are old "no space left on device" failures, and every one has a newer job for the same tool and stage. The rest are genuine: oversized archives (18) and git clones killed or failed (about 10).
- The 46,736 queued health jobs are scheduled weekly re-checks, not a backlog.
- Workers had disk at 16–20%, memory about 1.4 of 7.7 GB, and load 3–4 on 4 vCPUs.

Fix: `pipeline.json` now gives each heavy worker 4 smoke slots and 1 security slot (`fb45b17`), released as `v0.1.10` and deployed to the 3 workers one at a time.

Before the deploy, the idle guard on each worker was changed. It stopped a box after 60 minutes with no `stage done` in the container logs, and a redeploy recreates the container and empties its logs. It now skips containers younger than 70 minutes. The private `ops/scale/guard.sh` installs the same version.

Right after the deploy (19:04Z), each worker ran 4 smoke and 1 security jobs, and no jobs died. Load rose to 6.7–10 on 4 vCPUs while memory stayed near 1 GB. Smoke throughput still needs measuring over a full hour, because the mix of quick skips and real installs varies.

### N37 and N38: cold home page and slow search (2026-12-02)

**N37.** After the v0.1.8 and v0.1.9 restarts, the first home-page visit took 17.3 s and 18.9 s, because the first catalog snapshot was built inside that request. `serve` now builds it in the background at startup (`f9199a4`).

**N38.** `EXPLAIN ANALYZE` on production showed that "github" matches 42,074 listed servers. Ranking them used a parallel sequential scan: 1,257 ms, with 31,593 of about 65,000 buffers read from disk on the 2 GB core. The exact `count(*)` repeated the same scan, so a search took about 2.4 s on the server.

Fix (`1c5088f`):
- The count stops at 1,001 rows. The page shows "1,000+" and the JSON API returns `total_is_lower_bound`.
- Repeated searches are served from a bounded 5-minute in-memory cache.

A narrower search table would make the first, uncached ranking faster too; that's left for later.

### N36 follow-up: the first hour with 4 smoke slots (19:06–20:06 UTC, 2026-12-01)

- 19,019 servers were fully checked in the hour (before: about 3,300 an hour). 19,023 smoke, 12,380 security, 19,019 render and 19,020 enrich jobs finished.
- Smoke results that hour:

| Result | Count |
|---|---|
| skipped (no installable package; finishes at once) | 13,789 |
| works | 2,356 |
| broken | 1,988 |
| auth_required | 492 |
| needs_credentials | 265 |
| install_failed | 128 |

- Failure rate: 46% of real starts were broken, the same share as across the catalogue before the change. No job died, and only one security job retried, so the higher load isn't causing timeouts.
- Load was 7.7–10.5 on 4 vCPUs.
- Totals: 72,596 of 185,930 servers checked (39%), with 104,925 smoke and 8,229 security jobs queued. That's about 6 hours more at this mix, or up to about 20 hours if the rest are mostly real installs.

### v0.1.11 deploy (2026-12-02 06:25 UTC) and N39

Core only, from `.wt/gateway` at the release commit. Its `.env` holds the OAuth client settings and the new `CUSTODY_KEY` (base64 of 32 random bytes, generated locally and never printed; private backup in `~/.mcpkg/`). The workers stay on `v0.1.10`.

**N39.** The first attempt (06:23Z) passed the gate and uploaded the code, then failed at bootstrap's `packages` step with "Could not get lock /var/lib/dpkg/lock-frontend", held by `unattended-upgrades`. The running containers were untouched. Once the lock was free, the second attempt succeeded at 06:25Z. Bootstrap now sets `DPkg::Lock::Timeout` and waits for the locks (`9060c4a`).

Checked in production:
- Images: `mcpkg:v0.1.11`. Migrations 006–009 applied. Row-level security is on `connection_credentials`, `gateway_tokens` and `invocations`. The OAuth tables and `gateways.tool_mode` exist.
- `/.well-known/oauth-authorization-server` names `https://mcpkglabs.com` as issuer, with S256 PKCE. An unknown gateway's resource metadata returns 404.
- `POST /mcp/<gateway>` without a token answers 401 with `resource_metadata`.
- `/console` sends signed-out visitors to sign-in. `/invite` and `/privacy` answer 200; `/api/v1/me` answers 401.
- Search "github": 3.16 s uncached, 1.09 s cached. The API reports `total_is_lower_bound`.
- Home page: 15.9 s for a request a few seconds after the restart, while the warm-up was still running; 0.89 s right after.

**Workers.** The 2 spot workers had stopped overnight (they were no longer listed, so AWS didn't say why; most likely spot reclamation). At 06:23Z two new spot workers were launched (owner-approved, about US$0.18/hour). They were deployed with `v0.1.10` and given the restart-safe idle guard plus the 2026-12-06 02:00 UTC hard stop. All 3 workers were running 4 jobs each at 06:28Z. The catalogue was 60% checked (111,247 of 186,446).

### v0.1.13 and v0.1.14 deploys, N40 (2026-12-02 20:22 and 20:40 UTC)

`v0.1.13` shipped the site redesign: a sidebar dashboard (overview with setup checklist, connections, gateways, access with one-click fixes in Check access, clients, usage, settings), dialogs for every create action, toasts for one-click actions and errors under the form that caused them, a light/dark toggle, a brand gradient, redesigned sign-in, account and consent pages, and README tables that scroll inside their own box.

After the restart, the home page and `/api/stats` answered 500 after 31 s. The web log showed `catalog snapshot warm-up failed: canceling statement due to user request`. Timing each part of `Store.Stats` on the box: the filtered counts took 0.33 s, but `SELECT k, count(*) FROM tools, jsonb_object_keys(sources) k GROUP BY k` took 43.7 s. It reads every tool's `sources` document from TOAST (`tools` is 2.6 GB with TOAST, 469 MB without), which no longer fits the 1.8 GB box's page cache. The snapshot gives up after 30 s, and the restart had dropped the snapshot built earlier from a warm cache, so any restart would have hit this. Each failed home request also re-ran the 44 s scan.

Fix (`94b6d15`, `v0.1.14`): `Store.Counts` returns the plain counts and `Store.SourceCounts` the breakdown. The server refreshes the breakdown in the background at most once an hour, with a 5-minute timeout, and snapshots never wait for it (`BySource` in `/api/stats` is null until the first count finishes). Before, the breakdown ran with every snapshot rebuild, up to once a minute. After the deploy: home 200 in about 1.2 s, `/api/stats` 200.

Follow-up worth doing: keep the source names in a small indexed column (or `text[]`) maintained by discovery, so the breakdown doesn't need TOAST at all.

### N41: most "broken" results came from our checker, not the servers (2026-12-02)

The first full pass ended around 12:00Z on 2026-12-02. Of the 25,861 tools that failed to start, almost all were tested on December 1–2, after the deployment fixes. Two causes were ours:

- **mcp 2.x.** About 6,900 Python servers declare `mcp` without an upper bound. Fresh installs now get version 2 of the Python SDK, which removed `mcp.server.fastmcp`, the low-level `Server` decorators and some exports. Typical errors: "No module named 'mcp.server.fastmcp'" (5,331) and "'Server' object has no attribute 'list_tools'" (960). These servers also break for users who install them today, but they work with `mcp<2`.
- **Rate limits.** About 1,600 remote servers answered HTTP 429 (Cloudflare error 1015). 1,556 of them are subdomains of one platform, `usefulapi.io`, which every smoke slot called at once.

Separately, 1,432 security scans died on 2026-11-11 with "no space left on device" (N28) and were never retried, and 355 smoke results predate the 2026-11-24 fixes.

**Fix (branch `fix/checker-retries`).** When a Python server fails with one of the mcp 2.x errors, the smoke test installs it again with `mcp<2`. If it then starts, the result records the pin and the install commands use `uvx --with 'mcp<2' …`, with a warning saying why. Remote checks to one site (the last two labels of the host) are spaced 5 s apart on each worker. A 429 pauses that site for 2 minutes and puts the check back in the queue without using an attempt, up to 3 times; after that the tool is marked "skipped" ("the host kept rate-limiting our checks"), not "broken". Once the fix is released, the affected jobs are queued again.

### N42: one server's smoke check held every smoke slot of both workers for six hours (2026-12-03)

The N41 re-run stopped making smoke progress at about 07:05Z with 4,911 checks left. Nothing moved until the workers' 13:00Z hard stop. One job, the smoke check of `design-mcp` (job 1221515), had been taken 8 times, and every time it held a smoke slot for good: two workers with four slots each is eight slots. The worker still up had four containers running for 6–7 hours, all `-pin` retries of that server (`/work/venv/bin/design` with `mcp<2`). Its security stage kept going, so the idle guard never fired. The other worker stopped answering SSH by 12:53Z. The cause is unconfirmed: the AWS session had expired, so its state could not be checked.

Three gaps let it happen:

- **Writes to a server ignored the deadline.** The stdio client sends its requests, and its answers to the server's requests, with a plain blocking `Write`. A server that stops reading its stdin fills the pipe, and that write never returns, so the check never reaches the code that removes its container. This is the most likely cause: the containers were never removed, so that code never ran. The workers were gone before a goroutine dump could confirm it.
- **Nothing cut off a check stuck past its deadline,** and the `docker rm -f` calls that stop and clean up a job had no timeout.
- **The lease reaper re-queued a job however many attempts it had used.** This one was at 8 of 3, so a job that hangs every worker that takes it ends up holding every slot.

**Fix (branch `fix/sandbox-hang`).**

- Writes to a server give up when the check's context ends.
- A smoke check still running 20 s after its deadline has its containers removed, which ends the docker CLI under it. The job then fails instead of recording a result.
- `Process.Close` gives up 30 s after stopping a server, and the docker stop and cleanup calls time out after 2 minutes.
- The reaper marks a job dead when its lease expires on its last attempt. The scheduler's stale re-check enqueues the tool again later.

### N43 (High): the core's disk filled and stopped the database (2026-12-06 to 12-08)

From about 17:00 UTC on 2026-12-06 the core's 29 GB disk was full. Postgres failed with `could not extend file "base/16384/16526": No space left on device`, and later stayed in crash recovery. When this was found on 2026-12-08, `/healthz` answered 503 `db down` and `/search` 500, while the home and sign-in pages still answered 200. The 03:15 UTC backups on 12-07 and 12-08 were empty files.

What filled the disk:

| What | Size | Cause |
|---|---|---|
| `/opt/mcpkg/backups` | 12 GB | `scripts/backup.sh` keeps the newest 14 dumps on the same disk. The dump grew from 0.75 GB on 12-01 to 1.33 GB on 12-03. |
| Old `ghcr.io/th-anwr/mcpkg` images | 4.3 GB | 16 old versions; no deploy step removes them |
| Caddy's container log | 2.3 GB | The `caddy` service doesn't merge `*app`, so it has none of the `max-size: 20m` log limits |
| Database volume | 4.6 GB | `tools` 2.9 GB, `check_runs` 1.1 GB |

**Recovery, with the owner's OK (2026-12-08, 11:30–11:40 UTC).**

- Deleted 13 backup files: the 11 dumps from 2026-11-11 to 12-03 and the 2 empty ones. Kept 12-04, 12-05 and 12-06; each decompresses to the end of the dump.
- Removed the 16 old images and a dangling `postgres` image. `v0.1.18` stays for a rollback.
- Emptied Caddy's log.

The disk went from 100% to 51% used (14 GB free). Postgres finished crash recovery by itself at 11:37:13 UTC, so nothing was restarted. `/healthz` and `/search` answer 200, and web and db report healthy.

**Fix (branch `fix/n43-disk-full`).**

- `scripts/backup.sh` keeps 3 dumps (`BACKUP_KEEP`), skips the dump when the disk can't hold twice the last one, and never keeps a partial or empty dump. Tested with a stub `docker`: a failed dump leaves no file, a low disk skips with exit 1, and a good run keeps the newest 3 and deletes empty files.
- `db`, `egress-proxy` and `caddy` get the same log limits as the other services (3 files of 20 MB). `docker compose config` on the core shows the limits on all 8 services.
- Each deploy removes older release images. It keeps the running tag and the newest older one, and leaves local builds such as `mcpkg-runner:latest` alone.

The deploy recreates `db` and `caddy` for the new log settings, a few seconds of downtime.

Still open: copy each dump off AWS (the 2026-11-11 suspension notes already ask for it), find what grew `tools` (2.9 GB) between 12-01 and 12-03, and alert when the disk passes 80%.

### N44 (Low): Caddy's access log keeps OAuth codes and states (found 2026-12-09)

`deploy/Caddyfile` writes an access log (`log { output stdout; format console }`) with no filter. Caddy's access log records each request URI and the response headers. So it keeps:

- codes and states from the sign-in callbacks (`/auth/{provider}/callback`) and the provider callback (`/oauth/upstream/callback`);
- mcpkg's own authorization codes, which `/oauth/authorize` sends in its `Location` header.

The log stays on the core as Docker's log (3 files of 20 MB, N43).

The risk is low. Codes are single-use, expire in 10 minutes, and need the PKCE verifier or a client secret to redeem. But reading the log during that window is enough to race the client, and handoff rev 1.5 section 3 requires these values to stay out of logs. Not patched (reviewer role). The fix belongs to M1: filter `request>uri` and `resp_headers>Location`, or skip those paths. `TestM1_CaddyKeepsOAuthCodesOutOfLogs` (`docs/ACCEPTANCE.md`) fails until it is fixed. Afterwards, check on staging that the log has no `code=`.

### N46 (Medium): external alerts and restore drill now exist (M1, ADR-0012)

`scripts/alerts.sh` sends one message per alert transition to the
owner-controlled `ALERT_URL` (Bearer `ALERT_TOKEN` optional) and exits non-zero
when an alert fires, so `push.sh` can refuse to run on a degraded box. Checks:
`/healthz`, disk at 80%, backup age over 26 hours, queued jobs stuck over an
hour, dead jobs, certificate expiring within 20 days. Dedupe state lives in
`/var/lib/mcpkg/alerts.state`; a still-failing alert repeats every
`ALERT_REPEAT_HOURS` (default 6).

`scripts/backup.sh` now also takes `BACKUP_S3_URL` (a full s3:// URI) and
`BACKUP_RSYNC_HOST` (a second-provider copy), and writes
`backups/last-backup.ts` for the backup-age check.

`scripts/restore-drill.sh` restores the newest off-host dump into a throwaway
Postgres, applies the migrations, and runs the canary queries (non-empty
`tools`, migrations count). The owner runs it after major deploys and records
the RPO/RTO times here.

Runbook: on a red alert, contain first (stop workers, free disk, rotate
credentials per the alert name), then record the recovery in this file.

**Update (H4, H5):** the first versions had gaps. They're fixed, and ADR-0012's
status section lists the changes and the owner's deploy steps.

- From cron, both scripts ran with no settings, because cron loads no env file.
- The alerts went silent with the core, and a still-failing check exited 0.
- The health probe used port 8080, which isn't published on the host.
- The queue alert fired whenever the heavy workers were off, which is normal.
- The drill could pass a broken restore: it ran without `ON_ERROR_STOP` and
  without the roles the grants name, and its only checks were canary queries.

Now alerts.sh pings a dead-man switch, and the drill checks each restore
against a manifest that backup.sh records at dump time. The drill runs off
the core.

### N45 (Medium): the restricted runtime role needs its password and two database URLs on deploy (M1, ADR-0009; H1)

Migration 013 creates `mcpkg_app` (`NOLOGIN`, no password) and revokes `CREATE`
on schema `public` from `PUBLIC`. Since H1, the owner's database credentials
live in `.env.owner` on the core only, and app services and workers get only
`DATABASE_URL=postgres://mcpkg_app:…`. Roll out in this exact order:

1. **Deploy with the current `.env`.** Nothing changes yet; migration 013
   creates the role without a password.
2. **Set the `mcpkg_app` password and let it log in** on the core box,
   without putting the password on the command line or in shell history.
   Migration 013 creates the role `NOLOGIN`, and `\password` alone doesn't
   change that. Run these in an interactive SSH session (`ssh -t`), without
   `-T`, so psql reads the password from the terminal and doesn't echo it:
   ```
   sudo docker compose -f /opt/mcpkg/deploy/docker-compose.yml exec db \
     psql -U mcpkg -c "\password mcpkg_app"
   sudo docker compose -f /opt/mcpkg/deploy/docker-compose.yml exec db \
     psql -U mcpkg -c "ALTER ROLE mcpkg_app LOGIN"
   ```
   Generate the password with `openssl rand -hex 32`, and paste it when
   prompted. It goes into `DATABASE_URL` too, and bootstrap accepts only
   letters, digits and `. _ ~ -`.
3. **Move the owner URL into `.env.owner`.** Fresh setups get both files
   from `scripts/make-env.sh` (H1b); on an existing box:
   ```
   cp /opt/mcpkg/.env.owner.example /opt/mcpkg/.env.owner
   chmod 600 /opt/mcpkg/.env.owner
   # fill POSTGRES_PASSWORD and MIGRATOR_DATABASE_URL
   ```
   On a fresh core, `bootstrap.sh` runs the migrations first, gives
   `mcpkg_app` LOGIN and the password from `.env`'s `APP_DATABASE_PASSWORD`
   over psql's stdin (never a command line or a log), then starts the app.
4. **Switch `.env`'s `DATABASE_URL` to `mcpkg_app`** and delete
   `POSTGRES_PASSWORD` and `MIGRATOR_DATABASE_URL` from `.env`. Edit your
   local `.env`, the one `push.sh` copies to every box: each push overwrites
   `/opt/mcpkg/.env`. Also add `APP_DATABASE_PASSWORD` with the step-2
   password. Bootstrap leaves a role that already has a password alone, and
   stops warning that the variable is unset.
5. **Restart web and the scheduler** on the core (`push.sh core`, or
   `docker compose … up -d`).
6. **Update each worker** (`push.sh worker <ip>`); workers load `.env` only.

After every deploy, `push.sh` runs the leak check on the core (`web`) and on
each worker (`worker-heavy`) with the same compose arguments bootstrap uses,
and fails when the owner credentials are found — or when the container's
environment can't be read at all. Until the core has `.env.owner` (roll-out
step 1), the check only warns. Workers must never receive `.env.owner`;
`push.sh` copies it only in the `core` role.

Local development keeps one role for both jobs: leave `MIGRATOR_DATABASE_URL`
unset (the migrate step defaults to `DATABASE_URL`) and keep
`POSTGRES_PASSWORD` in `.env`; no `.env.owner` file is needed.
