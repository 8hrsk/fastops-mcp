//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxBytes = 16384

// Release builds set this to the Git tag via -ldflags.
var version = "dev"

type workspace struct {
	edits     sync.Mutex
	index     codeIndex
	shell     shellHost
	profile   string
	stats     counters
	jobs      taskStore
	fileSlots chan struct{}
	outlines  outlineCache
	positions positions
	root      *os.Root
	slots     chan struct{}
}

func (w *workspace) local(p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	if filepath.IsAbs(p) {
		rel, err := filepath.Rel(w.root.Name(), p)
		if err != nil {
			return "", err
		}
		p = rel
	}
	if !filepath.IsLocal(p) {
		return "", fmt.Errorf("path outside workspace %s", w.root.Name())
	}
	return filepath.ToSlash(filepath.Clean(p)), nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func register[T any](w *workspace, s *mcp.Server, name, desc string, readOnly bool, fn func(context.Context, T) (string, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}},
		func(ctx context.Context, _ *mcp.CallToolRequest, in T) (*mcp.CallToolResult, any, error) {
			started := time.Now()
			out, err := fn(ctx, in)
			if err != nil {
				out = strings.TrimRight(out, "\r\n")
				if out != "" {
					out += "\n"
				}
				out += "error: " + err.Error()
			}
			if len(out) > maxBytes+512 {
				out = clip(out, maxBytes) + "\n[truncated]"
			}
			if out == "" {
				out = "(empty)"
			}
			w.stats.record(name, started, len(out), err)
			return &mcp.CallToolResult{IsError: err != nil, Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil, nil
		})
}

func (w *workspace) instructions() string {
	hint := "Prefer FastOps for local files and searches. Use batch or read_many for related reads."
	switch w.profile {
	case "workspace":
		hint += " Use git_diff for changes in trusted repositories."
	case "full":
		hint += " Prefer git or git_summary, exec for CLI, test_summary for tests, powershell for pipelines. Group independent commands with exec_batch. Use job for background work. Reserve the terminal for interactive or unsupported tasks."
	}
	return hint + " Respect permissions. Root: " + w.root.Name()
}

func serve(w *workspace) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "fastops", Version: version}, &mcp.ServerOptions{
		Instructions: w.instructions()})
	register(w, s, "read", "UTF-8 lines, bytes 256..16384, 1-based start, limit 120 by default. Continue using next start, or absolute byte offset for long lines. Never combine both.", true, w.read)
	register(w, s, "list", "Names, / for directories. Optional glob, kind file/dir, sort name/size/modified, desc, fields [size,modified]. Start 1, limit 100. Max 10000 entries.", true, w.list)
	register(w, s, "search", "Recursive literal UTF-8 search. Optional Go regex and filename glob. Skips .git, node_modules, .venv, binary and files over 8 MiB. Respects .gitignore unless all=true. Optional context 0..8. Start is match number, default limit 40.", true, w.search)
	register(w, s, "batch", "Up to 12 ordered read/list/search requests. Each item takes op and the corresponding file tool parameters. Shared bytes 256..16384. Partial failures are marked, all failed is a tool error.", true, w.batch)
	register(w, s, "tree", "Sorted project tree. Depth 1..32 (default 3). Set all to ignore .gitignore rules.", true, w.tree)
	register(w, s, "stat", "File type, byte size and UTC modification time. Optional sha256.", true, w.stat)
	register(w, s, "read_many", "Read up to 12 paths with shared limit (+N means next start=N), or files with individual ranges. Shared bytes 256..16384.", true, w.many)
	register(w, s, "read_symbol", "Go declaration or indentation-based Python class/function with body. Use Name or Type.Method.", true, w.symbol)
	register(w, s, "outline", "Line-numbered declarations. Go parser, heuristic Python, JS/TS and Rust.", true, w.outline)
	register(w, s, "search_context", "Search with nearby numbered lines (default 2, max 8).", true, w.searchContext)
	register(w, s, "metrics", "Per-tool calls, errors, mean duration and output bytes for this session.", true, w.metrics)
	if w.profile == "readonly" {
		return s
	}
	register(w, s, "git_diff", "Git changes under a literal path. Optional staged, summary, context 0..20 and bytes. Use in trusted repositories.", true, w.diff)
	if w.profile == "workspace" {
		return s
	}
	register(w, s, "git_summary", "Git status and recent commits across all refs (limit 1..20, default 3). Trusted repositories only.", false, w.gitSummary)
	register(w, s, "git_batch", "1..8 Git argument arrays in order. Stops on error. Use trusted repositories.", false, w.gitBatch)
	register(w, s, "exec_batch", "1..8 direct commands, stop on error. For independent tasks only, parallel=true runs all. Shared output budget and 120 s total.", false, w.execBatch)
	register(w, s, "test_summary", "Run a test executable. Keep failure lines, test summaries and selected context. Nonzero status remains an error.", false, w.testSummary)
	register(w, s, "search_replace", "Preview literal replacements in one UTF-8 file. To write, repeat with apply=true and the preview sha256.", false, w.replace)
	register(w, s, "git", "Run Git directly in a trusted repo. Literal args for status (default -sb), log, branch, diff, fetch, pull, add, commit, push, etc. No pager or terminal prompts. async=true returns a job ID.", false, w.git)
	register(w, s, "powershell", "Pipelines and scripts. Fresh by default. async=true returns job ID. For repeated trusted synchronous scripts only, persistent=true reuses pwsh with fresh runspaces, no stdin/env. reset=true restarts the shared process.", false, w.powershell)
	register(w, s, "exec_async", "Start a background CLI, build or test and return job ID. Same options and limits as exec.", false, w.startTask)
	register(w, s, "job", "Poll a job by id. Optional wait_ms (0..30000) or cancel. Results expire after ten minutes or capacity eviction.", false, w.job)
	register(w, s, "exec", "Run a Windows .exe directly with literal args (go, python, rg, builds, tests). Optional stdin and env. Combined output, nonzero exit is an error. Commands inherit server permissions beyond the workspace.", false, w.run)
	return s
}

func main() {
	profile := flag.String("profile", "full", "readonly, workspace or full")
	flag.Parse()
	switch *profile {
	case "readonly", "workspace", "full":
	default:
		log.Fatal("unknown profile")
	}
	dir, err := os.Getwd()
	if err != nil {
		log.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		log.Fatal(err)
	}
	defer root.Close()
	w := newWorkspace(root, *profile)
	defer w.jobs.shutdown()
	defer w.shell.shutdown()
	if err := serve(w).Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
func newWorkspace(root *os.Root, profile string) *workspace {
	return &workspace{root: root, profile: profile, slots: make(chan struct{}, 4), fileSlots: make(chan struct{}, 4), shell: shellHost{gate: make(chan struct{}, 1)}}
}
