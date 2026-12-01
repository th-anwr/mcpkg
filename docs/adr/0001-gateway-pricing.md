# ADR-0001: Gateway pricing and plan limits

**Status:** accepted by the owner, 2026-12-01. Payments are not built yet.
**Code:** `internal/plan`

## Decision

- The catalogue stays free. Local MCP servers run on the user's machine, never pass through us, and are never charged.
- The gateway is paid per workspace:

| Period | Members | Price |
|---|---|---|
| First 30 days after the workspace is created | up to 10 | free |
| After that | 1–10 | US$5 / month |
| | 11–20 | US$10 / month |
| | each further 10 | +US$5 / month |

- A workspace whose trial is over and that has no paid month running is **lapsed**. Its gateway calls fail with a clear `plan_required` error and are never routed around the gateway. Catalogue pages, settings and usage history stay readable.
- A member beyond the paid seats can't be added; that is refused when the invitation is sent. Calls are not cut off mid-month.
- A seat is one active human member. Service credentials (gateway keys for automations) don't take a seat.

## Why

It's simple to explain and matches the owner's intent ("$5 per 10 users"). Sharing is what drives our cost, and the free month lets a team try sharing before paying.

## Open questions

- **Fair use.** Every remote call crosses our gateway, so heavy use costs compute and egress. Proposal: rate limits only during the first months, then a per-seat call allowance set from measured usage.
- Annual pricing, taxes, currency and refunds: decide with the payment provider, after the gateway works end to end.
- Whether a single-person workspace pays the same US$5.
