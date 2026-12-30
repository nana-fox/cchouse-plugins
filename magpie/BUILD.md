# Building the Magpie extension

Use Git, Python 3.9+ and Go 1.27.5 on a Unix host. From the repository root, choose a new output filename.

```sh
python3 magpie/build.py --test magpie-linux-arm64.tar.gz
```

The race tests need a host C compiler. Omit `--test` for packaging alone.
The script fetches [Magpie at 3273233a](https://github.com/yetone/magpie/tree/3273233ae53d0aa3e5f2e6ceb8bb149bfba5c143)
(or use `--mirror PATH` with a local Git repository containing that commit).
It applies `entry.patch`, `directory.patch`, `web.patch` and `deps.patch` and adds the files in `cli/`, `gateway/`, `gui/` and `provider/` to the corresponding upstream packages under `internal/`.
The dependency patch selects x/net v0.64.0, x/image v0.45.0 and compress v1.20.2.
Minimum version selection also raises x/crypto to v0.60.0, x/sys to v0.50.0,
x/term to v0.48.0, x/text to v0.44.0 and x/sync to v0.25.0.
The target is Linux arm64 v8.0 with CGO disabled and build tags
`nogui,grpcnotrace`. The icon, MIT license and third-party notices come from
the same checkout. Compare the printed SHA-256 values across two fresh
outputs using the same tool versions, including Python and zlib.

The launcher passes `cch-plugin`, `CCH_PLUGIN_ID=magpie`, identical absolute
`HOME` and `CCH_PLUGIN_DATA`, and a fresh `CCH_PLUGIN_SOCKET` in a private
directory. The plugin requires Linux seccomp with thread synchronization.
After opening its Unix sockets it blocks further listen calls, including in
helpers. Only the exact model routes in `cli/cch_plugin.go` reach the gateway.
The internal health check sits outside the exported path prefix.
The manifest retains the existing request headers for client compatibility.
The launcher skips standalone client setup, migrations and background
keepalives. Claude subscription runs with tools are refused because their
upstream helper expects a TCP callback server. The extension has none.
SOCKS bridges and terminal tools that require their own listener are also
unavailable. On Linux arm64, `--test` includes the subprocess test that
attempts new TCP listeners. On other hosts this kernel check is skipped.

Account discovery follows the upstream default (on). It can inspect agent
sign-ins visible to the service, including Claude, Codex, Copilot and Google
agents, saved logins and plugin accounts. A separate service home and
restricted executable search path affect what it finds. See upstream
`internal/settings/accounts.go` and `internal/provider/account.go` (Accounts).
A successful health check gives no assurance of model access.

## Provider discovery

The manifest also passes `--cch-manage-v1`. The launcher can supply fd 3,
a connected Unix stream with a root peer. Missing or mismatched descriptors
leave inference running. The stream accepts only `inspect` and `recheck`,
with increasing sequence numbers starting at 1 and an empty JSON body.
Requests and replies include a final LF and are limited to 16 and 64 KiB.
Malformed input closes the stream. The HTTP routes do not expose this API.

A recheck reads local files and can ask the Claude CLI for status. Inspect
can refresh status in the background. Neither operation fetches a model list.
Counts reflect exposed models, including local catalogs. A null count is
unknown. Discovery failures, including unverified third-party sources, make
the result incomplete. Only fixed display names and instance-scoped identifiers
are returned. The extension skips automatic login recording and configuration
learning. A later inference request may have to retry the same adjustment.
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

## In-guest console

The optional final argument `--cch-web-v1` enables a separate `web.sock`
(mode 0600) next to the model socket. The service still has no TCP listener.
The guest daemon checks the running instance and relays traffic from a
temporary random loopback port. The plugin accepts only root peers. A
control stream initializes the upstream browser handler with the same
gateway used for inference. A data stream can carry only HTTP for that
opening. See `cli/cch_web.go` for the wire format.

The browser exchanges a single-use ticket for a host-only HttpOnly cookie.
A new opening replaces the previous session. Saving providers can change
which models are available to clients immediately. Only authenticated
console requests can commit manual provider edits. The adapter rechecks
the session at the write. The inference path, background jobs, read-only
directory and automatically discovered subscriptions retain their write
restrictions. Client setup affects
the private service home. Flows requiring a TCP callback are unavailable.
Restart and updates go through the extension manager. The adapter never
starts the updater. It blocks checks, downloads, installation and changes
to the update channel, including changes from the general settings form.
An older guest can run inference and discovery without opening the console.
The offline probe above checks Unix socket permissions, root admission and
continued model service.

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
