-- Gateway tenancy: workspaces, principals, groups, connections, gateways and
-- grants (ADR-0002). Every tenant row carries workspace_id, and composite
-- foreign keys on (workspace_id, id) keep every reference inside one workspace.
-- Credentials never live in these tables.

-- A person who signs in to the website. The identity provider is not chosen
-- yet, so accounts are keyed by provider and the provider's stable user ID.
CREATE TABLE accounts (
  id           BIGSERIAL PRIMARY KEY,
  idp          TEXT NOT NULL,
  subject      TEXT NOT NULL,
  email        TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (idp, subject)
);

-- The tenant boundary. Plan fields follow ADR-0001.
CREATE TABLE workspaces (
  id               BIGSERIAL PRIMARY KEY,
  public_id        TEXT NOT NULL UNIQUE,          -- opaque ID used in URLs
  name             TEXT NOT NULL,
  created_by       BIGINT NOT NULL REFERENCES accounts(id),
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  trial_ends_at    TIMESTAMPTZ NOT NULL,          -- first month free
  paid_seat_blocks INT NOT NULL DEFAULT 0 CHECK (paid_seat_blocks >= 0),  -- blocks of 10 members
  paid_until       TIMESTAMPTZ,
  policy_epoch     BIGINT NOT NULL DEFAULT 1      -- bumped on every membership or grant change
);

-- Who a call runs as: a member (a person) or a service credential.
CREATE TABLE principals (
  id           BIGSERIAL PRIMARY KEY,
  workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  kind         TEXT NOT NULL CHECK (kind IN ('member', 'service')),
  account_id   BIGINT REFERENCES accounts(id),
  role         TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'admin', 'member', 'auditor')),
  name         TEXT NOT NULL DEFAULT '',          -- service credential name
  created_by   BIGINT,                            -- the member who created a service credential
  status       TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'removed')),
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id),
  UNIQUE (workspace_id, account_id),
  CHECK ((kind = 'member') = (account_id IS NOT NULL)),
  FOREIGN KEY (workspace_id, created_by) REFERENCES principals (workspace_id, id)
);

CREATE TABLE member_groups (
  id           BIGSERIAL PRIMARY KEY,
  workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  name         TEXT NOT NULL,
  UNIQUE (workspace_id, id),
  UNIQUE (workspace_id, name)
);

CREATE TABLE group_members (
  workspace_id BIGINT NOT NULL,
  group_id     BIGINT NOT NULL,
  principal_id BIGINT NOT NULL,
  PRIMARY KEY (group_id, principal_id),
  FOREIGN KEY (workspace_id, group_id) REFERENCES member_groups (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE
);

-- One configured remote MCP server. custody_ref is an opaque handle into the
-- custody provider (managed or owner-unlocked); it is never a secret.
CREATE TABLE connections (
  id           BIGSERIAL PRIMARY KEY,
  workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  owner_id     BIGINT NOT NULL,
  scope        TEXT NOT NULL CHECK (scope IN ('personal', 'workspace')),
  name         TEXT NOT NULL,
  endpoint_url TEXT NOT NULL CHECK (endpoint_url ~ '^https://'),
  tool_id      BIGINT REFERENCES tools(id) ON DELETE SET NULL,  -- catalogue entry, when known
  custody_mode TEXT NOT NULL CHECK (custody_mode IN ('owner_unlocked', 'managed')),
  custody_ref  TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'locked', 'reconnect_required', 'disabled')),
  version      BIGINT NOT NULL DEFAULT 1,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id),
  UNIQUE (workspace_id, name),
  FOREIGN KEY (workspace_id, owner_id) REFERENCES principals (workspace_id, id)
);

-- A named bundle of connections with one stable URL. The gateway is a
-- product object; which enclave or shard serves it is a separate concern.
CREATE TABLE gateways (
  id           BIGSERIAL PRIMARY KEY,
  workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  public_id    TEXT NOT NULL UNIQUE,               -- opaque, never reused
  kind         TEXT NOT NULL CHECK (kind IN ('shared', 'personal')),
  owner_id     BIGINT,
  name         TEXT NOT NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id),
  UNIQUE (workspace_id, name),
  CHECK ((kind = 'personal') = (owner_id IS NOT NULL)),
  FOREIGN KEY (workspace_id, owner_id) REFERENCES principals (workspace_id, id)
);

-- Selecting a connection into a gateway grants nobody anything.
CREATE TABLE gateway_connections (
  workspace_id  BIGINT NOT NULL,
  gateway_id    BIGINT NOT NULL,
  connection_id BIGINT NOT NULL,
  PRIMARY KEY (gateway_id, connection_id),
  FOREIGN KEY (workspace_id, gateway_id) REFERENCES gateways (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE
);

-- Who (a principal or a group) may, or may not, use what: a gateway, a
-- connection, or one tool on a connection. Rules: internal/policy.
CREATE TABLE access_grants (
  id               BIGSERIAL PRIMARY KEY,
  workspace_id     BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  effect           TEXT NOT NULL CHECK (effect IN ('allow', 'deny')),
  principal_id     BIGINT,
  group_id         BIGINT,
  gateway_id       BIGINT,              -- alone: gateway access; with a connection: limits that grant to this gateway
  connection_id    BIGINT,
  tool_name        TEXT NOT NULL DEFAULT '',  -- '' means every tool on the connection
  require_approval BOOLEAN NOT NULL DEFAULT false,
  expires_at       TIMESTAMPTZ,
  created_by       BIGINT NOT NULL,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK ((principal_id IS NULL) <> (group_id IS NULL)),
  CHECK (gateway_id IS NOT NULL OR connection_id IS NOT NULL),
  CHECK (tool_name = '' OR connection_id IS NOT NULL),
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, group_id) REFERENCES member_groups (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, gateway_id) REFERENCES gateways (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, created_by) REFERENCES principals (workspace_id, id)
);
CREATE INDEX access_grants_connection ON access_grants (workspace_id, connection_id);
CREATE INDEX access_grants_gateway ON access_grants (workspace_id, gateway_id);
