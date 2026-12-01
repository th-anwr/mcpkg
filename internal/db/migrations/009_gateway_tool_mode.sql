-- How a gateway presents tools (ADR-0006). 'direct' lists every tool the
-- caller may use. 'discovery' lists only search_tools and call_tool, so a
-- model loads just the schemas it needs; every call still goes through the
-- same broker.
ALTER TABLE gateways ADD COLUMN tool_mode TEXT NOT NULL DEFAULT 'direct' CHECK (tool_mode IN ('direct', 'discovery'));
