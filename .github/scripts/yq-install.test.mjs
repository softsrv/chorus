import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { it } from 'node:test';

const root = new URL('../../', import.meta.url);
const stale = '#!/bin/sh\nprintf "yq (https://github.com/mikefarah/yq/) version v%s\\n" "$YQ_VERSION"\n';

for (const platform of ['linux_amd64', 'linux_arm64', 'darwin_amd64', 'darwin_arm64']) {
  for (const [mode, diagnostic] of [
    ['partial-transfer', /yq: download failed/],
    ['wrong-bytes', /yq: SHA-256 checksum mismatch/],
  ]) {
    for (const existing of [false, true]) {
      it(`yq ${platform}: ${mode} leaves ${existing ? 'the stale executable intact' : 'no executable'}`, (t) => {
        const scratch = mkdtempSync(join(tmpdir(), 'chorus-yq-'));
        t.after(() => rmSync(scratch, { recursive: true, force: true }));
        const bin = join(scratch, 'bin');
        const tools = join(scratch, 'tools');
        const destination = join(bin, 'yq');
        const downloader = join(tools, 'download');
        mkdirSync(bin);
        mkdirSync(tools);
        if (existing) writeFileSync(destination, stale, { mode: 0o755 });
        writeFileSync(downloader, `#!/bin/sh
set -eu
while [ "$1" != -o ]; do shift; done
printf 'unverified bytes\\n' > "$2"
printf '%s\\n' "$FIXTURE_MODE" "$3" > "$FIXTURE_DIR/downloaded"
if [ "$FIXTURE_MODE" = partial-transfer ]; then exit 23; fi
`, { mode: 0o755 });
        writeFileSync(join(tools, 'node'), '#!/bin/sh\ntouch "$FIXTURE_DIR/node-started"\nexit 99\n', { mode: 0o755 });

        const result = spawnSync('make', [
          'test-ci-scripts', `BIN_DIR=${bin}`, `YQ_CURL=${downloader}`, `YQ_PLATFORM=${platform}`,
        ], {
          cwd: root,
          encoding: 'utf8',
          timeout: 10_000,
          env: {
            ...process.env,
            PATH: [tools, process.env.PATH].join(delimiter),
            FIXTURE_MODE: mode,
            FIXTURE_DIR: scratch,
          },
        });
        assert.ifError(result.error);
        assert.ok(result.status > 0, `expected Make to fail:\n${result.stdout}${result.stderr}`);
        assert.match(result.stderr, diagnostic);
        const [exercisedMode, url] = readFileSync(join(scratch, 'downloaded'), 'utf8').trimEnd().split('\n');
        assert.equal(exercisedMode, mode);
        assert.ok(url.endsWith(`/yq_${platform}`), `wrong release asset: ${url}`);
        assert.deepEqual(readdirSync(bin), existing ? ['yq'] : []);
        if (existing) assert.deepEqual(readFileSync(destination), Buffer.from(stale));
        assert.ok(!readdirSync(scratch).includes('node-started'), 'Node ran after yq provisioning failed');
      });
    }
  }
}
