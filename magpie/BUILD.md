# Building the Magpie extension

Use Git, Python 3.9+ and Go 1.27.5 on a Unix host. From the repository root, choose a new output filename.

```sh
python3 magpie/build.py --test magpie-linux-arm64.tar.gz
```

The race tests need a host C compiler. The adapter tests use temporary
homes and local fixtures, including an ephemeral IPv4 loopback listener
for the console, callback routing and an update feed. Omit `--test` for
packaging alone.
The script fetches [Magpie v0.1.8072 at 885ede2b](https://github.com/yetone/magpie/tree/885ede2bd4aec87f7617dffe77d29a94d7526879)
(or use `--mirror PATH` with a local Git repository containing that commit).
It applies `entry.patch` and `directory.patch` and adds the files in `cli/`,
`gateway/`, `gui/`, `library/` and `provider/` to the corresponding packages under `internal/`.
Dependencies come directly from upstream go.mod and go.sum.

Package `0.1.8072` is adapter revision `r1` of upstream `v0.1.8072`.
The manifest uses a strictly increasing three-part package version. Record
the upstream tag, commit, package version and adapter revision in `NOTICE`.
For another adapter release on the same tag, increment the revision and
choose an unused package version above the last published one. Keep the
embedded Magpie version tied to the upstream tag, even if the numbers diverge.

The target is Linux arm64 v8.0 with CGO disabled and build tags
`nogui,grpcnotrace`. The icon, MIT license and third-party notices come from
the same checkout. Compare the printed SHA-256 values across two fresh
outputs using the same tool versions, including Python and zlib.
The script ignores host Go configuration files, flags, experiments and
FIPS selection. It keeps the configured module and build cache locations.

The launcher passes `cch-plugin`, `CCH_PLUGIN_ID=magpie`, identical absolute
`HOME` and `CCH_PLUGIN_DATA`, and a fresh `CCH_PLUGIN_SOCKET` in a private
directory. The plugin requires Linux seccomp with thread synchronization.
After binding the Unix socket and any authorized console listener it
blocks further listen calls, including in helpers. Only the exact model routes in `cli/cch_plugin.go` reach the gateway.
The internal health check sits outside the exported path prefix.
The manifest retains the existing request headers for client compatibility.
The launcher skips standalone client setup, migrations and background
keepalives.
The console requires the manifest argument `--cch-console`, a management
stream and the host grant `CCH_CONSOLE=1`. This mode uses the environment
user's home for agent discovery and a separate XDG directory for Magpie.
The page and authenticated tool callbacks share one ephemeral IPv4 loopback
listener and the same gateway as the Unix socket. The page uses upstream
authentication with a fresh key on each start. Upstream provider writes
are enabled. Update checks, self-installation and restarts are disabled in
both modes. Without a grant the service retains its dedicated user, read-only
providers, no TCP listener and HTTP 400 for subscription requests with tools.
SOCKS bridges and terminal tools that require their own listener are also
unavailable. On Linux arm64, `--test` includes the subprocess test that
attempts new TCP listeners. On other hosts this kernel check is skipped.

Account discovery follows the upstream default (on). It can inspect agent
sign-ins visible to the service, including Claude, Codex, Copilot and Google
agents, saved logins and plugin accounts. A separate service home and
restricted executable search path affect what it finds. See upstream
`internal/settings/accounts.go` and `internal/provider/account.go` (Accounts).
A successful health check gives no assurance of model access.

## Claude Code and rollback

With `CCH_PLUGIN_SOCKET` set, neither a missing CLI nor a version rejection
starts a Claude Code download. Install or update Claude Code in the environment
if prompted. A suitable local copy, including an earlier download allowed by
the user's settings, can still serve a request. Adding a setup token, importing
accounts, enabling, disabling or updating context-mode and background maintenance
cannot install Claude Code.
The upstream automatic download switch cannot override this policy. Turning
the switch off also excludes earlier downloads from discovery, as upstream does.
The explicit install command and user-initiated Claude sign-in retain the
0.1.6072 behavior and can still install Claude Code.

Back up `providers.json` before rolling back to 0.1.6072. That version
ignores new fields such as `isolated`, `offUntil` and `onlyAgents`. It can
reuse the CLI login, leave a timed pause in place indefinitely and ignore
agent restrictions. When 0.1.6072 next writes the file, it drops these
fields. Upgrading again cannot recover them without a backup.

## Provider discovery

The manifest also passes `--cch-manage-v1`. The launcher can supply fd 3,
a connected Unix stream with a root peer. Missing or mismatched descriptors
leave inference running. The stream accepts `inspect`, `recheck` and `console`,
with increasing sequence numbers starting at 1 and an empty JSON body.
Requests and replies include a final LF and are limited to 16 and 64 KiB.
The console action returns the sign-in link only to the guest launcher for
immediate opening in the guest browser. Never log this response.
Malformed input closes the stream. The HTTP routes do not expose this API.

A recheck reads local files and can ask the Claude CLI for status. Inspect
can refresh status in the background. Neither operation fetches a model list.
Counts reflect exposed models, including local catalogs. A null count is
unknown. Discovery failures, including unverified third-party sources, make
the result incomplete. Only fixed display names and instance-scoped identifiers
are returned. Discovery skips automatic login recording. Without a console
grant, catalog edits (including learned settings) are rejected. Claude
request failures and recoveries do not change saved sign-in status in
that mode. An existing refusal remains in force for that credential because
a retry would need to reserve its slot on disk. Console mode keeps the
upstream retry behavior.

Read-only provider settings do not mean a read-only filesystem. Inference
can still persist refreshed credentials and runtime data such as usage in
the private service home. Credential sync can also keep sign-out state
when Claude Code explicitly clears its tokens.
Recovery prefers a valid main configuration over its backup and repairs a
missing or damaged copy in the private service directory. Reads may tighten
the directory permissions to 0700. Unsafe backup paths are left alone and
make the result incomplete. An unsafe main file yields a storage error.

To exercise the inherited stream, cross-compile the probe with
`CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -p 2 -o managecheck magpie/managecheck/main_linux.go`.
Run `./managecheck /candidate` as root **only in a fresh offline Linux arm64
guest** with loopback, procfs, a writable temporary directory, a POSIX shell
and basic utilities. The candidate runs as uid 1200. The probe uses synthetic
files, a local HTTP fixture and a stub executable. Discard the guest afterward.

## Offline comparison

Build the probe with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -p 2 -o check magpie/check/main.go`.
Run `./check ./reference ./candidate` with the two extracted executables as
an unprivileged user **only in a disposable Linux arm64 guest with no external
network or shared files**. Enable loopback and mount procfs. The probe creates
fresh homes, prints HTTP outcomes without following redirects, checks a
partial request timeout, and uses a loopback fixture to check live streaming
and cancellation. Separately monitor the guest's TCP and TCP6 socket tables
during the run. Only the probe's own loopback fixture should listen.
No accounts or API keys are needed.
