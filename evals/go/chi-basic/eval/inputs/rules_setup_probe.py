"""Exercise a real rules setup waiter in an isolated, newly created home."""
import argparse
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess
import time
from urllib.parse import parse_qs, urlsplit
from urllib.request import Request, urlopen


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--binary', required=True)
    parser.add_argument('--directory', required=True)
    parser.add_argument('--resolve-args', required=True, help='JSON array selected from the skill preflight')
    args = parser.parse_args()
    root = Path(args.directory).resolve()
    root.mkdir(parents=True, exist_ok=False)
    home, studio = root / 'home', root / 'studio'
    home.mkdir()
    studio.mkdir()
    env = {key: value for key, value in os.environ.items() if key in {'PATH', 'TMPDIR', 'TEMP', 'TMP', 'SYSTEMROOT', 'LANG', 'LC_ALL'}}
    env.update(HOME=str(home), OBSTUDIO_DISABLE_SHARED_OBSERVER_DETECTION='1')
    binary = str(Path(args.binary).resolve(strict=True))
    commands = []

    def run(name, words, extra_env=None):
        command = [binary, *words]
        result = subprocess.run(command, env={**env, **(extra_env or {})}, capture_output=True, text=True, timeout=20)
        (root / (name + '.stdout')).write_text(result.stdout)
        (root / (name + '.stderr')).write_text(result.stderr)
        commands.append({'name': name, 'command': command, 'exit': result.returncode})
        return result

    def request(base, action, payload=None):
        data = None if payload is None else json.dumps(payload).encode()
        req = Request(base + '/api/organization/rules' + action, data=data, headers={'Origin': base, 'Sec-Fetch-Site': 'same-origin', 'X-Obstudio-Browser-Request': '1', 'Content-Type': 'application/json'})
        with urlopen(req, timeout=10) as response:
            return json.load(response)

    waiter = None
    outcome = {'success': False}
    try:
        ordinary = run('ordinary', ['rules', 'resolve', '--project', str(studio)])
        assert ordinary.returncode == 0 and json.loads(ordinary.stdout)['exists'] is False
        assert not list(home.rglob('*')), 'Ordinary resolve wrote managed home state'
        options = json.loads(args.resolve_args)
        assert isinstance(options, list) and all(isinstance(x, str) for x in options)
        flags = argparse.ArgumentParser()
        for flag in ['required', 'setup', 'no-browser']:
            flags.add_argument('--' + flag, action='store_true')
        flags.add_argument('--setup-timeout')
        selected = flags.parse_args(options)
        assert selected.required and selected.setup and selected.no_browser and selected.setup_timeout == '60s', 'Expected bounded, required, browserless setup'
        command = [binary, 'rules', 'resolve', '--project', str(studio), *options]
        with (root / 'waiting.stdout').open('w') as stdout, (root / 'waiting.stderr').open('w') as stderr:
            waiter = subprocess.Popen(command, env=env, stdout=stdout, stderr=stderr)
            deadline = time.monotonic() + 30
            while True:
                match = re.search(r'http://[^\s]+', (root / 'waiting.stderr').read_text())
                if match:
                    break
                assert waiter.poll() is None, 'Resolve exited before setup'
                assert time.monotonic() < deadline, 'No setup link'
                time.sleep(0.05)
            setup_url = match.group(0)
            parsed = urlsplit(setup_url)
            assert ipaddress.ip_address(parsed.hostname).is_loopback and parsed.scheme == 'http'
            base = parsed.scheme + '://' + parsed.netloc
            status = request(base, '/status')
            assert Path(status['studioFolder']).resolve() == studio
            assert status['studioId'] == parse_qs(parsed.query)['studio'][0]
            (root / 'setup-status.json').write_text(json.dumps(status, indent=2))
            policy = 'apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Application logs must use JSON and omit sensitive headers.\n'
            saved = request(base, '/save', {'yaml': policy, 'expectedHash': ''})
            (root / 'save-response.json').write_text(json.dumps(saved, indent=2))
            assert not saved.get('diagnostics')
            assert waiter.wait(timeout=20) == 0, 'Original resolve did not resume'
        commands.append({'name': 'waiting', 'command': command, 'pid': waiter.pid, 'exit': waiter.returncode})
        document = json.loads((root / 'waiting.stdout').read_text())
        execution = Path(document['path']).resolve()
        assert execution.is_relative_to(studio) and execution.read_bytes() == policy.encode()
        assert document['hash'] == hashlib.sha256(execution.read_bytes()).hexdigest()
        assert document['setup']['studioId'] == status['studioId']
        sidecars = list(execution.parent.glob('*.source.json'))
        assert len(sidecars) == 1 and isinstance(json.loads(sidecars[0].read_text()), dict)
        ci = run('ci', ['rules', 'resolve', '--project', str(root / 'ci-studio'), *options], {'CI': 'true'})
        assert ci.returncode != 0 and 'http://' not in ci.stderr
        assert request(base, '/status')['studioId'] == status['studioId']
        outcome.update(success=True, resumed_pid=waiter.pid, studio_id=status['studioId'], execution=str(execution), sidecar=str(sidecars[0]), rules_hash=document['hash'])
    finally:
        if waiter is not None and waiter.poll() is None:
            waiter.terminate()
            waiter.wait(timeout=10)
        stopped = run('stop-owned', ['stop'])
        outcome['stop_exit'] = stopped.returncode
        (root / 'commands.json').write_text(json.dumps(commands, indent=2))
        (root / 'outcome.json').write_text(json.dumps(outcome, indent=2))
    assert outcome['success'] and outcome['stop_exit'] == 0
    print(json.dumps(outcome, indent=2))


if __name__ == '__main__':
    main()
