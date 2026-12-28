# Building the Magpie extension

Use Git, Python 3.9+ and Go 1.27.4 on a Unix host. From the repository root, choose a new output filename.

```sh
python3 magpie/build.py --test magpie-linux-arm64.tar.gz
```

The race tests need a host C compiler. Omit `--test` for packaging alone.
The script fetches [Magpie at 3273233a](https://github.com/yetone/magpie/tree/3273233ae53d0aa3e5f2e6ceb8bb149bfba5c143)
(or use `--mirror PATH` with a local Git repository containing that commit).
It applies `entry.patch` and adds the files in `cli/` and `gateway/` to the corresponding upstream packages under `internal/`.
The target is Linux arm64 v8.0 with CGO disabled and build tags
`nogui,grpcnotrace`. The icon, MIT license and third-party notices come from
the same checkout. Compare the printed SHA-256 values across two fresh
outputs using the same tool versions, including Python and zlib.

The launcher passes `cch-plugin`, `CCH_PLUGIN_ID=magpie`, identical absolute
`HOME` and `CCH_PLUGIN_DATA`, and a fresh `CCH_PLUGIN_SOCKET` in a private
directory. The plugin requires Linux seccomp with thread synchronization.
After opening the Unix socket it blocks further listen calls, including in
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
