# ADR-0006: Discovery mode for gateways

**Status:** accepted 2026-12-02. The owner delegated the choice.
**Code:** `internal/gateway` (`serverFor`, `searchHandler`, `callHandler`), migration 009, `PATCH /api/v1/workspaces/{id}/gateways/{gw}`

## Context

A gateway with many connections lists every allowed tool with its full input schema, and an AI client loads all of them into the model's context. The architecture separates three surfaces that must share one broker (R21): direct calls, discovery-call, and Code Mode. Hosted Code Mode runs model-written code, so it needs its own execution enclave (invariant 8), which we don't have yet.

## Decision

- Each gateway has a `tool_mode`, set by its manager: owners and admins for shared gateways, the owner for a personal one.
  - `direct` (the default) lists every allowed tool.
  - `discovery` lists only `search_tools` and `call_tool`.
- `search_tools` matches every query word against the names and descriptions of the tools the caller may use, and returns names, descriptions and input schemas (up to 20).
- `call_tool` runs one of those tools through the same brokered handler as direct mode: `DecideCall`, a ledger row before dispatch, the sealed credential, the egress guard, and the outcome. A tool the caller can't use is unknown to `call_tool`.
- This is the discovery-call surface, **not Code Mode**. Code Mode (bounded JavaScript calling typed tool functions) waits for an isolated executor.

## Not yet

- Ranking search results by relevance.
- A labelled estimate of the context saved.
- Code Mode itself.
