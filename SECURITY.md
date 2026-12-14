# Security policy

Wisp will hold one person's conversations, memory and credentials for the services it acts on, and it runs
Claude Code sessions on their machines. Please report vulnerabilities privately.

## Reporting

- Use GitHub's private vulnerability reporting: "Report a vulnerability" on the repository's
  [Security tab](https://github.com/aurimasniekis/go-wisp/security/advisories/new).
- Do not open public issues for suspected vulnerabilities.
- Include the affected version or commit, the configuration, reproduction steps and the impact. Never include
  real tokens, passwords, conversations or other personal data.

## Supported versions

Wisp has no release yet. Once it has, fixes go to the `main` branch and into the next release, and only the
latest release is supported.

## Security model in short

There is no product code yet, so there is no security model to describe. This section will say what Wisp
protects, from whom, and what it trusts, before the first release.

- **Dependencies** are checked in CI with `govulncheck`, and gosec runs as part of golangci-lint.

## Review

No external security review has been done.
