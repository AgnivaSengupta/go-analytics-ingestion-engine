# Security Policy

## Supported versions

This project is pre-1.0: only the latest `main` receives security fixes.

## Reporting a vulnerability

Please report vulnerabilities privately to the repository owner via GitHub
security advisories ("Report a vulnerability" under the Security tab), or open
a private security advisory. Do **not** open a public issue for security
problems.

Include if possible: a description, reproduction steps, affected endpoints or
components, and impact assessment. You will get an acknowledgement within a
few days.

## Scope notes for self-hosters

- Set a strong `JWT_SECRET`; it gates all dashboard/query authentication.
- Ingestion API keys are stored only as SHA-256 hashes and are shown once.
- CORS is currently permissive in the API server; run behind a reverse proxy
  and restrict origins until per-key rate limiting and CORS allowlists land
  (see `docs/v2-implementation-plan.md`, Phase 5).
