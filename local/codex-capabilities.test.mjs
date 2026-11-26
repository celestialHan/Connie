import assert from 'node:assert/strict';
import { mkdir, mkdtemp, rm, symlink, writeFile } from 'node:fs/promises';
import { realpathSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { parseCodexVersion, probeCodex } from './codex-capabilities.mjs';

test('Codex SemVer preserves prerelease and build components', () => {
  for (const version of ['0.165.0', '0.171.0-alpha.13.2', '0.171.0', '0.171.0+build.metadata']) {
    assert.equal(parseCodexVersion(' codex-cli v' + version + ' ')?.version, version);
  }
  assert.equal(parseCodexVersion('0.171.0-alpha.13.2')?.prerelease, 'alpha.13.2');
  assert.equal(parseCodexVersion('0.171.0+build.metadata')?.build, 'build.metadata');
  for (const raw of ['not a version', '0.171', '0.171.0-alpha.01', '00.171.0', '0.171.0 warning: private']) {
    assert.equal(parseCodexVersion(raw), null);
  }
});

test('probe detects explicit CLI capabilities and isolates the login probe', async t => {
  const root = await mkdtemp(join(realpathSync(tmpdir()), 'connie-cp-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  const home = join(root, 'router-home');
  await mkdir(home, { mode: 0o700 });
  const env = { PATH: root + ':/usr/bin:/bin', HOME: join(root, 'user-home') };
  const binary = join(root, 'codex');
  assert.equal((await probeCodex({ env, home })).reason, 'codex_missing');
  for (const version of ['0.164.9', '0.165.0-alpha.1', '0.165.0', '0.171.0-alpha.13.2', '0.171.0']) {
    await writeFile(binary, `#!/bin/sh
case "$*" in
  '--version') printf 'codex-cli %s\\n' '${version}' ;;
  'app-server --help') printf '%s\\n' '--listen' ;;
  'exec --help') printf '%s\\n' '--json' ;;
  'exec resume --help') printf '%s\\n' '--json [SESSION_ID]' ;;
  'login --help') printf 'status\\n' ;;
  'login status')
    [ "$HOME" = "$CODEX_HOME" ] || exit 9
    printf 'Not logged in\\n'; exit 1 ;;
esac
`, { mode: 0o700 });
    const result = await probeCodex({ env, home });
    assert.equal(result.path, binary);
    assert.equal(result.version, version);
    if (['0.164.9', '0.165.0-alpha.1'].includes(version)) {
      assert.equal(result.state, 'incompatible');
      assert.equal(result.reason, 'version_below_minimum');
      assert.deepEqual(result.capabilities, {});
      continue;
    }
    assert.equal(result.state, 'unauthenticated');
    assert.equal(result.login, 'not_logged_in');
    assert.deepEqual(result.capabilities, { app_server: true, exec_json: true, exec_resume: true, login_status: true, exec_isolation: false });
  }
  await symlink(join(root, 'unused-sentinel'), join(home, 'auth.json'));
  const unsafe = await probeCodex({ env, home });
  assert.equal(unsafe.reason, 'isolated_home_unavailable');
  assert.equal(unsafe.login, 'unverified');
  await writeFile(binary, '#!/bin/sh\nprintf "unexpected output\\n"\n');
  assert.equal((await probeCodex({ env, home })).reason, 'version_unknown');
  await writeFile(binary, '#!/bin/sh\n[ "$1" != "--version" ] || printf "codex-cli 0.165.0\\n"\n');
  assert.equal((await probeCodex({ env, home })).reason, 'backend_unavailable');
});
