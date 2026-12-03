# ADR-0007: Simple sharing

**Status:** accepted 2026-12-03. The owner proposed the shape and approved this design.
**Code:** `internal/console/sharing.go`, `internal/policy` (managers), `internal/gateway` (`ToolInfos`, the daily limit at admission), migration 011

## Context

Workspaces, groups, gateways and allow/deny rules (ADR-0002) can express any access, but a new owner has to set up four things before anyone else can make a call. Owners asked for something closer to sharing a document: one URL, an email address, the tools that person may call, and a limit.

## Decision

- **One default gateway per workspace.** It is created with the workspace (migration 011 backfills one), every workspace connection joins it, and its URL sits at the top of every console page with Copy and Connect.
- **Owners and admins need no rules.** They may use every shared gateway and every workspace connection in it. An explicit deny still applies to them. A personal gateway or connection stays its owner's alone.
- **Sharing is email + tools.** `POST /workspaces/{ws}/shares` takes an email address, a list of `{connection_id, tool}` (`""` means every tool on that server), an optional daily limit and an optional end.
  - The console lists each server's tools from the upstream `tools/list` with read-only and destructive labels, with search, "Read-only only" and "All tools".
  - Shared tools must come from servers in the default gateway.
  - For a current member, the share replaces their allow rules on the default gateway at once. Without `expires_in_days`, their access ends when it did.
- **Invitations are bound to the email address and open for 24 hours.** The invitee sees them in "Shared with me" when signed in with that address, or follows a one-time link (the token is in the URL fragment). Another account can't accept it. Declined, expired and cancelled invitations can't be accepted. A new share to the same address replaces the open one.
- **Seats.** Accepted members use seats. An open invitation holds a seat until it is accepted, declined or expires, so accepting never fails for want of one.
- **Daily call limits.** A member's limit counts calls that were not denied since 00:00 UTC, through any of the workspace's gateways. Gateway admission checks it under a row lock on the member, so parallel calls can't overshoot. At the limit the call is refused with a message that says when it resets, and the ledger records `daily_limit_reached`.
- **"Shared with me".** Each member sees the workspaces shared with them: gateway URL, tools, calls today against the limit, and when access ends. They can leave at any time. Leaving or being removed ends access at once: rules, group places, gateway tokens and OAuth apps.
- **Advanced controls** (a per-browser setting) keep groups, extra gateways, deny rules and role invitations available.

## Not yet

- Sending invitations by email (SES); today the owner copies the link or the invitee signs in.
- Per-tool or per-server limits, and monthly quotas.
- Upstream OAuth per member. ADR-0008 signs a workspace in once per server.
