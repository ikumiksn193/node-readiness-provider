# Security Policy

## Supported Versions

Only the latest release receives security fixes.

## Reporting a Vulnerability

Please do **not** open a public issue for security problems.

Report vulnerabilities privately via
[GitHub Security Advisories](https://github.com/node-readiness-provider/node-readiness-provider/security/advisories/new).
You should receive a response within a week.

Please include a description of the issue, steps to reproduce, and the
affected version or commit. Keep in mind the controller's write surface when
assessing impact: it patches `nodes/status` (conditions) cluster-wide and,
when `removeTaint` is used, `nodes` (spec.taints).
