"""Smoke test fastops with raw MCP, or via a fresh ephemeral Codex app-server."""
import json, os, sys, pathlib, subprocess, tempfile, time, statistics, threading, queue, shutil
base=pathlib.Path(__file__).resolve().parent
client='--codex' in sys.argv
project=pathlib.Path.cwd()
def verify(root,profile=None):
    args=[shutil.which("codex"),"app-server","--stdio"] if client else [os.environ.get('FASTOPS_EXE',str(base/'fastops.exe'))]
    if profile:args.extend(["--profile",profile])
    p=subprocess.Popen(args,stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,cwd=root,creationflags=subprocess.CREATE_NO_WINDOW)
    q=queue.Queue()
    def consume():
        for line in p.stdout:q.put(json.loads(line))
        q.put(None)
    threading.Thread(target=consume,daemon=True).start()
    serial=0
    def rpc(method,params=None,note=False):
        nonlocal serial
        serial+=1
        data=dict(jsonrpc='2.0',method=method)
        if params is not None:data['params']=params
        if not note:data['id']=serial
        p.stdin.write(json.dumps(data,ensure_ascii=False).encode()+b'\n');p.stdin.flush()
        if note:return
        while True:
            msg=q.get(timeout=40)
            if msg is None:raise RuntimeError(('EOF',p.poll()))
            if msg.get('id')!=serial or 'method' in msg:continue
            if 'error' in msg:raise RuntimeError(str(msg['error'])[:500])
            return msg['result']
    try:
        info=dict(name="fastops_check",version="1.0")
        if client:
            rpc('initialize',dict(clientInfo=info,capabilities=dict(experimentalApi=True)))
            rpc('initialized',note=True)
            tid=rpc('thread/start',dict(cwd=str(root),ephemeral=True))['thread']['id']
            status=rpc('mcpServerStatus/list',dict(threadId=tid,serverName="fastops",detail="toolsAndAuthOnly"))
            tools=next(s['tools'] for s in status['data'] if s['name']=='fastops')
            names=sorted(tools)
        else:
            init=rpc('initialize',dict(protocolVersion='2025-11-25',clientInfo=info,capabilities={}))
            if expected:=os.environ.get('FASTOPS_EXPECT_VERSION'):
                assert init['serverInfo']['version']==expected,init['serverInfo']
            rpc('notifications/initialized',{},True)
            names=sorted(t['name'] for t in rpc('tools/list',{})['tools'])
        print('tools',names,flush=True)
        expected=set('batch list read search tree stat read_many outline search_context metrics read_symbol'.split())
        if profile!='readonly':expected.add('git_diff')
        if not profile:expected.update('exec exec_async job git powershell git_batch git_summary exec_batch test_summary search_replace'.split())
        if not client:
            hint=init['instructions']
            assert ('powershell' in hint)==(profile is None),hint
            assert 'normal shell' not in hint
        assert set(names)==expected,names
        if profile:return
        def call(name,fail=False,**kw):
            if client:r=rpc('mcpServer/tool/call',dict(threadId=tid,server='fastops',tool=name,arguments=kw))
            else:r=rpc('tools/call',dict(name=name,arguments=kw))
            s=r['content'][0]['text']
            if bool(r.get('isError'))!=fail:raise AssertionError((name,s[:200]))
            return s
        assert 'git version' in call('git',args=['--version'])
        pipeline='$items = 1..5\n$items | Where-Object { $_ % 2 } | ForEach-Object { "тест $_" }'
        assert call('powershell',script=pipeline).splitlines()==['тест 1','тест 3','тест 5']
        if shutil.which('pwsh'):
            assert call('powershell',script=pipeline,persistent=True).splitlines()==['тест 1','тест 3','тест 5']
            assert call('powershell',script='1+2',persistent=True).strip()=='3'
            assert 'process_attach' in call('metrics')
            if not client:
                # Check reuse deterministically. Treat wall-clock variance as a CI warning.
                def launches():
                    return next(int(line.split()[1]) for line in call('metrics').splitlines() if line.startswith('process_create '))
                before=launches()
                times={True:[],False:[]}
                for i in range(3):
                    for warm in ([True,False] if i%2 else [False,True]):
                        t=time.perf_counter_ns()
                        assert call('powershell',script='1+2',persistent=warm).strip()=='3'
                        times[warm].append((time.perf_counter_ns()-t)/1e6)
                assert launches()-before==3,'unexpected pwsh process restart'
                warm_ms,cold_ms=[statistics.median(times[x]) for x in (True,False)]
                print(f'PowerShell median ms: persistent {warm_ms:.2f}, fresh {cold_ms:.2f}',flush=True)
                if warm_ms>=cold_ms*0.8:
                    print('::warning::Persistent PowerShell median reached 80% of fresh startup time')
                assert 'failed' in call('powershell',script='exit 7',persistent=True,fail=True)
                assert 'failed' in call('powershell',script='git rev-parse --verify missing-ref-here',persistent=True,fail=True)
        assert call('exec_batch',commands=[dict(program='git',args=['--version'])]*2,parallel=True).count('git version')==2
        assert call('git_batch',commands=[['--version'],['--version']]).count('git version')==2
        assert 'FAIL sample' in call('test_summary',program=sys.executable,args=['-I','-c',"print('FAIL sample');raise SystemExit(1)"],fail=True)
        if client:
            print('root listing',call('list',limit=3)[:160],flush=True)
            sample=next(x for x in root.glob('*.py') if x.is_file())
            expect=sample.read_text(encoding="utf-8").splitlines()[0]
            assert call('read',path=sample.name,limit=1).splitlines()[0]==expect
            assert 'git version' in call('exec',program='git',args=['--version'])
            assert sample.name in call('search',path=sample.name,query=expect or '.',regex=not expect,limit=1)
            assert '#2' in call('batch',items=[dict(op='list',limit=1),dict(op='read',path=sample.name,limit=1)])
        else:
            fn="тест 1.txt"
            (root/fn).write_text('один\nдва\nтри\nдва',encoding='utf-8')
            (root/'x.bin').write_bytes(b'\x00abc')
            assert call('list',glob='*.txt')==fn
            assert call('read',path=fn,start=2,limit=1)=='два\n[next start=3]'
            assert call('read',path=str(root/fn),start=4)=='два'
            assert 'outside' in call('read',path='../outside.txt',fail=True)
            assert 'binary' in call('read',path='x.bin',fail=True)
            assert call('search',query='^дв',regex=True,start=2,glob='*.txt')==fn+':4:два'
            assert call('batch',items=[dict(op='list',glob='*.txt'),dict(op='read',path=fn,start=4)])=='#1\n'+fn+'\n#2\nдва\n'
            assert 'all 1' in call('batch',fail=True,items=[dict(op='read',path='missing')])
            assert 'partial:' in call('batch',items=[dict(op='list'),dict(op='read',path='missing')])
            (root/'mixed.bin').write_bytes(b'early match\n\x00')
            assert 'early match' not in call('search',path='mixed.bin',query='early match')
            (root/'long.txt').write_bytes(('前'*6000+'\r\nend').encode())
            part,cursor=call('read',path='long.txt').rsplit('\n[next offset=',1)
            assert part+call('read',path='long.txt',offset=int(cursor[:-1]))=='前'*6000+'\nend'
            small=call('read_many',files=[dict(path='long.txt'),dict(path=fn)],bytes=256)
            assert '[next offset=255]' in small and '[resume at item 2]' in small
            assert '256' in call('read',fail=True,path=fn,bytes=100)
            (root/'demo.py').write_text('class Demo:\n    def run(self):\n        pass\n',encoding='utf-8')
            (root/'.gitignore').write_text('*.bin\n',encoding='utf-8')
            assert 'mixed.bin' not in call('tree') and 'mixed.bin' in call('tree',all=True)
            assert 'def run' in call('outline',path='demo.py')
            assert 'pass' in call('read_symbol',path='demo.py',symbol='Demo.run')
            assert 'pass' in call('search_context',query='def run',glob='*.py')
            assert 'sha256=' in call('stat',path='demo.py',sha256=True)
            assert '#2' in call('read_many',files=[dict(path=fn,limit=1),dict(path='demo.py',start=2)])
            assert call('read_many',paths=[fn,'demo.py'],limit=1).startswith('#1\nодин\n+2\n#2')
            assert call('list',sort='size',desc=True,kind='file',limit=1).splitlines()[0]=='long.txt'
            (root/'f.go').write_text('package f\nfunc Hello() string {return "ok"}\n',encoding='utf-8')
            assert 'return "ok"' in call('read_symbol',path='f.go',symbol='Hello')
            params=dict(path=fn,find='два',replace='two')
            preview=call('search_replace',**params)
            assert 'matches=2' in preview and 'two' not in (root/fn).read_text('utf-8')
            digest=preview.split()[0].split('=')[1]
            assert 'replaced 2' in call('search_replace',**params,sha256=digest,apply=True)
            assert 'stale' in call('search_replace',**params,sha256=digest,apply=True,fail=True)
            assert (root/fn).read_text('utf-8').count('two')==2
            subprocess.run(['git','init','-q'],cwd=root,check=True)
            assert '##' in call('git_summary')
            call('git',args=['add','--','demo.py'])
            literal='тест | $PATH & "quoted"'
            assert call('git',args=['-c','fastops.test='+literal,'config','--get','fastops.test']).strip()==literal
            expected_hash=subprocess.check_output(['git','hash-object','--stdin'],input=fn.encode(),cwd=root).decode().strip()
            assert call('git',args=['hash-object','--stdin'],stdin=fn).strip()==expected_hash
            assert '+class Demo:' in call('git_diff',staged=True,path='demo.py')
            assert 'A  demo.py' in call('git')
            assert call('git',args=['ls-files','--','demo.py']).strip()=='demo.py'
            assert 'exit status' in call('git',args=['rev-parse','--verify','refs/heads/missing'],fail=True)
            assert 'outside' in call('git',cwd='..',fail=True)
            assert 'outside' in call('powershell',cwd='..',script='1',fail=True)
            assert 'exit status 7' in call('powershell',script='exit 7',fail=True)
            assert 'missing-file' in call('powershell',script="Get-Item -LiteralPath 'missing-file'\n'ignored'",fail=True)
            assert call('powershell',script='[Console]::In.ReadToEnd()',stdin=fn).strip()==fn
            def start(script):
                reply=call('exec_async',program=sys.executable,args=['-I','-c',script])
                return int(reply.removeprefix('job='))
            task=start("print('completed')")
            assert call('job',id=task,wait_ms=15000).splitlines()==['done','completed']
            task=start("import time;time.sleep(30)")
            assert call('job',id=task)=='running'
            assert 'canceled' in call('job',id=task,cancel=True,wait_ms=10000,fail=True)
            assert 'unknown' in call('job',id=99999,fail=True)
            counters=call('metrics')
            assert 'async_run 2 1' in counters and 'avg_ms bytes' in counters and 'demo.py' not in counters
            call('git',args=['-c','user.name=FastOps Test','-c','user.email=test@example.invalid','commit','--no-gpg-sign','-qm','sample commit'])
            assert 'sample commit' in call('git_summary',limit=1)
            assert 'repeated 3' in call('exec',program=sys.executable,args=['-I','-c',"print('line\\n'*4,end='')"],compact=True)
            for name,kwargs,expected_text in [
                ('git',dict(args=['ls-files']),'demo.py'),
                ('powershell',dict(script='$env:FASTOPS_TEST_VAR',env={'FASTOPS_TEST_VAR':fn}),fn)]:
                kwargs['async']=True
                task=int(call(name,**kwargs).removeprefix('job='))
                assert call('job',id=task,wait_ms=15000).splitlines()==['done',expected_text]
            def py(script,*args,**kw):return call('exec',program=sys.executable,args=['-I','-X','utf8','-c',script,*args],**kw)
            arg='пробелы & | $ "тест"'
            assert py('import sys;print(sys.argv[1])',arg).strip()==arg
            assert py('import sys;print(sys.stdin.buffer.read().hex())',stdin=arg).strip()==arg.encode().hex()
            check_env='import os;print(os.getenv("FASTOPS_TEST_VAR","absent"))'
            assert py(check_env,env={'FastOps_Test_Var':arg}).strip()==arg
            assert py(check_env).strip()=='absent'
            for env in [{'a':'1','A':'2'},{'':'x'},{'x=y':'value'},{'x':'\0'}]:
                assert 'environment' in py('pass',env=env,fail=True)
            assert 'exit status 7' in py('import sys;sys.exit(7)',fail=True)
            res=py("print('BEGIN'+'x'*50000+'END')",bytes=128)
            assert res.startswith('BEGIN') and 'omitted' in res and res.strip().endswith('END')
            assert 'deadline' in py("import subprocess,sys,time; subprocess.Popen([sys.executable,'-c',\"import time,pathlib;time.sleep(1.7);pathlib.Path('leak').touch()\"]);time.sleep(10)",timeout=1,fail=True)
            time.sleep(1.2)
            assert not (root/'leak').exists()
        if client and '--compare' in sys.argv:
            target=sample.name.replace("'","''")
            def shell(cmd):
                return subprocess.check_output([shutil.which("pwsh"),"-NoLogo","-NoProfile","-NonInteractive","-Command",cmd],cwd=root,timeout=20).decode("utf-8-sig").splitlines()
            print("PowerShell",shell('$PSVersionTable.PSVersion.ToString()')[0])
            report={}
            for name,kw,cmd in [
                ('list',dict(glob='*.py'),"Get-ChildItem -File -Filter '*.py' -Name"),
                ('read',dict(path=sample.name,limit=2),f"Get-Content -LiteralPath '{target}' -TotalCount 2"),
                ('exec',dict(program='git',args=['--version']),"git --version")]:
                vals={'pwsh':[],'codex_mcp':[]}
                for i in range(12):
                    outputs={}
                    for kind in (['pwsh','codex_mcp'] if i%2 else ['codex_mcp','pwsh']):
                        t=time.perf_counter_ns()
                        v=shell(cmd) if kind=='pwsh' else call(name,**kw).splitlines()
                        elapsed=(time.perf_counter_ns()-t)/1e6
                        if i: vals[kind].append(round(elapsed,3))
                        if name=='list':v.sort()
                        if name=='read' and v and v[-1].startswith('[next start='):v.pop()
                        outputs[kind]=v
                    assert outputs['pwsh']==outputs['codex_mcp'],name
                report[name]=vals
                print(name,{k:statistics.median(v) for k,v in vals.items()},flush=True)
            if (root/'.git').exists():
                vals={'git':[],'powershell':[]}
                for i in range(12):
                    outputs={}
                    for kind in (['git','powershell'] if i%2 else ['powershell','git']):
                        kw={} if kind=='git' else dict(script='git --no-pager status -sb')
                        t=time.perf_counter_ns()
                        outputs[kind]=call(kind,**kw).splitlines()
                        if i:vals[kind].append(round((time.perf_counter_ns()-t)/1e6,3))
                    assert outputs['git']==outputs['powershell'],'git status changed during comparison'
                report['git_status']=vals
                print('git status -sb via Codex MCP',{k:statistics.median(v) for k,v in vals.items()},flush=True)
            table=shell("Get-ChildItem -File -Filter '*.py' | Out-String -Width 180")
            report['list_chars']={'pwsh_table':len('\n'.join(table)),'fastops':len(call('list',glob='*.py')),'pwsh_names':len('\n'.join(shell("Get-ChildItem -File -Filter '*.py' -Name")))}
            print(report['list_chars'])
            (base/'comparison.local.json').write_text(json.dumps(report,indent=2),encoding='utf-8')
            return
        for name,kw in [('list',dict(limit=3)),('read',dict(path=sample.name if client else fn,limit=2)),('exec',dict(program='git',args=['--version']))]:
            times=[]
            for _ in range(11):
                t=time.perf_counter_ns()
                call(name,**kw)
                times.append((time.perf_counter_ns()-t)/1e6)
            print(name,round(statistics.median(times),3),'ms',flush=True)
        print('PASS', 'codex' if client else 'stdio',flush=True)
    finally:
        p.stdin.close()
        try:p.wait(4)
        except subprocess.TimeoutExpired:p.kill();p.wait()
if client:verify(project)
else:
    with tempfile.TemporaryDirectory(prefix='fastops проверка ') as d:
        for mode in ('readonly','workspace',None):verify(pathlib.Path(d),mode)
