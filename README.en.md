# Agenten-Diener

> Deutsch: [README.md](README.md)

A small daemon (Go, static single binary) that runs on every machine of a
home/lab network and lets AI agents (or humans) **execute jobs
asynchronously**: submit, wait, get a clean result — and above all:
**no orphaned processes** when something goes wrong or the agent
disappears.

Core principle: **helper, not gatekeeper.** The daemon grants no approvals
and restricts nothing. It works jobs off cleanly, reports errors loudly and
honestly, and guarantees that it cleans up its processes.

## Why

Processes started directly over SSH get reparented to init when the session
aborts — they keep running as orphans and block resources (GPU, ports).
The daemon owns the processes locally in its own cgroup (Linux cgroup v2)
and provably kills the entire process tree.

- Backend **cgroup2** (preferred): the only backend that reports
  `cleanup: verified` (= cgroup empty AND directory removed).
- Backend **setpgid** (fallback on cgroup-v1 systems): process-group kill,
  always reports `unverified` only — honest instead of a false guarantee.

## Build

Prerequisite: Go ≥ 1.22 (stdlib plus two pinned dependencies).

```bash
GOTOOLCHAIN=local CGO_ENABLED=0 go build -o agenten-diener ./cmd/diener
go test ./...
```

## Setting up a machine

```bash
./agenten-diener setup --check     # read-only: cgroup delegation, tmux, port,
                                   # systemd --user + linger, directories —
                                   # for anything MISSING the fix command is shown
./agenten-diener setup --install   # directories, config skeleton (never
                                   # overwrites), systemd user unit, linger;
                                   # does NOT start the daemon by itself
systemctl --user start agenten-diener.service   # starting stays a separate step
```

Without systemd (e.g. Devuan): start the daemon manually
(`agenten-diener --config ~/.agenten-diener/config.json`) and register the
start in the system's init layer.

**Windows:** the setup installer (`setup-<build>.exe`, run elevated; TLS
variant: `setup-tls-<build>.exe` — see "Optional transport encryption")
installs the `agenten-diener` service via the bundled NSSM (NSSM 2.24.1
Win64, sha256-pinned in the installer, GPL license alongside in
`.agenten-diener\`): start type Automatic (**boot without sign-in**), NSSM
restarts the daemon on every exit (15 s delay), console output goes to
`%USERPROFILE%\.agenten-diener\logs\service.log`. A leftover ONLOGON task
from earlier builds is removed automatically. Control:

```
nssm status agenten-diener       ; RUNNING/STOPPED
nssm start agenten-diener        ; start by hand
nssm stop agenten-diener         ; planned stop (NOT a task kill —
                                 ; NSSM would restart immediately)
setup-<build>.exe --uninstall    ; removes service, firewall rule, Programs list entry
```

The service runs as LocalSystem; the daemon's directories stay in the user
profile (`--home` is set by the service, config/token/logs as on Linux).

Configuration: `~/.agenten-diener/config.json` (default port 8471, default
`max_concurrency` 1, backend `auto`, timeout cap
`job_default_timeout_sec` 3600, path whitelist `allowed_roots`).

## Optional transport encryption (TLS)

The default is plain HTTP — inside your own LAN the agent token provides
protection. TLS is an optional per-machine add-on, with no fallback in
either direction: without a `tls` field in the config the daemon listens
HTTP, with the field it listens HTTPS — `cert` AND `key` are both required
(a half-provided setup is a loud startup abort, never a degraded HTTP mode).

Enabling it on the machine:

```bash
./agenten-diener setup --tls-init
# creates ~/.agenten-diener/tls/:
#   ca.crt / ca.key     own CA (ECDSA P-256, 10 years; ca.key mode 0600)
#   server.crt / .key   server certificate (ECDSA P-256, 825 days), SAN:
#                       hostname, localhost and all non-loopback IPs
# writes the tls field {cert, key} into config.json; idempotent — the CA is
# reused, only the server certificate is renewed (re-run before expiry too)
systemctl --user restart agenten-diener.service
curl --cacert ~/.agenten-diener/tls/ca.crt https://127.0.0.1:8471/health
# /health then reports "tls": true
```

An interactive `setup --install` asks `enable TLS? (y/N) [N]`;
non-interactive runs always stay at N. `setup --check` reports the state:
`disabled (HTTP)`, `active (cert valid until …)` or `missing` — with the
fix command `setup --tls-init`.

Client side: the certificate comes from an own CA that no system trust
store knows — every client pins the target machine's CA file (`ca.crt`,
public):

```bash
curl --cacert ~/.agenten-diener/tls/ca.crt https://host-a:8471/health
```

In the agent CLI's fleet config the field is `ca_cert`:

```json
{"hosts": {"host-a": "https://host-a:8471"},
 "agent": "hermes",
 "token_dir": "~/.agenten-diener-token",
 "ca_cert": "/home/user/.agenten-diener-ca/host-a.crt"}
```

Without `ca_cert` the CLI uses the system roots — an https daemon with its
own CA then fails loudly at the transport, never silently insecure; a
missing or unreadable CA file is a loud error as well. Several TLS machines:
their `ca.crt` files can be concatenated into one PEM file (multiple
certificates per file are allowed). The private keys (`ca.key`,
`server.key`) never leave the target machine.

**Windows:** same procedure — `setup --tls-init` on the machine, the daemon
serves HTTPS. The clickable installer exists in two variants:
`agenten-diener-setup-<build>.exe` (HTTP, default) and
`agenten-diener-setup-tls-<build>.exe` (TLS variant: runs
`setup --tls-init` after installation and serves HTTPS from the first
start). Mixing both variants in one fleet is explicitly supported: each
machine serves what its variant says; the fleet config carries `http://`
or `https://` per host, the `ca_cert` bundle collects the public `ca.crt`
of all TLS machines. Running `agenten-diener setup --install` directly in
a console also asks `enable TLS? (y/N) [N]` on Windows; the setup.exe
child process is not a TTY and answers with the default N.

## Usage

Create an agent (the token is shown exactly once, only its SHA-256 hash is
stored):

```bash
./agenten-diener admin add-agent --agent-id hermes --type hermes --host host-a
# store the token safely, e.g. ~/.agenten-diener-token/hermes (chmod 600)
```

Submit a job and fetch the result:

```bash
T=$(cat ~/.agenten-diener-token/hermes)
curl -X POST http://127.0.0.1:8471/api/v1/jobs \
  -H "X-Diener-Token: $T" -H "Content-Type: application/json" \
  -d '{"capability":"exec","payload":{"argv":["/bin/echo","hello"],"timeout_sec":30},
       "request_id":"example-1"}'
curl -H "X-Diener-Token: $T" http://127.0.0.1:8471/api/v1/jobs/<job_id>
```

`request_id` makes submission idempotent: the same request again → the same
job ID, no second run.

### API (port 8471, header `X-Diener-Token`)

| Route | Purpose |
|---|---|
| `GET /health` | Status without token (backend + reason) |
| `GET /api/v1/capabilities` | Self-description incl. JSON schema |
| `POST /api/v1/jobs` | Submit a job |
| `GET /api/v1/jobs?agent_id=&project=&status=&limit=&after_seq=` | List (cursor) |
| `GET /api/v1/jobs/{id}` | Single job incl. result |
| `POST /api/v1/jobs/{id}/cancel` | Cancel (process tree gets killed) |
| `POST /api/v1/queue/pause` / `resume` | Stop/resume the pump |
| `GET /api/v1/agents` | Agent list without any secrets |
| `GET /api/v1/journal` | Event journal (JSONL, filterable) |

### Capabilities (catalog v1, grows modularly)

`exec` (argv directly, no shell parser), `run_script` (script from
`~/.agenten-diener/scripts/`), `file_stat`, `file_fetch` (Base64, 10 MB
cap), `gpu_status` (read-only report), `journal_query`.

### Drop inbox (job as a signed file)

For agents without HTTP access: drop a signed envelope (Ed25519) as JSON
into `~/.agenten-diener/inbox/`; the daemon accepts it atomically and
rejects tampered files loudly into `inbox/rejected/`. Sign with
`agenten-diener sign --key … --payload … --key-id …`.

## Behaviour in brief

- Loud errors, no hidden fallback chains; every state is reported in a
  measurable way (`done/failed/timeout/cancelled/interrupted`,
  `cleanup: verified/unverified/failed`).
- Daemon restart: running jobs become `interrupted` (no automatic
  restart), old processes are killed beforehand via their cgroup or via a
  start-time gate (PID-recycling protection).
- Auth: static token per agent; optionally Ed25519-signed jobs with
  origin verification.

## Adding a machine to the fleet

A fleet consists of any number of machines, each with its own daemon.
A new machine is a normal operation, not an error case — four steps:

1. **Install the new machine.** Windows: start `setup.exe` elevated (it
   ends visibly with "Installation successful"; the installer registers
   the `agenten-diener` service via the bundled NSSM and removes a legacy
   ONLOGON task automatically). Linux: `setup --install` (see "Setting up
   a machine").
2. **Use the shared agent token.** Fleet convention: ONE shared token per
   agent on all machines — it is the execution key of the whole fleet.
   **The token never lives on GitHub.** Where to get the token:
   - If the fleet already has machines (e.g. Linux daemons), the token is
     already there: `~/.agenten-diener-token/hermes` — just copy it to the
     new machine.
   - The operator's durable store is a private Gitea repo `diener-token`
     (LAN-only, file `hermes`):
     `git clone git@<gitea-host>:<user>/diener-token.git`.
   Place the token file **before** installing — Windows:
   `%USERPROFILE%\.agenten-diener-token\hermes`, Linux:
   `~/.agenten-diener-token/hermes`. The installer uses an existing file
   unchanged (log line "token present (NOT changed)"); if it is missing it
   generates a random token. If installation already happened without an
   existing token, the operator aligns it:
   `diener admin rotate-token --agent-id hermes --token-file <token-file>`.
3. **Register the host on the agent side.** Add it under `hosts` in the
   agent's `diener-cli.json`: `"<name>": "http://<ip>:8471"`.
4. **Acceptance test.** `diener-cli fleet` (new machine "ok"), then one
   test job with a deliberate error exit — it proves acceptance,
   execution, exit code and `stdout_tail` in a single run:
   `diener-cli submit --host <name> --cap exec --argv '["/bin/sh","-c","echo PROOF; exit 3"]' --wait`
   (Windows target: `--argv '["cmd","/c","echo PROOF & exit 3"]'`).
   Expected: `state=failed`, `exit_code=3`, `stdout_tail` contains `PROOF`.

## Troubleshooting

**Symptom: `diener-cli fleet` reports "transport to … failed" or "i/o
timeout", port 8471 is closed.** That means: the daemon is NOT running on
the target machine — it is not a network problem. Most common causes:

- **Machine rebooted but the service still not running.** The daemon is a
  real Windows service (NSSM, bundled in setup) and starts at boot —
  signing in is no longer required. If it still doesn't run: the service
  is missing (`sc query agenten-diener`) or the NSSM service is broken
  (`nssm status agenten-diener`).
- **Process killed — automatic restart.** NSSM restarts the daemon on
  every exit (15 s delay). Planned stops therefore always go through
  `nssm stop agenten-diener` — not through a task kill.
- **Machine in sleep mode** (laptops) — wake it first.

Check on the target machine (Windows, ordinary command prompt):

```
sc query agenten-diener
nssm status agenten-diener
tasklist /FI "IMAGENAME eq agenten-diener.exe"
```

Start: `nssm start agenten-diener`. Linux: `systemctl status
agenten-diener` respectively `sudo /etc/init.d/agenten-diener restart`.

**Symptom: every request returns 401.** The token in `token_dir/<agent>`
does not match the token registered on the machine. Fleet convention: ONE
shared token per agent on all machines. Align it with:

```
diener admin rotate-token --agent-id <agent> --token-file <file-with-token>
```

## Agent tooling: diener-cli and diener-mcp

`diener-cli` is the tool for agents to operate the fleet (usable in any
language, no dependencies):

```
diener-cli --config fleet.json --agent hermes submit --host H --cap exec \
    --argv '["make","-j4"]' --project build --wait
diener-cli ... wait --host H JOBID        # dock onto a running job
diener-cli ... status|cancel --host H JOBID
diener-cli ... jobs --host H [--status done] [--project P]
diener-cli ... caps --host H              # what a daemon can do
diener-cli ... fleet                      # health of all hosts
```

Exit codes: 0 done, 1 job ended not successfully, 2 infrastructure/usage
error (loud, with host/context). Fleet config: `{"hosts":
{"name":"http://host:8471"}, "token_dir": "~/.agenten-diener-token"}` —
for https daemons additionally `"ca_cert": "<path to CA file>"` (section
"Optional transport encryption").

`diener-mcp` is a thin MCP server (stdio, JSON-RPC 2.0) on top of it: the
same seven tools (`submit`, `wait`, `status`, `cancel`, `jobs`, `caps`,
`fleet`) for agents with MCP support. It contains no logic of its own —
every call runs through the CLI, errors and exit codes are identical
(`isError` in the result). Start:

```
diener-mcp --config fleet.json --agent hermes
```

### Teaching it to the agent

Two paths, both combinable:

**1. CLI path (works with any agent that knows shell commands).** Build
both binaries (`go build -o diener-cli ./cmd/diener-cli`,
`go build -o diener-mcp ./cmd/diener-mcp`) and put `diener-cli` on the
agent's `PATH`. Fleet config and token file belong to the agent's name,
e.g.:

```json
// fleet.json
{"hosts": {"host-a": "http://host-a:8471"},
 "token_dir": "/home/user/.agenten-diener-token"}
```

Then give the agent a few lines in its working instructions (AGENTS.md,
system prompt or similar) — that is all it needs:

> Jobs run asynchronously on remote machines. Submit:
> `diener-cli --config fleet.json --agent <name> submit --host H --cap exec
> --argv '[...]' --wait`. Submit long jobs without `--wait` and dock onto
> them with `wait --host H JOBID`. What a machine can do: `caps --host H`,
> health of all: `fleet`. Exit 0 = done, 1 = job failed, 2 = operator
> error.

**2. MCP path (for agents with MCP support).** Register `diener-mcp` in
the agent's MCP configuration:

```json
{"mcpServers": {"agenten-diener": {
  "command": "/home/user/bin/diener-mcp",
  "args": ["--config", "/home/user/fleet.json", "--agent", "hermes"]
}}}
```

The agent then sees `submit`, `wait`, `status`, `cancel`, `jobs`, `caps`
and `fleet` as native tools — including error messages and exit-code
grading (`isError`). Both paths go through the same CLI; behaviour, errors
and token handling are identical.
