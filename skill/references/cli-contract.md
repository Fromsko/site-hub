# SiteHub CLI Contract

## Output
- `stdout`: single-line JSON object `{ "ok": true|false, "data": ..., "url": "...", "error": { "code": "...", "message": "..." } }`
- `stderr`: human-readable progress text

## Exit Codes
- `0`: Success
- `2`: Invalid arguments or local packaging error
- `3`: Unauthorized / invalid Bearer token
- `4`: Feature disabled on server (e.g. `DOCKER_DISABLED`)
- `5`: Network or deployment execution error
