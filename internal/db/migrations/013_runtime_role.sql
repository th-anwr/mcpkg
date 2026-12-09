-- M1 ADR-0009: restricted runtime database role (handoff 5.1, review S1).
-- The web, scheduler and worker processes log in as mcpkg_app: a non-superuser,
-- non-owner, non-BYPASSRLS role. Workspace queries still switch to mcpkg_tenant
-- inside scoped transactions (console.InWorkspace). Migrations keep running as
-- the owner (MIGRATOR_DATABASE_URL); deploy sets mcpkg_app's password.

DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mcpkg_app') THEN
    CREATE ROLE mcpkg_app NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END $$;

-- Workspace-scoped queries use SET LOCAL ROLE mcpkg_tenant, so the app role
-- must be able to assume it.
GRANT mcpkg_tenant TO mcpkg_app;

-- The runtime role must not create objects. Later migrations run as the
-- owner and grant new objects through the default privileges below.
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO mcpkg_app;

-- App-level tables (catalogue, jobs, sessions, OAuth, submissions) get direct
-- DML. Tenant tables get the same grants; their RLS policies restrict the
-- rows, because mcpkg_app owns nothing and has no BYPASSRLS.
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO mcpkg_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO mcpkg_app;

DO $$
BEGIN
  EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO mcpkg_app', current_user);
  EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO mcpkg_app', current_user);
END $$;

-- Account-level steps run outside any workspace scope (sign-in, listing or
-- creating workspaces, accepting an invitation, resolving a gateway by its
-- public id). They go through SECURITY DEFINER helpers owned by the migration
-- role — the table owner, which bypasses RLS (no FORCE policies exist). The
-- helpers are granted to mcpkg_app implicitly (functions default EXECUTE to
-- PUBLIC) and return only the fields their callers need.

-- sign-in: find or create the account for (idp, subject).
CREATE OR REPLACE FUNCTION mcpkg_account_upsert(
    p_idp text, p_subject text, p_email text, p_display_name text)
RETURNS SETOF accounts
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  INSERT INTO accounts (idp, subject, email, display_name)
  VALUES (p_idp, p_subject, p_email, p_display_name)
  ON CONFLICT (idp, subject) DO UPDATE
    SET email = EXCLUDED.email, display_name = EXCLUDED.display_name
  RETURNING *;
$$;

-- session sign-in: accounts is RLS-filtered, so the join runs as a helper.
CREATE OR REPLACE FUNCTION mcpkg_session_account(p_hash bytea, p_now timestamptz)
RETURNS TABLE (id bigint, idp text, email text, display_name text)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT a.id, a.idp, a.email, a.display_name
  FROM sessions s JOIN accounts a ON a.id = s.account_id
  WHERE s.token_hash = p_hash AND s.expires_at > p_now;
$$;

-- console: owned-workspace cap.
CREATE OR REPLACE FUNCTION mcpkg_owned_workspace_count(p_account bigint)
RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT count(*) FROM principals
  WHERE account_id = p_account AND role = 'owner' AND status = 'active';
$$;

-- console me(): workspaces where the account is an active member.
CREATE OR REPLACE FUNCTION mcpkg_my_workspaces(p_account bigint)
RETURNS TABLE (public_id text, name text, role text, trial_ends_at timestamptz,
               paid_seat_blocks int, paid_until timestamptz, members bigint)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT w.public_id, w.name, p.role, w.trial_ends_at, w.paid_seat_blocks, w.paid_until,
    (SELECT count(*) FROM principals m WHERE m.workspace_id = w.id AND m.kind = 'member' AND m.status = 'active')
  FROM workspaces w JOIN principals p ON p.workspace_id = w.id
  WHERE p.account_id = p_account AND p.kind = 'member' AND p.status = 'active'
  ORDER BY w.created_at;
$$;

-- console member(): resolve the caller's membership for a workspace URL id.
CREATE OR REPLACE FUNCTION mcpkg_member_by_public_id(p_public_id text, p_account bigint)
RETURNS TABLE (id bigint, public_id text, name text, principal_id bigint, role text,
               trial_ends_at timestamptz, paid_seat_blocks int, paid_until timestamptz)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT w.id, w.public_id, w.name, p.id, p.role, w.trial_ends_at, w.paid_seat_blocks, w.paid_until
  FROM workspaces w JOIN principals p ON p.workspace_id = w.id
  WHERE w.public_id = p_public_id AND p.account_id = p_account
    AND p.kind = 'member' AND p.status = 'active';
$$;

-- invitations: accept resolves the token before any workspace scope exists.
CREATE OR REPLACE FUNCTION mcpkg_invitation_by_hash(p_hash bytea)
RETURNS SETOF invitations
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT * FROM invitations WHERE token_hash = p_hash FOR UPDATE;
$$;

-- invitation accept for an email-addressed share (sharing.go).
CREATE OR REPLACE FUNCTION mcpkg_invitation_for_email(p_id bigint, p_email text)
RETURNS SETOF invitations
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT * FROM invitations WHERE id = p_id AND email = p_email FOR UPDATE;
$$;

-- invitations a signed-in person was sent, listed before any workspace scope.
CREATE OR REPLACE FUNCTION mcpkg_invitations_for_email(p_email text)
RETURNS SETOF invitations
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT * FROM invitations
  WHERE email = p_email AND accepted_at IS NULL AND declined_at IS NULL AND expires_at > now()
  ORDER BY id;
$$;

-- declining an email invitation (no workspace scope yet). Returns whether a
-- row was actually declined.
CREATE OR REPLACE FUNCTION mcpkg_invitation_decline(p_id bigint, p_email text, p_now timestamptz)
RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  v_id bigint;
BEGIN
  UPDATE invitations SET declined_at = p_now
  WHERE id = p_id AND email = p_email AND accepted_at IS NULL AND declined_at IS NULL AND expires_at > p_now
  RETURNING id INTO v_id;
  RETURN v_id IS NOT NULL;
END $$;

-- open invitations for a verified email address, with their display fields
-- (sharing.go myInvites). SECURITY DEFINER: the joins span RLS tables and the
-- caller has no workspace scope.
CREATE OR REPLACE FUNCTION mcpkg_my_invites(p_email text, p_now timestamptz)
RETURNS TABLE (id bigint, workspace text, from_name text, from_email text, tools jsonb,
               daily_limit bigint, access_expires_at timestamptz, expires_at timestamptz)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT i.id, w.name, COALESCE(NULLIF(acc.display_name, ''), 'Someone'), COALESCE(acc.email, ''),
    COALESCE((SELECT jsonb_agg(jsonb_build_object('connection', c.name, 'tool', t->>'tool') ORDER BY c.name, t->>'tool')
      FROM jsonb_array_elements(i.tools) t JOIN connections c ON c.workspace_id = i.workspace_id AND c.id = (t->>'connection_id')::bigint), '[]'),
    i.daily_limit, i.access_expires_at, i.expires_at
  FROM invitations i JOIN workspaces w ON w.id = i.workspace_id
  JOIN principals p ON p.workspace_id = i.workspace_id AND p.id = i.created_by
  LEFT JOIN accounts acc ON acc.id = p.account_id
  WHERE i.email = p_email AND i.accepted_at IS NULL AND i.declined_at IS NULL AND i.expires_at > p_now
  ORDER BY i.id;
$$;

-- workspace plan row, locked for the invitation seat race.
CREATE OR REPLACE FUNCTION mcpkg_workspace_for_update(p_workspace_id bigint)
RETURNS TABLE (public_id text, name text, trial_ends_at timestamptz, paid_seat_blocks int, paid_until timestamptz)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT public_id, name, trial_ends_at, paid_seat_blocks, paid_until
  FROM workspaces WHERE id = p_workspace_id FOR UPDATE;
$$;

-- mcpauth protected-resource metadata: existence check by public id.
CREATE OR REPLACE FUNCTION mcpkg_gateway_exists(p_public_id text)
RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT EXISTS (SELECT 1 FROM gateways WHERE public_id = p_public_id);
$$;

-- mcpauth authorize: the consent page needs the gateway and its workspace plan.
CREATE OR REPLACE FUNCTION mcpkg_gateway_authorize_info(p_public_id text)
RETURNS TABLE (workspace_id bigint, gateway_id bigint, public_id text, gateway_name text,
               workspace_name text, trial_ends_at timestamptz,
               paid_seat_blocks int, paid_until timestamptz)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT w.id, gw.id, gw.public_id, gw.name, w.name,
         w.trial_ends_at, w.paid_seat_blocks, w.paid_until
  FROM gateways gw JOIN workspaces w ON w.id = gw.workspace_id
  WHERE gw.public_id = p_public_id;
$$;

-- mcpauth VerifyAccessToken: the token row by access hash.
CREATE OR REPLACE FUNCTION mcpkg_oauth_access_token(p_hash bytea)
RETURNS TABLE (id bigint, workspace_id bigint, gateway_id bigint, principal_id bigint,
               access_expires_at timestamptz, revoked boolean)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT id, workspace_id, gateway_id, principal_id, access_expires_at, revoked_at IS NOT NULL
  FROM oauth_tokens WHERE access_hash = p_hash;
$$;

-- mcpauth consent: the caller's active membership for a workspace.
CREATE OR REPLACE FUNCTION mcpkg_principal_for_account(p_workspace_id bigint, p_account bigint)
RETURNS SETOF principals
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT * FROM principals
  WHERE workspace_id = p_workspace_id AND account_id = p_account
    AND kind = 'member' AND status = 'active';
$$;

-- gateway token path (ADR-0004): token row plus the gateway's public id and
-- the workspace's plan, resolved before any workspace scope is known.
CREATE OR REPLACE FUNCTION mcpkg_gateway_token_by_hash(p_hash bytea)
RETURNS TABLE (id bigint, workspace_id bigint, gateway_id bigint, principal_id bigint,
               expires_at timestamptz, revoked boolean, public_id text,
               trial_ends_at timestamptz, paid_seat_blocks int, paid_until timestamptz)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT t.id, t.workspace_id, t.gateway_id, t.principal_id, t.expires_at,
         t.revoked_at IS NOT NULL, gw.public_id, w.trial_ends_at, w.paid_seat_blocks, w.paid_until
  FROM gateway_tokens t
  JOIN gateways gw ON gw.workspace_id = t.workspace_id AND gw.id = t.gateway_id
  JOIN workspaces w ON w.id = t.workspace_id
  WHERE t.token_hash = p_hash;
$$;

-- mcpauth VerifyAccessToken: gateway public id and plan for an OAuth token.
CREATE OR REPLACE FUNCTION mcpkg_gateway_public_and_plan(p_workspace_id bigint, p_gateway_id bigint)
RETURNS TABLE (public_id text, trial_ends_at timestamptz, paid_seat_blocks int, paid_until timestamptz)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT gw.public_id, w.trial_ends_at, w.paid_seat_blocks, w.paid_until
  FROM gateways gw JOIN workspaces w ON w.id = gw.workspace_id
  WHERE gw.workspace_id = p_workspace_id AND gw.id = p_gateway_id;
$$;

-- console createWorkspace: new workspace plus its owner principal, atomically.
-- SECURITY DEFINER: workspaces and principals are row-level secured and the
-- runtime role has no workspace scope at this point; the table owner bypasses
-- the tenant policies. The owned-workspace cap stays in the caller (helper
-- mcpkg_owned_workspace_count) so the error stays a console-level conflict.
CREATE OR REPLACE FUNCTION mcpkg_workspace_create(p_account bigint, p_name text, p_trial_ends timestamptz)
RETURNS TABLE (workspace_id bigint, public_id text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  v_ws  bigint;
  v_pub text;
BEGIN
  v_pub := 'ws_' || substr(md5(random()::text || clock_timestamp()::text), 1, 20);
  INSERT INTO workspaces (public_id, name, created_by, trial_ends_at)
    VALUES (v_pub, p_name, p_account, p_trial_ends) RETURNING id INTO v_ws;
  INSERT INTO principals (workspace_id, kind, account_id, role)
    VALUES (v_ws, 'member', p_account, 'owner');
  RETURN QUERY SELECT v_ws, v_pub;
END $$;
