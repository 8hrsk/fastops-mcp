"""Paired Codex benchmarks on a disposable v1.3.0 checkout (Windows).
python bench/compare.py OLD.exe NEW.exe [--tests] [--rounds N] [--output FILE]
Requires Codex on PATH, Git, Go, pwsh and pip install tiktoken.
"""
import argparse
import hashlib
import json
import pathlib
import queue
import random
import shutil
import statistics
import subprocess
import tempfile
import threading
import time

import tiktoken

ROOT = pathlib.Path(__file__).resolve().parents[1]
BASE = '20a696db095d1b59f8460553b8a5140a7109d06a'
ENC = tiktoken.get_encoding('o200k_base')
SERVERS = ['fastops13', 'fastops14']


def tokens(text):
    return len(ENC.encode_ordinary(text))


def compact(data):
    return json.dumps(data, ensure_ascii=False, separators=(',', ':'))


class Client:
    def __init__(self, path, binaries):
        args = [shutil.which('codex'), 'app-server', '--stdio']
        for name, binary in zip(SERVERS, binaries):
            args.extend(['-c', f'mcp_servers.{name}.command={json.dumps(binary.as_posix())}'])
        self.p = subprocess.Popen(args, cwd=path, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=subprocess.DEVNULL, creationflags=subprocess.CREATE_NO_WINDOW)
        self.serial = 0
        self.q = queue.Queue()
        threading.Thread(target=self.consume, daemon=True).start()

    def consume(self):
        for line in self.p.stdout:
            self.q.put(json.loads(line))
        self.q.put(None)

    def rpc(self, method, params, note=False):
        self.serial += 1
        msg = dict(jsonrpc='2.0', method=method, params=params)
        if not note:
            msg['id'] = self.serial
        self.p.stdin.write(compact(msg).encode() + b'\n')
        self.p.stdin.flush()
        if note:
            return
        while True:
            response = self.q.get(timeout=130)
            if response is None:
                raise RuntimeError('Codex disconnected')
            if response.get('id') == self.serial and 'method' not in response:
                if 'error' in response:
                    raise RuntimeError(response['error'])
                return response['result']

    def connect(self, path):
        self.rpc('initialize', dict(clientInfo=dict(name='fastops_compare', version='1.4'),
                                    capabilities=dict(experimentalApi=True)))
        self.rpc('initialized', {}, True)
        self.tid = self.rpc('thread/start', dict(cwd=str(path), ephemeral=True))['thread']['id']
        for i, server in enumerate(SERVERS):
            result = self.rpc('mcpServerStatus/list', dict(threadId=self.tid, serverName=server,
                                                           detail='toolsAndAuthOnly'))
            tools = next(s['tools'] for s in result['data'] if s['name'] == server)
            version = self.call(i, 'metrics', {}).splitlines()[0]
            print(server, version, len(tools), flush=True)
            assert version == f'fastops v1.{3+i}.0 full' and len(tools) == [16, 22][i]

    def call(self, index, tool, args):
        result = self.rpc('mcpServer/tool/call', dict(threadId=self.tid, server=SERVERS[index],
                                                      tool=tool, arguments=args))
        text = result['content'][0]['text']
        if result.get('isError'):
            raise RuntimeError((tool, text[:400]))
        return text.replace('\r\n', '\n').rstrip('\n')

    def close(self):
        self.p.stdin.close()
        try:
            self.p.wait(5)
        except subprocess.TimeoutExpired:
            self.p.kill()
            self.p.wait()


def tasks(tests):
    if tests:
        return {'tests': [('exec', dict(program='go', args=['test', '-count=1', './...']))] * 2}
    files = ['main.go', 'commands_windows.go', 'exec_windows.go']
    pipe = ('Get-ChildItem -File -Filter *.go | Sort-Object Length -Descending | '
            'Select-Object -First 3 -ExpandProperty Name')
    common = {
        'list': ('list', dict(glob='*.go')),
        'read': ('read', dict(path='main.go', start=86, limit=9)),
        'many': ('read_many', dict(files=[dict(path=f, limit=15) for f in files])),
        'search': ('search', dict(query='w.run(', glob='*.go')),
        'outline': ('outline', dict(path='runtime_windows.go')),
        'status': ('git', {}),
        'log': ('git', dict(args=['log', '-5', '--oneline'])),
        'diff': ('git', dict(args=['diff', '--stat', 'HEAD~1', 'HEAD'])),
        'pipeline': ('powershell', dict(script=pipe)),
    }
    result = {k: [v, v] for k, v in common.items()}
    result['many'][1] = 'read_many', dict(paths=files, limit=15)
    result['pipeline'][1] = 'powershell', dict(script=pipe, persistent=True)
    return result


def normalized(key, text):
    if key == 'many':
        return text.replace('[next start=16]', '+16')
    if key == 'tests':
        assert text.startswith('ok') and 'github.com/8hrsk/fastops-mcp' in text
        return text.split()[:2]
    return text


def run(client, args, data):
    cases = tasks(args.tests)
    rng = random.Random(14)
    for i in range(args.rounds + 1):
        keys = list(cases)
        rng.shuffle(keys)
        for key in keys:
            spec = cases[key]
            row = data['tasks'].setdefault(key, dict(requests=spec, ms=[[], []], output=[[], []],
                                                     warmup=[0, 0], args=[tokens(compact(a)) for _, a in spec]))
            answers = [None, None]
            for j in ([1, 0] if (i + list(cases).index(key)) % 2 else [0, 1]):
                t = time.perf_counter_ns()
                answers[j] = client.call(j, *spec[j])
                elapsed = round((time.perf_counter_ns() - t) / 1e6, 4)
                if i:
                    row['ms'][j].append(elapsed)
                    row['output'][j].append(tokens(answers[j]))
                else:
                    row['warmup'][j] = elapsed
            assert answers[0] and normalized(key, answers[0]) == normalized(key, answers[1]), (key, answers)
            if key == 'pipeline':
                for name, tool, kwargs in [
                    ('native', 'list', dict(glob='*.go', kind='file', sort='size', desc=True, limit=3)),
                    ('fresh', 'powershell', spec[0][1]),
                ]:
                    t = time.perf_counter_ns()
                    value = client.call(1, tool, kwargs)
                    elapsed = round((time.perf_counter_ns() - t) / 1e6, 4)
                    assert value.splitlines()[:3] == answers[0].splitlines(), (value, answers[0])
                    alt = data.setdefault(name, dict(ms=[], args=tokens(compact(kwargs)), output=tokens(value)))
                    if i:
                        alt['ms'].append(elapsed)
        if i:
            data['complete'] = i
            args.output.write_text(json.dumps(data, indent=2), encoding='utf-8')
    for key, row in data['tasks'].items():
        print(key, [round(statistics.median(v), 3) for v in row['ms']],
              [a + statistics.median(v) for a, v in zip(row['args'], row['output'])])
    for j in range(2):
        durations = [sum(r['ms'][j][i] for r in data['tasks'].values()) for i in range(args.rounds)]
        print(SERVERS[j], statistics.median(durations), 'ms',
              sum(r['args'][j] + statistics.median(r['output'][j]) for r in data['tasks'].values()), 'tokens')
    print('PASS')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('old', type=pathlib.Path)
    parser.add_argument('new', type=pathlib.Path)
    parser.add_argument('--tests', action='store_true')
    parser.add_argument('--rounds', type=int, default=12)
    parser.add_argument('--output', type=pathlib.Path, default=ROOT / 'dist' / 'timings.json')
    args = parser.parse_args()
    args.output.parent.mkdir(exist_ok=True, parents=True)
    binaries = [p.resolve(strict=True) for p in (args.old, args.new)]
    report = dict(base=BASE, tokenizer=ENC.name, tiktoken=tiktoken.__version__,
                  sha256=[hashlib.sha256(p.read_bytes()).hexdigest() for p in binaries], tasks={})
    with tempfile.TemporaryDirectory(prefix='fastops-paired-') as name:
        path = pathlib.Path(name)/'repo'
        subprocess.run(['git', 'clone', '-q', '--no-hardlinks', '--no-checkout', str(ROOT), str(path)], check=True)
        subprocess.run(['git', '-C', str(path), 'checkout', '-q', '--detach', BASE], check=True)
        client = Client(path, binaries)
        try:
            client.connect(path)
            run(client, args, report)
        finally:
            client.close()


if __name__ == '__main__':
    main()
