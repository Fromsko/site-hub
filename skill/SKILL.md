---
name: sitehub-deploy
description: Publish static sites, multi-file reports, single-page HTMLs, or prebuilt Docker services to the intranet SiteHub server. Use when the user asks to deploy, publish, or share a page/site/service on the intranet.
version: "0.1.0"
---

# SiteHub Intranet Deployment

Use the bundled `sitehub` CLI for all intranet deployments. Treat `stdout` JSON as authoritative and `stderr` as progress output.

## Prerequisites

Ensure environment variables are set:
- `SITEHUB_URL`: Intranet server URL (e.g. `http://192.168.1.x:9010`)
- `SITEHUB_TOKEN`: Bearer token issued by the SiteHub administrator

Run preflight first:
```bash
./bin/linux-amd64/sitehub check --json
```

## Classify & Publish

1. **Static Site (`static`)**: Directory contains `index.html` and relative assets (`./assets/...`).
   - Verify relative paths (e.g. Vite `base: './'`) because sites are served under `/s/<slug>/`.
   - Create site (if new) and deploy:
     ```bash
     sitehub sites create --slug <slug> --title "<title>" --type static --json
     sitehub deploy static --site <slug> --dir <dist-dir> --json
     ```
2. **Single Page (`single_page`)**: One self-contained `.html` file.
   ```bash
   sitehub sites create --slug <slug> --title "<title>" --type single_page --json
   sitehub deploy page --site <slug> --file <index.html> --json
   ```
3. **Prebuilt Docker App (`docker_app`)**: Requires `docker_enabled: true` from `check`. Reserved for Phase 2.

Read `references/cli-contract.md` for exit codes and JSON schemas.
