# ADR-0022: Route cloud operations and requests through the selected login profile

- **Date:** 2026-12-17
- **Status:** proposed
- **Implementation:** in progress (IC-1551); command-specific validation in IC-1552–IC-1556

## Context

ADR-0021 stores customer-hosted NOVA Cloud logins in `profiles.<name>`, but cloud
entries, the portal client and request auth only knew portal environments
(`env`, `oauth.SendsTokenTo` = any `*.wandelbots.io` host, unknown environments fall
back to production in `pkg/portal`). A customer cloud can live below `wandelbots.io`
itself (the WB environment `novacloud.wb.wandelbots.io`), so the suffix rule would
hand the portal login to its hosts.

## Decision

- Cloud entries get an optional `profile` field (instead of `env`). The login of an
  invocation: `--profile`, else `NOVA_PROFILE`, else the target entry's `profile`;
  cloud operations without an entry (`instance list/create`, `select <id>`, start/stop/
  delete/info/keep-alive by id) use the profile `default` if it exists and no
  `--env`/`NOVA_ENV` is given; otherwise the portal environment as before. Only a
  truly absent `default` falls back: a configured but malformed one is an error. Legacy
  entries keep their `env`.
- Contradictions are errors, never a rebind or fallback: `--profile` with `--env`, a
  profile on a legacy entry, `--env` or another profile on a profile entry, an unknown
  profile. They are checked before anything is written (`instance select` of an
  existing entry too). `nova login token` prints the token of the invocation's login
  (the profile's for a profile target), never the portal login in its place.
- A profile's Portal is its derived `https://api.portal.<cluster-domain>`
  (`portal.NewProfilePortal`); redirects are not followed, there is no production
  fallback. Instances it lists or creates are bound to the profile and stored as
  `https://<host>`.
- A profile's token goes only over HTTPS to its NOVA Cloud, its Portal and instance
  hosts that its authenticated Portal returned (or a bound entry holds) and that are
  strictly below its cluster domain (`oauth.ProfileSession`). It is renewed per request
  when it expires within two minutes, never interactively (ADR-0021 renewal); sign-in
  required ends with `nova login --profile NAME` (keep-alive stops at once, before
  starting its command; a temporarily unavailable renewal is retried). No client
  follows a redirect of a request carrying a profile's login (`oauth.NoProfileRedirect`,
  the MCP client's check): net/http keeps the header on redirects to subdomains.
- While a profile session is active the portal login is never used (`LoadToken` fails)
  and basic auth is neither read nor sent;
  without one, the portal login is never sent to a host of any configured profile.
- A remote ID that a profile entry shares with an entry of another deployment is
  refused (create/select) or ambiguous (lookup by ID); select by name. The general
  cross-environment ID collision stays IC-1546.
- `nova mcp` authorizes each request with the login of the instance its tool call is
  pinned to (`novaapi.Target.Profile`); `use_instance` applies the same rules and never
  writes the config. `instance prune` lists profile entries through their own Portal.

## Alternatives

- **Trust every host below the cluster domain:** simpler, but a suffix alone isn't
  proof the host belongs to the deployment; also requiring the authenticated Portal as
  source keeps foreign hosts out of entries.
- **Map profiles onto environments:** would reuse the production fallback and mix logins.

## Consequences

- Users with a `default` profile get it for unbound cloud operations; `--env prod`
  reaches portal.wandelbots.io explicitly.
- Request auth is one process-wide session per invocation; only `nova mcp` switches
  (per pinned target). Commands that read the portal login directly (license
  activation, app env files, bootstrap) fail closed under a profile until their
  customer support is validated (IC-1552–IC-1556).
