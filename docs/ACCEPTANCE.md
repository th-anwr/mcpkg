# Acceptance tests for the rev 1.5 handoff

These tests turn the launch gates of the rev 1.5 implementation handoff (sections 13 and 14) and the production architecture document into checks that run in CI. There are two kinds:

- **Baseline tests** pin contracts the code already meets. They have no build tag and run in the `go` CI job, which the deploy gate (`deploy/aws/lib.sh`) requires, so a change that breaks one can't ship.
- **Milestone gates** (`TestM1_…` to `TestM4_…`) define work that isn't built yet, or fixes that haven't landed. While a feature is missing, its gate fails with a message that starts `NOT BUILT (Mx, …)`. A new gate carries build tag `acceptance` and runs in the `acceptance` CI job, which may fail without failing the run, and the deploy gate doesn't read it. Once it passes, the reviewer removes the tag. Every gate in `internal/e2e/acceptance_m3_test.go`, `internal/e2e/acceptance_blockers_test.go`, `internal/e2e/acceptance_members_test.go`, `internal/e2e/acceptance_deploy_test.go`, `internal/e2e/acceptance_audit_test.go`, `internal/e2e/acceptance_envelope_test.go`, `internal/e2e/acceptance_ops_test.go`, `internal/e2e/acceptance_accounts_test.go`, `internal/e2e/acceptance_limits_test.go`, `internal/e2e/acceptance_definer_test.go`, `internal/e2e/acceptance_retention_test.go`, `internal/e2e/acceptance_catalogue_test.go`, `internal/e2e/acceptance_low_test.go` and `internal/e2e/acceptance_account_limit_test.go` passes, so those files have no tag and run in the `go` job.

A milestone is accepted when all of its gates pass in CI, along with the evidence that handoff section 14 asks for.

## Run them

In CI, push a branch and run:

```
gh workflow run ci.yml --ref <branch>
```

The run's summary page shows a baseline table and a gate table, and lists what is missing.

Locally, you need a Postgres 16 that you can throw away. **`testDB` drops and recreates schema `public`, so never point it at real data.**

```
export TEST_DATABASE_URL='postgres://mcpkg:mcpkg@localhost:5432/mcpkg_test?sslmode=disable'
go test -tags acceptance ./internal/e2e ./internal/egress -v -count=1 -run '^(TestM[0-9]_.*|TestSecretCanaryNeverLeaves|TestPersonalConnectionStaysWithItsOwner|TestRemovedMemberLosesGatewayAccess|TestEveryPageSendsSecurityHeaders|TestClientRefusesRedirectToPrivate)$'
```

`TestM1_RuntimeRoleIsRestricted` sets a password on the `mcpkg_app` role and logs in as it, so the database must accept password logins from the test.

## Rules for the implementing agent

- Don't weaken a gate to make it pass. Table, column, route, role and error names come from the handoff. If an ADR picks another name, change the test in the same pull request and cite the ADR.
- Once a gate passes on `main`, the reviewer removes its build tag, or moves it into a baseline file. From then on the `go` job and the deploy gate guard it.
- Before building later work, add its gate as soon as its ADR fixes the interface (see "Not covered yet").
- Use canaries, never real secrets. A test must not print a secret, even when it fails.

## Baseline tests

| Test | Contract | Handoff 14 group |
|---|---|---|
| `TestSecretCanaryNeverLeaves` | A provider secret, whether accepted or refused by the provider, never appears in API replies, logs or any table in readable form. Only the provider receives it. | Credential custody |
| `TestPersonalConnectionStaysWithItsOwner` | A personal connection works only for its owner, through the owner's personal gateway, even when it is forced into other gateways and granted to another member with SQL. | Per-member custody (same workspace) |
| `TestRemovedMemberLosesGatewayAccess` | Removing a member stops their open MCP session and their token at once, and the provider gets no more calls for them. | Authorization (revoke while cached) |
| `TestEveryPageSendsSecurityHeaders` | Every route, including sign-in, console, OAuth, MCP, JSON and 404 pages, sends CSP with `frame-ancestors 'none'`, `X-Frame-Options: DENY`, `nosniff` and a referrer policy. | Edge |
| `TestClientRefusesRedirectToPrivate` (`internal/egress`) | The egress client doesn't follow redirects to cloud metadata or private IPv4 and IPv6 addresses. | Network |

## Milestone gates

Status is against `main` at `0b09a7d` (release v0.1.20).

| Gate | Contract | Handoff | Status |
|---|---|---|---|
| `TestM1_RuntimeRoleIsRestricted` | The app logs in as `mcpkg_app`. That role is not a superuser and has no BYPASSRLS, CREATEROLE or CREATEDB. It owns nothing, can't create objects in `public`, and is a member of `mcpkg_tenant`. With no workspace scope it sees no tenant rows, even after `RESET ROLE`. It can't change the schema or switch to the owner role. | 5.1, runtime roles | Passing (baseline go job) |
| `TestM1_DefinerHelpersAreNotPublic` | No `SECURITY DEFINER` helper is executable by `PUBLIC`. The runtime role `mcpkg_app` executes the ones the app calls, outside any workspace scope; inside a scope the tenant role executes only `mcpkg_audit_append`, so calling another helper there fails with permission denied. Every helper pins `search_path` to `public, pg_temp`. File `acceptance_definer_test.go`. | 5.1, M1 (fix list) | Passing (go job) |
| `TestM1_AppRunsAsRuntimeRole` | The whole app — authn, console and gateway — running on an `mcpkg_app` connection pool works end to end: sign-in, workspace create/list, invite accept, gateway token and a provider call (ADR-0009). | 5.1, pooled context | Added by ADR-0009 |
| `TestM1_AccessTokensLastFifteenMinutes` | MCP access tokens last at most 900 seconds. | 5.2, S5 | Passing (baseline go job) |
| `TestM1_RateLimitsOnPublicEndpoints` | One address gets HTTP 429 within 300 requests to `/api/search` and within 120 to `/auth/github/start`. | 6, S4 | Passing (baseline go job) |
| `TestM1_SearchPageIsRateLimited` | The HTML `/search` page has its own per-address limit, as `/api/search` has. File `acceptance_limits_test.go`. | S4 (M2) | Passing (go job) |
| `TestM1_RateLimitsCountIPv6By64` | Per-address limits count an IPv6 address as its /64, the block one host usually gets: once one address is limited, another in the same /64 is too, and one in another /64 isn't. File `acceptance_limits_test.go`. | S4 (M2) | Passing (go job) |
| `TestM1_SignInStartAllowsASharedAddress` | Sign-in start allows one address bursts of at least 25, since offices and carrier NAT put many people behind one address. File `acceptance_limits_test.go`. | S4 (M2) | Passing (go job) |
| `TestM1_LimiterKeepsBoundedKeys` | A limiter stores at most 100,000 keys, and past that drops the least recently used, so a flood of new addresses can't grow its memory without bound. File `internal/ratelimit/ratelimit_m1_test.go`. | S4 (M2) | Passing (go job) |
| `TestM2_CatalogueConnectorIsRateLimited` | `/mcp/catalogue` has a per-address limit. File `acceptance_limits_test.go`. | N4 | Passing (go job) |
| `TestM2_CatalogueIsRateLimitedPerAccount` | One account's catalogue token used from many addresses is still limited: up to 400 `tools/list` calls, each from its own address, meet a 429. File `acceptance_account_limit_test.go`. | N4 (fix list), after N3 | Passing (go job) |
| `TestM1_CaddyKeepsOAuthCodesOutOfLogs` | The Caddy config keeps callback query strings and `Location` headers (which carry codes and states) out of the access log: a log filter deletes `request>uri` or its `code` and `state` parameters, and deletes `resp_headers` or `Location`, or `log_skip` skips those paths. File `acceptance_blockers_test.go`. | 3, credential ingress | Passing (go job) |
| `TestM1_CaddyfileValidates` | `caddy validate` accepts `deploy/Caddyfile`, run with the Caddy image from `deploy/docker-compose.yml`. A step of the `acceptance` job, not a Go test. | 3 | Passing (docker job) |
| `TestM1_MemberCredentialUnderRuntimeRole` | On an `mcpkg_app` pool, as in production, a member stores their own credential through the console and the gateway calls the provider with it (ADR-0009, ADR-0015). File `acceptance_blockers_test.go`. | 5.1, 5.2 | Passing (go job) |
| `TestM1_KMSEnvelopeAndBroker` | `connection_credentials` carries the envelope-v2 storage contract (ADR-0010): `envelope_version` defaulting to `v1`, `wrapped_dek`, `wrap_key_ref`, `wrap_version`, `key_version`, `credential_revision`. Crypto and the broker boundary ship with the implementation. | 7.2/7.8/7.12 | Passing (baseline go job) |
| `TestM1_SharedCredentialsAreSealedAsEnvelopeV2` | With a key service configured, the console seals shared credentials as envelope v2 through the broker: a new connection's first credential, and one that replaces a v1 credential. The gateway uses them. A v1 credential written before there was a key service keeps working. File `acceptance_envelope_test.go`. | 7.2/7.12, S2 (H2) | Passing (go job) |
| `TestM1_EnvelopeV2NeverFallsBackToV1` | A v2 credential opens only through its own key service. v1 credentials open as before, with or without a key service. A v1 sealing marked v2, a tampered wrapped DEK and an unknown envelope version never open, so nothing falls back to the server key. File `acceptance_envelope_test.go`. | 7.12, S2 (H2) | Passing (go job) |
| `TestM1_DurableAuditAndOutbox` | `audit_events` and `outbox` exist (ADR-0011); the runtime role can append audit rows but never UPDATE/DELETE them. Emitters and transactional commits ship with the implementation. | 11/14, S7 | Passing (baseline go job) |
| `TestM1_AuditRowsAreRowSecured` | On an `mcpkg_app` pool, as in production: a workspace scope reads only its own workspace's audit rows, and with no scope the runtime role reads none; no role that `mcpkg_app` can assume reads `outbox`, which has no `workspace_id`, but a separate service role can; no role that `mcpkg_app` can assume writes `audit_events` directly, so `mcpkg_audit_append` is the only write path; the helper and the gateway's scoped outbox insert still work. File `acceptance_audit_test.go`. | 11/14, S7 (H3) | Passing (go job) |
| `TestM1_AuditAndOutboxRowsExpire` | Audit events expire (ADR-0011: customer audit 90 days). On an `mcpkg_app` pool, as the scheduler runs it, `mcpkg_audit_prune(keep_days, batch)` deletes at most `batch` events older than `keep_days`, oldest first, with their outbox rows. It never deletes an event younger than 90 days, whatever `keep_days` says. File `acceptance_retention_test.go`. | 11/14, M4 (fix list) | Passing (go job) |
| `TestM1_AlertsAndTestedRestore` | `scripts/alerts.sh`, `scripts/backup.sh` and `scripts/restore-drill.sh` exist with the required external destination and failure classes (ADR-0012); delivery and restore drills are owner-run. | 12, S10/S11 | Passing (baseline go job) |
| `TestM1_RestoreDrillCatchesABrokenRestore` | `scripts/backup.sh` records each dump's tables, row counts, policies, grants and roles at dump time. `scripts/restore-drill.sh` creates those roles, restores with `ON_ERROR_STOP`, and compares the dump and the restored database with that record. It fails on a statement that fails, a lost row or a lost policy. It lists the second provider with `rsync --list-only` and fetches only the newest dump. It refuses to run on the core or with less than 3x the dump's size free. Runs the real scripts with fake docker, aws, rsync and age, and real psql and pg_dump. File `acceptance_ops_test.go`. | ADR-0012, S7 (H4) | Passing (go job) |
| `TestM1_SecondProviderBackupIsEncrypted` | `scripts/backup.sh` sends the second provider (`BACKUP_RSYNC_HOST`) only the dump encrypted with age for `BACKUP_AGE_RECIPIENT`. Without a recipient it sends nothing and fails, so the backup-age alert fires. File `acceptance_ops_test.go`. | ADR-0012, S7 (H5) | Passing (go job) |
| `TestM1_AlertsAreExternalAndRecover` | Run from cron's empty environment, `scripts/alerts.sh` reads its settings from `.env`. It probes `https://$DOMAIN/healthz`, and pings the dead-man switch `ALERT_HEARTBEAT_URL` only when every check passes. It exits non-zero while any check fails, alerts once per failure, and resets on recovery. It alerts on queued jobs only in stages whose workers are meant to run (`ALERT_QUEUE_STAGES`). File `acceptance_ops_test.go`. | ADR-0012, S7 (H5) | Passing (go job) |
| `TestM1_ScriptsPassShellcheck` | Every script in `scripts/` passes `shellcheck --severity=info`: errors, warnings and info count, style suggestions don't. A step of the `acceptance` job, not a Go test. | 12, S10/S11 | Passing (go job) |
| `TestM1_OwnerCredentialsOnlyReachDbAndMigrate` | The owner's database credentials (`POSTGRES_PASSWORD`, `MIGRATOR_DATABASE_URL`) reach only the `db` and `migrate` services. The compose file loads on a worker without owner credentials, and on the core both before the roll-out (owner credentials still in `.env`) and after it (in `.env.owner`). `.env.example` sets neither, and git ignores `.env.owner`, because `push.sh` ships every file git doesn't ignore to every box. Checked with `docker compose config` and `git check-ignore`. File `acceptance_deploy_test.go`. | 5.1 | Passing (go job) |
| `TestM1_MakeEnvKeepsOwnerCredentialsApart` | `scripts/make-env.sh -y` writes `.env` with an `mcpkg_app` `DATABASE_URL` whose password matches `APP_DATABASE_PASSWORD`, and no owner credential. It writes `.env.owner` with `POSTGRES_PASSWORD` and the owner's `MIGRATOR_DATABASE_URL`. Both files are mode 600. The script prints no secret, and a second run without `-f` fails and changes nothing. With the generated files, only `db` and `migrate` get the owner's password (`docker compose config`). File `acceptance_deploy_test.go`. | 5.1 | Passing (go job) |
| `TestM1_ScriptsAreExecutable` | Every tracked `*.sh` that starts with `#!` is mode 100755 in git, because the docs, the Makefile and the cron lines run them as `./scripts/...`. File `acceptance_deploy_test.go`. | 5.1 | Passing (go job) |
| `TestM1_TextFilesHaveNoMojibake` | No tracked text file holds UTF-8 that was read as Windows-1252 and saved again, which turns one punctuation mark into two or three Latin letters and symbols. File `acceptance_deploy_test.go`. | Docs | Passing (go job) |
| `TestM1_AWSScriptsStopWhenSignInExpired` | With every AWS call failing as an ended `aws login` session does, `ensure_sg`, `ensure_key`, `allow-my-ip.sh`, `launch.sh` and `teardown.sh` stop with a non-zero exit before any AWS call that changes something, and say to run `aws login`. The private key file stays as it was. File `acceptance_aws_session_test.go`. | 5.1 | Passing (go job) |
| `TestM1_AWSHelpersWorkWithALiveSignIn` | With a live sign-in, `ensure_sg` uses the existing security group, or creates a missing one with its HTTP, HTTPS and Postgres rules. `ensure_key` writes a missing key as a mode-600 file without CR characters. `allow-my-ip.sh` accepts an SSH rule that already exists. File `acceptance_aws_session_test.go`. | 5.1 | Passing (go job) |
| `TestM1_AWSHelpersNeverHideARefusal` | `ensure_key` never writes over an existing key file, even when AWS has no key pair of that name. When AWS refuses the SSH rule, `allow-my-ip.sh` stops and shows the AWS error. File `acceptance_aws_session_test.go`. | 5.1 | Passing (go job) |
| `TestM2_CatalogueConnector` | `/mcp/catalogue` answers 401 with its resource metadata. A person with no workspace can authorize it. It lists `catalogue_search`, `catalogue_server` and `catalogue_install`, and search works. | 7, F3 | Passing (baseline go job) |
| `TestM2_CatalogueTokensBelongToAnAccount` | Catalogue connector tokens (ADR-0013) record the account that approved them. The account page lists the account's own connections by client name, with a form that revokes one; after it the access token gets 401 and the refresh token is refused. Another account can't revoke them, and deleting the account deletes them. File `acceptance_catalogue_test.go`. | 7, N3 (fix list) | Passing (go job) |
| `TestM2_ForeignTokensGet401AtAGateway` | A catalogue or owner OAuth token presented at a workspace gateway gets 401, not 500: `mcpkg_oauth_access_token` matches gateway tokens only. File `acceptance_low_test.go`. | N6 (fix list) | Passing (go job) |
| `TestM2_OAuthRowsMatchTheirResource` | The database refuses an OAuth code or token whose columns don't fit its resource (`''`, `catalogue`, `owner`), or an unknown resource, with a CHECK violation. File `acceptance_low_test.go`. | N7 (fix list) | Passing (go job) |
| `TestM2_CatalogueSearchIsLiteralAndLabelled` | The catalogue connector matches `_` literally, cuts long descriptions and queries between characters, and labels the descriptions publishers wrote. File `acceptance_low_test.go`. | N8 (fix list) | Passing (go job) |
| `TestM1_PublicIdsUseAStrongRandomSource` | No database function makes ids from `md5(random())`; the audit helper still makes distinct `evt_` ids. File `acceptance_low_test.go`. | L1 (fix list) | Passing (go job) |
| `TestM2_CatalogueRefusesHiddenTools` | The catalogue connector serves listed tools only, as the website does: `catalogue_search` never finds a hidden tool, and `catalogue_server` and `catalogue_install` refuse it. File `acceptance_blockers_test.go`. | 7, F3 | Passing (go job) |
| `TestM3_OwnerGatewaySchema` | `owner_gateways` is unique on `owner_account_id`, and `gateway_workspaces` on `(owner_gateway_id, workspace_id)`. `owner_gateway_connections` exists. The legacy `gateways` table gets no unique owner constraint. | 5.3 | Passing (baseline go job) |
| `TestM3_OwnerGatewayEndpoint` | Two racing `POST /api/v1/me/owner-gateway` calls give one gateway. `/mcp/owner/{public_id}` is its own OAuth resource. A legacy gateway token is refused there. | 5.3, 7 | Passing (baseline go job) |
| `TestM3_OwnerGatewaySignInAndCall` | The owner finishes the real OAuth flow for `/mcp/owner/{public_id}` (consent, then code exchange) and calls a tool of an attached workspace through `search_tools` and `call_tool`. File `acceptance_m3_test.go`. | 5.3, 7 | Passing (go job) |
| `TestM3_OwnerGatewayActsAsTheCaller` | The owner gateway acts as its own account. It never lists another member's personal connection. Once the account is removed from a workspace, nothing from that workspace is listed or callable. | 5.3 | Passing (go job) |
| `TestM3_OwnerGatewayEnforcesThePlan` | When a workspace's free month is over and it has no paid plan, its gateways answer 402, and its tools can't be called through the owner gateway either. | 5.3 | Passing (go job) |
| `TestM3_OwnerGatewayKeepsToolsApart` | When two attached workspaces expose a tool with the same name, the owner gateway lists both under distinct names, and each reaches its own workspace. | 5.3 | Passing (go job) |
| `TestM3_OwnerGatewayGoesWithItsAccount` | Deleting an account deletes its owner gateway, and the OAuth tokens that act for it, through a foreign key from `owner_gateways.owner_account_id` to `accounts` with `ON DELETE CASCADE`. File `acceptance_accounts_test.go`. | 5.3, P7 | Passing (go job) |
| `TestM4_CredentialModeSchema` | `connections.credential_mode` defaults to `shared` and is checked to `shared` or `per_member`. `member_credentials` is keyed on `(connection_id, principal_id)`, has row-level security with a policy, and has composite foreign keys to connections and principals. | 5.2 | Passing (baseline go job) |
| `TestM4_MissingMemberCredentialNeverFallsBack` | In `per_member` mode, a member without a credential gets `member_connect_required`, and the provider is never called with the shared credential. | 2, 5.2 | Passing (baseline go job) |
| `TestM4_PerMemberCallNeverUsesSharedCredential` | A `per_member` call runs with the caller's own credential or not at all. The shared credential never reaches the provider, even when the member's credential is deleted after the call was admitted, or when the credential lookup fails after admission. File `acceptance_blockers_test.go`. | 2, 5.2 | Passing (go job) |
| `TestM4_PerMemberRefusedForOAuthConnections` | An OAuth connection can't be switched to `per_member` (409) until members can sign in to the provider themselves, and a `per_member` call never sends the shared OAuth token. File `acceptance_blockers_test.go`. | 2, 5.2 | Passing (go job) |
| `TestM4_PerMemberToolListsStayApart` | On a `per_member` connection each member's tool list comes from their own account. One member's list is never served to another member, or to the console's share dialog. File `acceptance_members_test.go`. | 5.2 | Passing (go job) |
| `TestM4_MemberCredentialProbeIsNotPublic` | Neither `mcpkg_app` nor `mcpkg_tenant` can call `mcpkg_member_credential_exists`, a SECURITY DEFINER probe that takes any workspace id (or the function is gone). File `acceptance_members_test.go`. | 5.1, 5.2 | Passing (go job) |
| `TestM4_NoSharedListingForMembersWithoutCredential` | A member with no credential of their own on a `per_member` connection never sees the tools the shared account lists, in direct or discovery mode, and listing for them never sends the shared credential to the provider (ADR-0015). File `acceptance_members_test.go`. | 2, 5.2 | Passing (go job) |

## Existing tests for other handoff 14 cases

| Group | Tests |
|---|---|
| Identity and OAuth | `TestMCPOAuthFlow` (PKCE exchange, refresh rotation and reuse detection, connected-app revoke), `mcpauth` `TestPKCE` and `TestValidRedirect`, `authn` `TestCallbackRefusals` and `TestGooglePKCEAndUnverifiedEmail`, `TestUpstreamOAuth`, `upstream` `TestDiscoverRefuses` (foreign resource metadata) |
| Isolation | `TestTenantRowLevelSecurity`, `TestGatewaySchemaKeepsWorkspacesApart` |
| Authorization | `TestConsoleWorkspacesAndInvites`, `TestConsoleGatewaysAndGrants`, `TestGatewayEndToEnd` (revoked grant stops calls; unknown token, another gateway's token, lapsed plan), `policy` `TestEnterGateway` and `TestDecide` |
| Credential custody | `custody` `TestSealOpen` (a sealed secret opens only for its own workspace, connection, version and header) |
| Network | `egress` `TestBlocked` and `TestClientRefusesLoopback` |
| Durable execution (scan jobs) | `TestQueueSemantics`, `TestQueuePriority`, `TestReapExpiredGivesUpAfterLastAttempt`, `TestCleanupAgesOutDeadJobs` |

## Not covered yet

Add these gates when an ADR fixes each interface:

- **M1:** KMS envelope migration and rewrap; a broker that the web role can't bypass to decrypt; tool-drift gating for shared writes (gates for the first two are added by ADR-0010/ADR-0011; tool-drift gating still needs its ADR and gate).
- **M2:** SES invites; Stripe webhooks (signature over raw bytes, dedupe, unordered events).
- **M3:** five workspaces and several clients share one URL; per-client consent; a caller invited only to workspace 2 can't list or use the others.
- **M4:** member OAuth and refresh; owner-unlocked custody; Alice can't unlock Bob's vault; locks after expiry and restart.
- **M5 and M6:** Code Mode limits; load, failover and restore targets.
- **Outside CI:** sign-in and calls from real clients (Claude, ChatGPT, Cursor, VS Code). Record the client versions and results by hand.
