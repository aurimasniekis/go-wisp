# Security policy

Wisp holds one person's conversations, memory and credentials for the services it acts on, and it runs
Claude Code sessions on their machines. Please report vulnerabilities privately.

## Reporting

- Use GitHub's private vulnerability reporting: "Report a vulnerability" on the repository's
  [Security tab](https://github.com/aurimasniekis/go-wisp/security/advisories/new).
- Do not open public issues for suspected vulnerabilities.
- Include the affected version or commit, the configuration, reproduction steps and the impact. Never include
  real tokens, passwords, conversations or other personal data.

## Supported versions

Only the latest release is supported. Fixes go to the `main` branch and into the next release.

## Security model in short

- **Protected:** the operator's conversations, memory, secrets and Telegram session. Stored secrets and the Telegram
  session are encrypted; the key-encryption key is kept outside the database
  ([docs/console.md](docs/console.md#secrets)). Conversations, memory, files, audio and worker recordings are not
  encrypted: protect the disk, and encrypt backups.
- **Access:** the console and API need a signed-in account or an API token, with roles; writes through the API are in
  the audit log (keystrokes typed into a taken-over worker terminal are not).
- **Not protected from:** whoever controls the host, wisp's user or its Docker daemon. The workers run as wisp's own
  user with nothing between them and wisp, and they read untrusted text: a worker that is talked into it can read
  everything Wisp holds, the key included. The brain runs in containers, but Wisp doesn't filter their network traffic.
  Read [docs/deployment.md](docs/deployment.md#what-the-workers-and-the-playground-can-do) before you run it on a
  server.
- **Dependencies** are checked in CI with `govulncheck`, and gosec runs as part of golangci-lint.

## Review

No external security review has been done.
