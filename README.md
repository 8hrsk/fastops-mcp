# FastOps MCP

**English** · [Русский](README.ru.md) · [Windows releases](https://github.com/8hrsk/fastops-mcp/releases/latest)

FastOps is a Windows-only MCP server written in Go. Codex keeps one process open over standard input and output (stdio). File reads, directory listings and text searches run inside that process. The `git` and `exec` tools launch programs directly. Use `powershell` for shell syntax.

[Download x64](https://github.com/8hrsk/fastops-mcp/releases/latest/download/fastops-windows-x64.zip) · [Download ARM64](https://github.com/8hrsk/fastops-mcp/releases/latest/download/fastops-windows-arm64.zip) · [SHA-256 checksums](https://github.com/8hrsk/fastops-mcp/releases/latest/download/SHA256SUMS.txt)

## Install and run

1. Download **x64** for Intel or AMD PCs, or **ARM64** for Windows on Arm. Extract the ZIP to `%LOCALAPPDATA%\FastOps` so that `fastops.exe` sits directly in that directory. The binary needs neither Go nor Python.
2. With the Codex CLI installed, run the following in PowerShell.

```powershell
$exe = Join-Path $env:LOCALAPPDATA 'FastOps\fastops.exe'
if (!(Test-Path -LiteralPath $exe -PathType Leaf)) { throw "Missing $exe" }
codex mcp add fastops -- "$exe"
codex mcp get fastops
```

3. Start a new Codex session in a project folder. If the desktop app still shows the old tool list, restart it. Try **“Use fastops to list the first five entries in this project.”**

Codex starts and stops the server. Running `fastops.exe` manually opens a stdio session that waits for MCP messages. There is no network listener or Windows service.

### Manual configuration

As an alternative to `codex mcp add`, edit `%USERPROFILE%\.codex\config.toml`. Replace the example path with the absolute path to the executable. Edit an existing `fastops` section in place. The 130-second client timeout accommodates the longest supported command.

```toml
[mcp_servers.fastops]
command = 'C:\Users\YOUR_NAME\AppData\Local\FastOps\fastops.exe'
tool_timeout_sec = 130
```

Other stdio clients can launch the same executable with no arguments. Set the working directory to the project root. To unregister the server from Codex, run `codex mcp remove fastops`.

## Tools

| Tool | Example arguments | Result |
| --- | --- | --- |
| `list` | `{"glob":"*.go","limit":10}` | Sorted names, with a trailing slash for directories |
| `read` | `{"path":"main.go","start":10,"limit":20}` | UTF-8 lines 10–29, if present |
| `search` | `{"query":"func ","glob":"*.go","limit":8}` | Recursive matches with paths and line numbers |
| `batch` | `{"items":[{"op":"list"},{"op":"read","path":"go.mod"}]}` | Up to 12 ordered file queries in one call |
| `tree` | `{"depth":2}` | Compact indented workspace tree, depth 1–32 |
| `stat` | `{"path":"go.mod","sha256":true}` | Type, size, UTC modification time and optional digest |
| `read_many` | `{"files":[{"path":"go.mod"},{"path":"main.go","start":4,"limit":6}]}` | Up to 12 ranges in request order |
| `outline` | `{"path":"main.go"}` | Go declarations (parser, 2 MiB limit) or heuristic Python, JS/TS and Rust declarations |
| `search_context` | `{"query":"func main","context":3}` | Matches with up to 8 adjacent lines per side |
| `git_diff` | `{"staged":true,"path":"main.go","context":2}` | Tracked changes in a trusted Git repository. Use `summary` for diff statistics |
| `git` | `{"args":["log","-3","--oneline"]}` | Direct Git with literal arguments. Empty request runs `git status -sb` |
| `powershell` | `{"script":"1..5 \| Where-Object { $_ % 2 }"}` | Multiline scripts, pipelines and cmdlets |
| `exec` | `{"program":"go","args":["test","./..."],"env":{"CGO_ENABLED":"0"}}` | Direct executable with literal arguments, combined output and error on nonzero exit |

File tools use the server's starting directory as their root. Only `search_replace` in the full profile can edit files directly. Pages start at 1. Pass the value from `[next start=N]` to continue. File responses have a shared budget of about 16 KiB per call. For a long line, pass the absolute byte position from `[next offset=N]` as `offset` without `start`. Listings of directories containing more than 10,000 entries return an error before sorting, regardless of page size. Search is case-sensitive, accepts `"regex":true` for Go regular expressions and filters basenames with `glob`. It skips nested `.git`, `node_modules` and `.venv` directories, binary data and files over 8 MiB. Tree and recursive search use common nested `.gitignore` rules (globs, `/`, `**`, directory rules and `!`). Use `all:true` to bypass these rules. Built-in directory exclusions stay active. This subset does not read global Git excludes.

**Command permissions.** `exec`, `exec_async`, `git` and `powershell` run programs with the server's permissions. Its working directory must be inside the project, but the program can access files outside it. For file-only use, add `enabled_tools = ["read", "list", "search", "batch"]` inside the TOML section above. Commands have no interactive stdin or implicit shell. Up to four run concurrently. The default timeout is 30 seconds, maximum 120. Output keeps the beginning and end when it exceeds `bytes` (default 8192, maximum 16384).

### Choosing tools in Codex

The full profile advertises the preferred commands at startup. For a stronger preference, add the following guidance to your project’s `AGENTS.md` or to `%USERPROFILE%\.codex\AGENTS.md` for all projects.

> On Windows, check FastOps first for local work. Prefer its file tools, `git` for Git, `exec` for other executables and `powershell` for pipelines or scripts. Use the regular terminal when interaction or unsupported features are required. Respect permissions and project rules.

Single-command calls use the limits above. Pass exact UTF-8 `stdin` (up to 1 MiB, no added newline) and per-process `env` overrides. Executable lookup uses the server PATH. Use `async=true` on `git` or `powershell` and poll with `job`. Git disables the pager and terminal prompts. Use trusted repositories only. Git hooks and external helpers may still require interaction.

By default PowerShell starts a fresh `pwsh.exe` (fallback `powershell.exe`) with no profile, UTF-8 console I/O and `$ErrorActionPreference = 'Stop'`. Combine related steps in one script to pay startup cost once. Check `$LASTEXITCODE` explicitly when a native program's exit code matters. For example, pass `{"script":"git status -sb; exit $LASTEXITCODE"}`. For this simple command, `git` with `{}` is faster.

### New in v1.4.0

| Tool | Example arguments | Behavior |
| --- | --- | --- |
| `list` | `{"glob":"*.go","kind":"file","sort":"size","desc":true,"limit":3}` | Sort by name, size or modified. Add `"fields":["size","modified"]` for bytes and UTC timestamps |
| `read_many` | `{"paths":["main.go","files.go"],"limit":15}` | Shared limit. A trailing `+16` means continue that file at line 16. The original `files` form keeps its markers |
| `read_symbol` | `{"path":"commands_windows.go","symbol":"workspace.git"}` | Go function, type or method, or indentation-based Python class/function. Up to 2 MiB input and 16 KiB per declaration |
| `git_summary` | `{"limit":3}` | Short status and recent commits across all refs, queried concurrently |
| `git_batch` | `{"commands":[["status","-sb"],["log","-1","--oneline"]]}` | Git argument arrays in order |
| `exec_batch` | `{"commands":[{"program":"go","args":["version"]},{"program":"git","args":["--version"]}],"parallel":true}` | Ordered results. Only use parallel mode for independent commands |
| `test_summary` | `{"program":"go","args":["test","-v","./..."]}` | Filter test output by common error and summary keywords. Nonzero exit remains an error. Use `exec` for full diagnostics |
| `search_replace` | `{"path":"notes.txt","find":"old","replace":"new"}` | Preview literal matches. To replace all, repeat with `"apply":true` and the returned `sha256` |

Only `full` can run arbitrary commands or write files. Command batches accept 1–8 entries, split the byte budget equally and have a 120-second total timeout. Sequential batches stop at the first failure. Parallel batches finish independently. Successful changes are never rolled back. `exec` and `exec_async` accept `"compact":true` to fold adjacent repeated log lines.

`search_replace` stages a new file beside the original, rechecks contents and renames it. Use on regular UTF-8 project files up to 8 MiB. Avoid concurrent editors, special permissions, hard links and alternate data streams. A replacement can change file metadata. Review the preview before applying.

For repeated trusted scripts, try `{"script":"Get-Date -Format o","persistent":true}` with `powershell`. Requires pwsh 7 on PATH. Requests run one at a time in fresh runspaces within one process per connection. Variables and functions are scoped to a call, the directory and environment are restored. Process-wide .NET state can persist. Use fresh mode for isolation, explicit `exit`, interactive-style console I/O, `env`, `stdin` or async jobs. In persistent mode an early exit or a nonzero last native exit code fails the request. The host restarts on error, timeout, directory change or `"reset":true`. FastOps never replays failed scripts.

`metrics` separates process queue time, creation, job attachment and runtime. Windows now returns the primary thread handle directly to FastOps, avoiding a system-wide thread scan. The server still attaches the suspended process to a job before resuming it. Search and Go declaration indexes reuse offsets by content digest. Search rechecks files and ignore rules on each walk. CI checks worker reuse and warns if warm latency reaches 80% of fresh startup time.

## Measurements

### v1.3.0 → v1.4.0

| Task | v1.3.0 (ms) | v1.4.0 (ms) |
| --- | ---: | ---: |
| List Go files | 1.322 | 1.262 |
| Read 9 lines | 1.313 | 1.165 |
| Read three files | 1.625 | 1.546 |
| Search | 4.300 | 4.015 |
| Outline | 1.268 | 1.195 |
| Git status | 127.828 | 80.477 |
| Git log | 126.130 | 76.758 |
| Git diff | 130.306 | 81.885 |
| Pipeline, persistent in v1.4 | 490.977 | 21.333 |
| **Nine tasks per round** | 896.239 | 271.341 |
| Go tests, separate run | 3247.084 | 3090.604 |

Windows 11 x64, Codex CLI 0.177.1, PowerShell 7.6.9 and Go 1.26.0. Both servers ran in one temporary Codex session against a disposable checkout of `20a696d`. After warm-up, 12 rounds alternated versions, shuffled tasks and checked equivalent results. The total is the median of per-round sums. Six separate rounds ran `go test -count=1 ./...` with build caching available. Model and connection time are excluded. [Raw measurements](bench/v1.4.json) and [Go tests](bench/v1.4-tests.json).

v1.4 used `paths` for the three reads and `persistent:true` for the pipeline. The first persistent PowerShell request took 519 ms. With fresh PowerShell the nine-task median was 688 ms. Replacing the pipeline for the three largest Go files with `list` took 1.46 ms and brought the round to 253 ms. Both alternatives were timed after the primary pair in each round.

Compact JSON arguments plus line-ending-normalized response text dropped from 952 to 934 tokens (1.9%). `read_many` dropped from 210 to 188. The local `o200k_base` estimate excludes tool names, schemas and model overhead. Actual billed usage varies.

To reproduce, run the [comparison script](bench/compare.py) from a checkout with Git history. Install Codex CLI, Go, Git, pwsh and Python with `tiktoken`. Pass the paths to both extracted binaries.

```powershell
python bench/compare.py C:\v1.3.0\fastops.exe C:\v1.4.0\fastops.exe --output dist/paired.json
python bench/compare.py C:\v1.3.0\fastops.exe C:\v1.4.0\fastops.exe --tests --rounds 6 --output dist/tests.json
```

### Earlier PowerShell measurements

| Operation | Fresh PowerShell | Connected FastOps via Codex | Median speedup |
| --- | ---: | ---: | ---: |
| List four Python filenames | 316.896 ms | 1.080 ms | 293× |
| Read the first two lines | 311.143 ms | 1.098 ms | 283× |
| Run `git --version` | 316.193 ms | 90.714 ms | 3.5× |

[Raw samples](comparison.json) from one Windows 11 x64 machine with an AMD Ryzen 7 3700X, PowerShell 7.6.9 and Codex CLI 0.177.1. Each row uses 11 paired runs after one warm-up pair, alternating the order and checking equivalent results. Each shell call started `pwsh -NoLogo -NoProfile -NonInteractive`. FastOps reused a live Codex app-server connection. These numbers include call overhead and exclude model time and initial MCP startup. They measure short tasks on x64. A persistent shell can also amortize startup.

For the same four files, the default PowerShell table used 451 characters. Both FastOps and `Get-ChildItem -Name` used 63, about **86% less text**. Character counts exclude the protocol envelope. Token savings depend on formatting, tokenizer and workload.

Search checks UTF-8 before returning matches. Traversal stops at 10,000 entries per directory, 100,000 total or excessive depth. Batch items use numbered sections. Failures are marked `error:`, with a partial summary or a tool error if all returned items failed.

When the working directory contains `.git`, `verify.py --codex --compare` also times `git status -sb` through the two MCP tools. A local Windows x64 run with PowerShell 7.6.9 gave medians of **99.5 ms** for `git` and **381.0 ms** for `powershell` (11 alternating pairs after warm-up, identical output). This measures the cost of starting a shell. Existing direct calls via `exec` also avoid that cost.

## Session controls

- `exec_async` accepts the same arguments as `exec` and returns `job=1`. Call `job` with `{"id":1,"wait_ms":1000}` to poll or `{"id":1,"cancel":true}` to stop it. A completed command returns `done` followed by output, or an MCP error on failure. Jobs belong to one connection. Results expire after ten minutes or earlier if the 32-job store fills. The four-command limit and 120-second maximum still apply.
- `metrics` takes `{}` and reports per-tool calls, errors, average milliseconds and output bytes. It stores no arguments. `async_run` measures command duration separately from submission. `outline_cache_hit` counts reused outline pages.
- `batch` and `read_many` process up to four items concurrently and return them in order. Set `bytes` on either tool or on `read` to budget 256–16384 bytes of content plus continuation markers. Resume a batch by resending the indicated item and all following items. For a partially returned file, request its remaining range separately.
- FastOps stores up to 128 read positions and 64 outline pages in memory. File identity, size and modification time validate read positions. Outline keys include a hash of the source bytes.

### Access profiles

Add `args = ["--profile", "readonly"]` under `[mcp_servers.fastops]` and restart the client. Choose `readonly` for file tools and metrics, `workspace` to also allow Git diff in trusted repositories, or `full` (the default) for all 22 tools. Profiles control which tools are registered. Programs launched in full mode inherit server permissions.

## GitHub Actions and releases

[Windows CI](https://github.com/8hrsk/fastops-mcp/actions/workflows/windows.yml) runs on branch pushes, pull requests, new tags and manual runs. Separate x64 and ARM64 Windows runners build the ZIPs and run the MCP smoke tests against the extracted programs. The `windows-release` artifact contains both archives and `SHA256SUMS.txt`.

To publish, push a new tag on a commit containing the workflow, for example `git tag v1.2.1` followed by `git push origin v1.2.1`. **Every new tag** triggers a release after both builds and checksum verification pass. The server reports the tag as its version. Branch builds and manual runs only produce artifacts.

Each architecture publishes a separate `benchmarks-*` artifact and a job summary for list, read and cached outline performance. Compare results on the same architecture. Hosted runner timings can vary.

## Build and verify on Windows

Install Go 1.26 or later and run these commands from the repository root in PowerShell. The build creates both ZIPs and `SHA256SUMS.txt` under `dist` and checks each executable's PE architecture.

```powershell
.\build.ps1
go vet ./...
$env:FASTOPS_EXE = (Resolve-Path .\dist\windows-x64\fastops.exe).Path
python verify.py
```

Use `windows-arm64` in the test path on Arm. The smoke test needs Python 3 and Git. It checks the MCP tools, Unicode paths, output limits, exit codes and process-tree cleanup. GitHub Actions runs the packaged executable on both native architectures.

With FastOps registered in Codex and `pwsh` on PATH, run `python verify.py --codex` to test the configured server. Add `--compare` to benchmark the current folder and write `comparison.local.json`. The comparison needs a UTF-8 `.py` file in the working directory. File counts and timings will vary.
