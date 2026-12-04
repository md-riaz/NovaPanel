# Starter identity

Run the native commands locally as the panel service user, with the same database and environment as the web process. Run `novapanel migrate --force` before the first bootstrap.

- `novapanel owner:bootstrap <email>` creates the only owner. Enter one 12- to 72-byte password line on stdin (no echo on an interactive terminal), or pipe it from a trusted secret source. Do not put the password in command arguments, environment variables, or shell history. Running bootstrap again cannot replace the owner.
- `novapanel token:create <name> <comma-scopes>` prints `<id> <secret>` to stdout once. Allowed scopes are `sites:read`, `sites:write`, and `jobs:read`; each must be explicitly granted. Keep stdout private. Use `Authorization: Bearer <secret>` on API calls; browser cookies do not authenticate those calls.
- `novapanel token:revoke <id>` revokes the token identified by the printed ID. A new token is required to restore access.
