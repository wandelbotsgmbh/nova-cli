# ADR-0021: Sign-in to customer-hosted NOVA Cloud with profiles

- **Date:** 2026-12-17
- **Status:** proposed
- **Implementation:** login slice done (IC-1549); renewal, instance binding and list/create follow (IC-1551)

## Context

Customer-hosted NOVA Cloud deployments (`https://novacloud.<cluster-domain>`) sign in
with the customer's Microsoft Entra ID, not the Wandelbots Auth0. Discovery
(`pkg/clouddiscovery`) reads the public `GET /api/v0/config/cloud`; its web client ID
says nothing about which native flows a CLI may use. The existing login is per portal
environment (`logins.<env>`) and unknown environments fall back to production.

## Decision

- `nova login --cloud-url URL [--profile NAME]` stores the login in `profiles.<name>`
  (cloud URL, derived Portal API URL, tenant, CLI client, scopes, token). Profile:
  `--profile`, else `NOVA_PROFILE`, else `default` (AWS-style). Names are
  `[a-z0-9][a-z0-9_-]{0,62}`. `nova login --profile NAME` (or `NOVA_PROFILE`) signs in
  again to the profile's own cloud; an unknown profile is an error, never the legacy login.
- A profile stays bound to its cloud: another `--cloud-url` is refused, checked again
  under the config lock (`configfile.Update`), so a concurrent login can't retarget it.
- Profiles don't mix with `--env`, `--token` or `NOVA_ENV` (error). Without profile
  inputs `nova login` behaves as before; legacy `token`/`logins` are never touched.
- The policy is the optional `data.entra.cli` block: `client_id` (public client,
  GUID), `flows` (`pkce`, `device_code`), `scopes` (fully qualified delegated scopes of
  one API resource; identity scopes are ignored, `.default`, bare names and Microsoft
  Graph are rejected). Missing or invalid policy fails closed; the web client is never
  used. Endpoints are fixed: `https://login.microsoftonline.com/<tenant GUID>/oauth2/v2.0`.
  The CLI requests the policy's scopes plus `offline_access` and stores only the access
  token of that API (never an ID or Graph token), and no client secret exists.
- Flow choice: PKCE (S256, random state, listener on `127.0.0.1:<random>`, redirect
  `http://localhost:<port>`) when allowed and a local browser seems available; else
  Device Code if allowed. A device-only policy always uses Device Code, even with a
  browser. Device Code prints `verification_uri_complete`, or `verification_uri` and
  `user_code`, and tries to open the page; a failing browser only leaves the printed
  instructions. No local browser = SSH session, or no `DISPLAY`/`WAYLAND_DISPLAY` on
  Linux; a display is no proof, the launch result decides: a failed PKCE launch switches
  to Device Code (without a second launch) only if allowed, else prints the link to open
  by hand. The launch never blocks the login: it runs concurrently, and a launcher still
  running after a short grace counts as launched and is not waited for, so an accepted
  callback, Device Code polling, the timeout and cancellation proceed; launcher output
  is discarded. PKCE-only over SSH prints the link and the real callback port P: in a
  second terminal on the browser machine run `ssh -N -L 127.0.0.1:P:127.0.0.1:P
  <user>@<ssh-host>`, open the link there and keep the tunnel open until the CLI confirms
  the login (both ends loopback only). A wrong callback state aborts the login. OAuth
  errors are reduced to their error code.
- Storage vs routing: a profile login is stored in `profiles.<name>` (locked atomic
  write), never in the legacy `token`/`logins`; while a login is pending nothing is
  written, and profile selection (`--profile` → `NOVA_PROFILE` → `default`) routes to the
  profile's own NOVA Cloud, never through the portal environment fallback.
- Token requests use a plain client without debug body logging and without
  redirects. `config view` shows the profile name and cloud, never its token.
- `Profile.AuthorizeRequest` attaches the token only to HTTPS requests to the
  profile's own NOVA Cloud or Portal API host; the legacy `*.wandelbots.io` auth never
  sends profile tokens.

## Consequences

- Deployments must publish `data.entra.cli` (the Wandelbots deployment does not yet:
  login fails clearly there). Customer acceptance (IC-1550) is separate.
- Tokens are not renewed yet and no command uses profiles besides login (IC-1551).
- The loopback redirect uses `localhost`; the app registration needs the
  `http://localhost` public-client redirect URI.
