package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A fresh runspace discards functions, aliases and variables. The process is
// still shared, so this is opt-in and only for trusted, noninteractive scripts.
const hostLoop = shellPrelude + `
$baseEnv = [Environment]::GetEnvironmentVariables()
$dir = [Environment]::CurrentDirectory
[Console]::WriteLine("ready")
while ($null -ne ($line = [Console]::ReadLine())) {
 $id,$data = $line.Split(' ',2)
 $script = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($data))
 $ps = [PowerShell]::Create()
 $result = 'OK'
 try {
  $null = $ps.AddCommand('Set-Location').AddParameter('LiteralPath',$dir).AddStatement()
  $null = $ps.AddScript('$ErrorActionPreference="Stop"; $ProgressPreference="SilentlyContinue"; $OutputEncoding=[Console]::OutputEncoding; $global:LASTEXITCODE=0
& {
' + $script + '
}
if (!$? -or $LASTEXITCODE -ne 0) { throw "Command failed (exit $LASTEXITCODE)" }
$global:FastOpsCompleted=$true')
  $ps.Commands.Commands[$ps.Commands.Commands.Count-1].MergeMyResults([System.Management.Automation.Runspaces.PipelineResultTypes]::All,[System.Management.Automation.Runspaces.PipelineResultTypes]::Output)
  $null = $ps.AddCommand('Out-String').AddParameter('Stream').AddParameter('Width',4096).AddCommand('ForEach-Object').AddParameter('Process',[scriptblock]::Create('[Console]::WriteLine($_)'))
  $null = $ps.Invoke()
  if ($ps.HadErrors -or !$ps.Runspace.SessionStateProxy.GetVariable('FastOpsCompleted')) {
   $result='ERROR'
   if ($ps.Streams.Error.Count) { [Console]::WriteLine($ps.Streams.Error[0].Exception.Message) }
   else { [Console]::WriteLine('Script exited early. For explicit exit use fresh mode.') }
  }
 } catch {
  [Console]::WriteLine($_.Exception.Message)
  $result='ERROR'
 } finally {
  $ps.Dispose()
  [Environment]::CurrentDirectory=$dir
  $current=[Environment]::GetEnvironmentVariables()
  foreach($key in $current.Keys) {
   if (!$baseEnv.Contains($key)) { [Environment]::SetEnvironmentVariable($key,$null) }
  }
  foreach($key in $baseEnv.Keys) {
   if ($baseEnv[$key] -cne $current[$key]) { [Environment]::SetEnvironmentVariable($key,$baseEnv[$key]) }
  }
 }
 [Console]::WriteLine()
 [Console]::WriteLine($id+' '+$result)
}
`

type shellHost struct {
	initial jobPIDs
	gate    chan struct{}
	c       *child
	cwd     string
	reader  *bufio.Reader
}

func (h *shellHost) reset() {
	if h.c != nil {
		h.c.close()
		h.c = nil
		h.reader = nil
	}
}

func (h *shellHost) shutdown() {
	h.gate <- struct{}{}
	defer func() { <-h.gate }()
	h.reset()
}

// Do not let a script leave a live subprocess in the next request.
type jobPIDs struct {
	Assigned, Count uint32
	IDs             [8]uintptr
}

func (c *child) members() jobPIDs {
	var p jobPIDs
	if windows.QueryInformationJobObject(c.job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&p)), uint32(unsafe.Sizeof(p)), nil) != nil || p.Count != p.Assigned {
		return jobPIDs{}
	}
	return p
}

func (w *workspace) warmShell(ctx context.Context, in PowerShellCommand, prog string) (string, error) {
	if err := in.validate(); err != nil {
		return "", err
	}
	if in.Async || len(in.Env) > 0 || in.Stdin != "" || len(in.Script) > 1<<20 {
		return "", fmt.Errorf("persistent scripts require synchronous execution, no env/stdin and at most 1 MiB")
	}
	if in.Timeout == 0 {
		in.Timeout = 30
	}
	if in.Bytes == 0 {
		in.Bytes = 8192
	}
	dir, err := w.directory(in.Cwd)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(in.Timeout)*time.Second)
	defer cancel()
	h := &w.shell
	select {
	case h.gate <- struct{}{}:
		defer func() { <-h.gate }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if h.c != nil && (h.cwd != dir || in.Reset || h.initial != h.c.members()) {
		h.reset()
	}
	if h.c == nil {
		h.c, err = w.launch(dir, prog, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", hostLoop}, nil)
		if err != nil {
			return "", err
		}
		h.reader = bufio.NewReader(h.c.out)
		h.cwd = dir
		stop := h.c.watch(ctx)
		line, e := h.reader.ReadSlice('\n')
		stop()
		h.initial = h.c.members()
		if e != nil || strings.TrimSpace(string(line)) != "ready" || h.initial.Count == 0 {
			h.reset()
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", fmt.Errorf("could not initialize PowerShell worker")
		}
	}
	stop := h.c.watch(ctx)
	out, err := h.exchange(in)
	stop()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil || h.initial != h.c.members() {
		h.reset()
	}
	return out, err
}

func (h *shellHost) exchange(in PowerShellCommand) (string, error) {
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	if _, err := io.WriteString(h.c.in, id+" "+base64.StdEncoding.EncodeToString([]byte(in.Script))+"\n"); err != nil {
		return "", err
	}
	out := &capture{limit: in.Bytes}
	var pending []byte
	for {
		line, err := h.reader.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			return out.String(), fmt.Errorf("PowerShell worker stopped: %w", err)
		}
		if len(line) < 64 && strings.HasPrefix(string(line), id+" ") {
			out.Write([]byte(strings.TrimSuffix(strings.TrimSuffix(string(pending), "\n"), "\r")))
			result := strings.TrimSpace(string(line[len(id):]))
			if result != "OK" {
				return out.String(), fmt.Errorf("PowerShell script failed")
			}
			if out.total == 0 {
				return "ok", nil
			}
			return out.String(), nil
		}
		out.Write(pending)
		pending = append(pending[:0], line...)
	}
}
