import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

const source = resolve(dirname(fileURLToPath(import.meta.url)), '..')

function fixture(t, options = {}) {
  const temp = mkdtempSync(join(tmpdir(), 'sqnsl-release-test-'))
  t.after(() => rmSync(temp, { recursive: true, force: true }))
  const root = join(temp, 'checkout')
  const remote = join(temp, 'remote.git')
  const bin = join(temp, 'bin')
  mkdirSync(root)
  mkdirSync(bin)
  mkdirSync(join(root, 'scripts'))
  mkdirSync(join(root, 'web'))
  const env = {
    ...Object.fromEntries(Object.entries(process.env).filter(([name]) =>
      !name.startsWith('GIT_') && !['GH_TOKEN', 'GITHUB_TOKEN'].includes(name),
    )),
    GIT_CONFIG_NOSYSTEM: '1',
    GIT_CONFIG_GLOBAL: '/dev/null',
    GIT_TERMINAL_PROMPT: '0',
    PATH: `${bin}:${process.env.PATH}`,
    SQNSL_RELEASE_MOCK_STATE: join(temp, 'github.json'),
    SQNSL_RELEASE_TIMEOUT_SECONDS: '8',
    SQNSL_RELEASE_ROLLBACK_TIMEOUT_SECONDS: '3',
    SQNSL_RELEASE_POLL_SECONDS: '0.01',
    SQNSL_RELEASE_COMMAND_TIMEOUT_SECONDS: '3',
  }
  const git = (...args) => execFileSync('git', args, {
    cwd: root, env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
  }).trim()
  git('init', '--bare', '--initial-branch=main', remote)
  git('init', '--initial-branch=main')
  mkdirSync(join(remote, 'hooks'), { recursive: true })
  mkdirSync(join(root, '.git/hooks'), { recursive: true })
  git('config', 'user.name', 'Release Test')
  git('config', 'user.email', 'release-test@example.invalid')
  git('config', 'url.' + `file://${remote}` + '.insteadOf', 'git@github.com:synctune-open/sql-not-so-lite.git')
  git('remote', 'add', 'origin', 'git@github.com:synctune-open/sql-not-so-lite.git')
  for (const name of ['release.sh', 'scripts/release.mjs']) {
    if (existsSync(join(source, name))) copyFileSync(join(source, name), join(root, name))
  }
  if (existsSync(join(root, 'release.sh'))) chmodSync(join(root, 'release.sh'), 0o755)
  copyFileSync(join(source, 'scripts/fixtures/release-gh.mjs'), join(bin, 'gh'))
  chmodSync(join(bin, 'gh'), 0o755)
  writeFileSync(join(root, 'web/package.json'), '{"name":"web","private":true,"version":"0.0.0"}\n')
  writeFileSync(join(root, 'version.go'), 'package fixture\nvar Version = "dev"\n')
  git('add', '.')
  git('commit', '--no-gpg-sign', '-m', 'Fixture main')
  git('tag', '--no-sign', '-a', 'v0.0.1', '-m', 'Previous release')
  git('push', 'origin', 'HEAD:refs/heads/main', 'refs/tags/v0.0.1')
  const commit = git('rev-parse', 'HEAD')
  const tag = options.tag ?? 'v1.2.3'
  const state = { remote, commit, tag, scenario: 'success', calls: [], ...options }
  writeFileSync(env.SQNSL_RELEASE_MOCK_STATE, JSON.stringify(state))
  const readState = () => JSON.parse(readFileSync(env.SQNSL_RELEASE_MOCK_STATE, 'utf8'))
  const journals = () => {
    const dir = join(root, '.git/sqnsl-releases')
    return existsSync(dir) ? readdirSync(dir).filter(name => name.endsWith('.json')).map(name =>
      JSON.parse(readFileSync(join(dir, name), 'utf8')),
    ) : []
  }
  const advanceMain = () => {
    git('switch', '-c', 'remote-update')
    writeFileSync(join(root, 'release-input.txt'), 'mock merged change\n')
    git('add', 'release-input.txt')
    git('commit', '--no-gpg-sign', '-m', 'Advance fixture remote main')
    git('push', 'origin', 'HEAD:refs/heads/main')
    const latest = git('rev-parse', 'HEAD')
    git('switch', 'main')
    writeFileSync(env.SQNSL_RELEASE_MOCK_STATE, JSON.stringify({ ...readState(), commit: latest }))
    return latest
  }
  async function release(args = [tag], { signalOn, signal = 'SIGINT', extraEnv = {}, tokenInput } = {}) {
    const command = ['bash', 'release.sh', ...args]
    const terminal = tokenInput !== undefined
    const child = spawn(terminal ? 'python3' : command[0], terminal ?
      ['-c', 'import os, pty, sys; sys.exit(os.waitstatus_to_exitcode(pty.spawn(sys.argv[1:])))', ...command] :
      command.slice(1), { cwd: root, env: { ...env, ...extraEnv } })
    let output = ''
    let signalled = false
    let tokenSent = false
    const capture = data => {
      output += data
      if (terminal && !tokenSent && output.includes('One-off GitHub token (hidden, this run only): ')) {
        tokenSent = true
        child.stdin.write(tokenInput)
      }
      if (signalOn && !signalled && output.includes(signalOn)) {
        signalled = true
        if (terminal && signal === 'SIGINT') child.stdin.write('\x03')
        else child.kill(signal)
      }
    }
    child.stdout.on('data', capture)
    child.stderr.on('data', capture)
    const timeout = setTimeout(() => child.kill('SIGKILL'), 20_000)
    const result = await new Promise((resolve, reject) => {
      child.once('error', reject)
      child.once('close', (code, signal) => resolve({ code, signal, output }))
    }).finally(() => clearTimeout(timeout))
    assert.equal(result.signal, null, result.output)
    return result
  }
  return { root, remote, env, tag, commit, git, release, readState, journals, advanceMain }
}

function verifyReleaseTag(f, ref = 'refs/tags/v0.0.1') {
  execFileSync('bash', [join(source, 'scripts/verify-release-tag.sh')], {
    cwd: f.root,
    env: { ...f.env, RELEASE_REF: ref },
    stdio: ['ignore', 'pipe', 'pipe'],
  })
}

test('normalizes stable product versions with or without a v prefix', async () => {
  const { normalizeVersion } = await import('./release.mjs')
  assert.equal(normalizeVersion('1.2.3'), 'v1.2.3')
  assert.equal(normalizeVersion('v1.2.3'), 'v1.2.3')
  assert.equal(normalizeVersion('0.0.0'), 'v0.0.0')
  for (const version of ['', '1.2', '01.2.3', 'v01.2.3', 'V1.2.3', 'vv1.2.3',
    '1.2.3-rc.1', '1.2.3+build', ' 1.2.3', '1.2.3\n', '--help', '../1.2.3']) {
    assert.throws(() => normalizeVersion(version), /Expected X.Y.Z or vX.Y.Z/)
  }
})

test('the root release entry point is executable', () => {
  assert.ok(statSync(join(source, 'release.sh')).mode & 0o111)
})

test('release tag gate accepts a live annotated tag from main without changing it', t => {
  const f = fixture(t)
  const before = f.git('rev-parse', 'refs/tags/v0.0.1')
  verifyReleaseTag(f)
  assert.equal(f.git('rev-parse', 'refs/tags/v0.0.1'), before)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v0.0.1').split(/\s/)[0], before)
  assert.equal(f.git('status', '--porcelain'), '')
})

test('release tag gate accepts a live lightweight tag', t => {
  const f = fixture(t)
  f.git('tag', '--no-sign', f.tag)
  f.git('push', 'origin', `refs/tags/${f.tag}`)
  verifyReleaseTag(f, `refs/tags/${f.tag}`)
})

test('release tag gate accepts a tagged ancestor after main advances', t => {
  const f = fixture(t)
  f.advanceMain()
  verifyReleaseTag(f)
})

test('release tag gate rejects a tag deleted after checkout', t => {
  const f = fixture(t)
  f.git('push', 'origin', ':refs/tags/v0.0.1')
  assert.throws(() => verifyReleaseTag(f), /release tag was removed or replaced/)
})

test('release tag gate rejects a different tag object pointing to the same commit', t => {
  const f = fixture(t)
  f.git('tag', '--no-sign', '-a', f.tag, '-m', 'Replacement fixture tag')
  f.git('push', 'origin', `refs/tags/${f.tag}`)
  const replacement = f.git('rev-parse', `refs/tags/${f.tag}`)
  f.git('--git-dir', f.remote, 'update-ref', 'refs/tags/v0.0.1', replacement)
  assert.throws(() => verifyReleaseTag(f), /release tag was removed or replaced/)
})

test('release tag gate rejects checkout of a different main commit', t => {
  const f = fixture(t)
  f.advanceMain()
  f.git('switch', 'remote-update')
  assert.throws(() => verifyReleaseTag(f), /release tag was removed or replaced/)
})

test('release tag gate rejects an unmerged tagged commit', t => {
  const f = fixture(t)
  f.git('switch', '-c', 'unmerged')
  f.git('commit', '--no-gpg-sign', '--allow-empty', '-m', 'Unmerged fixture commit')
  f.git('tag', '--no-sign', f.tag)
  f.git('push', 'origin', `refs/tags/${f.tag}`)
  assert.throws(() => verifyReleaseTag(f, `refs/tags/${f.tag}`), /not reachable from origin\/main/)
})

test('release tag gate fails closed when the remote cannot be read', t => {
  const f = fixture(t)
  f.git('remote', 'set-url', 'origin', join(f.root, 'missing.git'))
  assert.throws(() => verifyReleaseTag(f), /does not appear to be a git repository/)
})

test('release tag gate requires an explicit tag ref', t => {
  const f = fixture(t)
  assert.throws(() => verifyReleaseTag(f, ''), /Set RELEASE_REF to the release tag ref/)
})

test('publishes a normalized annotated tag independently of the Homebrew tap without bumping unrelated files', async t => {
  const f = fixture(t)
  const before = f.git('rev-parse', 'refs/tags/v0.0.1')
  const result = await f.release(['1.2.3'])
  assert.equal(result.code, 0, result.output)
  assert.equal(f.git('rev-parse', 'v1.2.3^{commit}'), f.commit)
  assert.equal(f.git('cat-file', '-t', 'v1.2.3'), 'tag')
  assert.match(f.git('cat-file', '-p', 'v1.2.3'), /Release-Invocation: [a-f0-9-]+/)
  assert.equal(f.git('rev-parse', 'refs/tags/v0.0.1'), before)
  assert.equal(f.git('status', '--porcelain'), '')
  assert.equal(f.git('rev-parse', 'HEAD'), f.commit)
  assert.equal(JSON.parse(readFileSync(join(f.root, 'web/package.json'), 'utf8')).version, '0.0.0')
  assert.equal(f.journals()[0].outcome, 'released')
  assert.equal(f.journals()[0].baseline.tap, undefined)
  assert.match(result.output, /v1.2.3.*released/)
  assert.ok(f.readState().calls.some(call => call.endpoint.includes('/actions/runs/123')))
  assert.ok(!f.readState().calls.some(call => call.endpoint.includes('/homebrew-tap/')))
  assert.ok(!f.readState().calls.some(call => call.method === 'POST' || call.method === 'DELETE'))
  assert.ok(!existsSync(join(f.root, '.git/sqnsl-release.lock')))
})

test('switches from a feature branch and pulls main before releasing its latest commit', async t => {
  const f = fixture(t)
  const latest = f.advanceMain()
  f.git('switch', '-c', 'feature-work')
  writeFileSync(join(f.root, 'feature.txt'), 'mock feature work\n')
  f.git('add', 'feature.txt')
  f.git('commit', '--no-gpg-sign', '-m', 'Unmerged fixture feature')
  const feature = f.git('rev-parse', 'HEAD')
  f.git('config', 'pull.rebase', 'true')
  f.git('config', 'pull.ff', 'false')

  const result = await f.release()

  assert.equal(result.code, 0, result.output)
  assert.equal(f.git('branch', '--show-current'), 'main')
  assert.equal(f.git('rev-parse', 'HEAD'), latest)
  assert.equal(f.git('rev-parse', 'v1.2.3^{commit}'), latest)
  assert.equal(f.git('rev-parse', 'refs/heads/feature-work'), feature)
  assert.equal(f.git('--git-dir', f.remote, 'rev-parse', 'refs/heads/main'), latest)
  assert.equal(f.git('status', '--porcelain'), '')
  assert.equal(f.journals()[0].commit, latest)
})

for (const checkout of ['main', 'detached HEAD']) {
  test(`synchronizes a clean ${checkout} before GitHub authorization`, async t => {
    const f = fixture(t, { readOnly: true })
    const latest = f.advanceMain()
    if (checkout === 'detached HEAD') f.git('switch', '--detach', f.commit)

    const result = await f.release()

    assert.equal(result.code, 1, result.output)
    assert.match(result.output, /Need push access/)
    assert.equal(f.git('branch', '--show-current'), 'main')
    assert.equal(f.git('rev-parse', 'HEAD'), latest)
    assert.equal(f.journals()[0].commit, latest)
    assert.equal(f.journals()[0].outcome, 'preflight-failed')
    assert.throws(() => f.git('rev-parse', '--verify', 'refs/tags/v1.2.3'))
  })
}

test('a divergent local main is not merged, rebased, reset, or published', async t => {
  const f = fixture(t)
  const latest = f.advanceMain()
  writeFileSync(join(f.root, 'local-work.txt'), 'mock local main work\n')
  f.git('add', 'local-work.txt')
  f.git('commit', '--no-gpg-sign', '-m', 'Diverge fixture main')
  const local = f.git('rev-parse', 'HEAD')
  f.git('switch', '-c', 'feature-work', f.commit)
  f.git('config', 'pull.rebase', 'true')
  f.git('config', 'pull.ff', 'false')
  f.git('config', 'merge.autoStash', 'true')

  const result = await f.release()

  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /fast-forward/)
  assert.equal(f.git('branch', '--show-current'), 'main')
  assert.equal(f.git('rev-parse', 'HEAD'), local)
  assert.equal(f.git('--git-dir', f.remote, 'rev-parse', 'refs/heads/main'), latest)
  assert.equal(f.git('stash', 'list'), '')
  assert.equal(f.git('status', '--porcelain'), '')
  assert.equal(f.readState().calls.length, 0)
  assert.throws(() => f.git('rev-parse', '--verify', 'refs/tags/v1.2.3'))
  assert.ok(!existsSync(join(f.root, '.git/sqnsl-release.lock')))
})

test('a failed pull stops before GitHub access or tag creation', async t => {
  const f = fixture(t)
  f.git('switch', '-c', 'feature-work')
  f.git('config', 'remote.origin.uploadpack', 'false')

  const result = await f.release()

  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /git pull .*failed/)
  assert.equal(f.git('branch', '--show-current'), 'main')
  assert.equal(f.git('rev-parse', 'HEAD'), f.commit)
  assert.equal(f.readState().calls.length, 0)
  assert.equal(f.journals()[0].outcome, 'preflight-failed')
  assert.throws(() => f.git('rev-parse', '--verify', 'refs/tags/v1.2.3'))
  assert.ok(!existsSync(join(f.root, '.git/sqnsl-release.lock')))
})

test('main checked out in another worktree is left untouched and blocks release', async t => {
  const f = fixture(t)
  f.git('switch', '-c', 'feature-work')
  const other = join(f.root, '..', 'other-main')
  f.git('worktree', 'add', other, 'main')

  const result = await f.release()

  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /main.*already (used by worktree|checked out)/)
  assert.equal(f.git('branch', '--show-current'), 'feature-work')
  assert.equal(f.git('-C', other, 'rev-parse', 'HEAD'), f.commit)
  assert.equal(f.git('-C', other, 'status', '--porcelain'), '')
  assert.equal(f.readState().calls.length, 0)
  assert.throws(() => f.git('rev-parse', '--verify', 'refs/tags/v1.2.3'))
  assert.ok(!existsSync(join(f.root, '.git/sqnsl-release.lock')))
})

test('a hidden one-off token overrides environment credentials for gh only without saving or echoing it', async t => {
  const f = fixture(t, { noPackageAccess: true })
  const token = 'mock-one-off-release-token'
  const hook = join(f.root, '.git/hooks/pre-push')
  writeFileSync(hook, '#!/bin/sh\n' +
    'if [ "$GH_TOKEN" != "mock-inherited-token" ] || [ "$GITHUB_TOKEN" != "mock-inherited-github-token" ]; then\n' +
    '  echo "One-off credentials leaked to Git" >&2\n  exit 1\nfi\n')
  chmodSync(hook, 0o755)
  const result = await f.release(undefined, {
    tokenInput: `${token}\n`,
    extraEnv: { GH_TOKEN: 'mock-inherited-token', GITHUB_TOKEN: 'mock-inherited-github-token' },
  })
  assert.equal(result.code, 0, result.output)
  assert.equal(result.output.match(/One-off GitHub token \(hidden, this run only\): /g)?.length, 1)
  assert.ok(!result.output.includes(token), result.output)
  const calls = f.readState().calls
  const authenticated = calls.findIndex(call => call.oneOffToken)
  assert.ok(authenticated > 0)
  assert.equal(calls[authenticated].endpoint, 'repos/synctune-open/sql-not-so-lite')
  assert.ok(calls.slice(authenticated).every(call => call.oneOffToken && !call.githubTokenPresent))
  assert.ok(!JSON.stringify(f.journals()).includes(token))
  assert.ok(!readFileSync(join(f.root, '.git/config'), 'utf8').includes(token))
  assert.equal(f.journals()[0].outcome, 'released')
  assert.equal(f.git('status', '--porcelain'), '')
})

test('a one-off token also works without a saved gh login', async t => {
  const f = fixture(t, { authRequired: true })
  const result = await f.release(undefined, { tokenInput: 'mock-one-off-release-token\n' })
  assert.equal(result.code, 0, result.output)
  assert.equal(f.journals()[0].outcome, 'released')
  assert.ok(!result.output.includes('mock-one-off-release-token'))
})

for (const status of [401, 403]) {
  test(`a GitHub HTTP ${status} prompts once and repeats repository authorization with the one-off token`, async t => {
    const f = fixture(t, { authStatus: status })
    const result = await f.release(undefined, { tokenInput: 'mock-one-off-release-token\n' })
    assert.equal(result.code, 0, result.output)
    assert.equal(f.readState().calls[1].endpoint, 'repos/synctune-open/sql-not-so-lite')
    assert.equal(f.readState().calls[1].oneOffToken, true)
  })
}

for (const [name, input, code, message] of [
  ['blank input', '\n', 1, /nonempty GitHub token/],
  ['whitespace in input', 'mock invalid token\n', 1, /without whitespace/],
  ['EOF', '\x04', 1, /Token entry cancelled/],
  ['Ctrl-C', '\x03', 130, /Interrupted by SIGINT/],
  ['a timeout', '', 1, /Timed out waiting for the one-off GitHub token/],
]) {
  test(`one-off token entry stops safely on ${name}`, async t => {
    const f = fixture(t, { noPackageAccess: true })
    const result = await f.release(undefined, {
      tokenInput: input,
      extraEnv: { SQNSL_RELEASE_COMMAND_TIMEOUT_SECONDS: '0.7' },
    })
    assert.equal(result.code, code, result.output)
    assert.match(result.output, message)
    assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
    assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
    assert.equal(f.journals()[0].outcome, 'preflight-failed')
    assert.ok(!existsSync(join(f.root, '.git/sqnsl-release.lock')))
  })
}

test('a rejected one-off token is not retried or exposed in errors and recovery journals', async t => {
  const f = fixture(t, { noPackageAccess: true, echoRejectedToken: true })
  const token = 'mock-rejected-release-token'
  const result = await f.release(undefined, { tokenInput: `${token}\n` })
  assert.equal(result.code, 1, result.output)
  assert.equal(result.output.match(/One-off GitHub token \(hidden, this run only\): /g)?.length, 1)
  assert.ok(!result.output.includes(token), result.output)
  assert.match(result.output, /\[REDACTED\]/)
  assert.ok(!JSON.stringify(f.journals()).includes(token))
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
})

test('a one-off token without source-repository push access cannot publish', async t => {
  const f = fixture(t, { noPackageAccess: true, oneOffReadOnly: true })
  const result = await f.release(undefined, { tokenInput: 'mock-one-off-release-token\n' })
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /Need push access/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
})

test('package service failures never prompt for credentials or proceed with an empty registry', async t => {
  const f = fixture(t, { packageStatus: 503 })
  const result = await f.release(undefined, { tokenInput: '' })
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /Cannot inventory GHCR safely.*connectivity/)
  assert.doesNotMatch(result.output, /One-off GitHub token \(hidden/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
})

test('the one-off token remains available for cancellation and rollback without another prompt', async t => {
  const f = fixture(t, { noPackageAccess: true, scenario: 'running' })
  const result = await f.release(undefined, {
    tokenInput: 'mock-one-off-release-token\n',
    signalOn: 'in_progress/pending',
  })
  assert.equal(result.code, 130, result.output)
  assert.match(result.output, /Rollback complete/)
  assert.equal(result.output.match(/One-off GitHub token \(hidden, this run only\): /g)?.length, 1)
  const cancellation = f.readState().calls.find(call => call.method === 'POST')
  assert.equal(cancellation?.oneOffToken, true)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
})

test('failed CI rolls back only owned tags after proving publication was skipped', async t => {
  const f = fixture(t, { scenario: 'ci-failure' })
  const latest = f.advanceMain()
  f.git('switch', '-c', 'feature-work')
  const previous = f.git('rev-parse', 'refs/tags/v0.0.1')
  const result = await f.release()
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /Rollback complete/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  assert.throws(() => f.git('rev-parse', '--verify', 'refs/tags/v1.2.3'))
  assert.equal(f.git('rev-parse', 'refs/tags/v0.0.1'), previous)
  assert.equal(f.git('branch', '--show-current'), 'main')
  assert.equal(f.git('rev-parse', 'HEAD'), latest)
  assert.equal(f.git('rev-parse', 'refs/heads/feature-work'), f.commit)
  assert.equal(f.git('status', '--porcelain'), '')
  assert.equal(f.journals()[0].outcome, 'rolled-back')
  assert.deepEqual(f.journals()[0].publicationJobs.map(job => job.name), [
    'Publish release and multiarch image',
  ])
  assert.ok(f.readState().calls.some(call =>
    call.endpoint === 'repos/synctune-open/sql-not-so-lite/actions/runs/123/attempts/1/jobs?per_page=100',
  ))
  assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
})

test('a failed unpublished historical run permits a new release without claiming the old run', async t => {
  const f = fixture(t, { tag: 'v0.0.3', previousRuns: [{}] })
  const result = await f.release()
  assert.equal(result.code, 0, result.output)
  const journal = f.journals()[0]
  assert.equal(journal.runId, 123)
  assert.deepEqual(journal.previousRuns.map(run => run.id), [100])
  assert.ok(f.readState().calls.some(call =>
    call.endpoint === 'repos/synctune-open/sql-not-so-lite/actions/runs/100/attempts/1/jobs?per_page=100',
  ))
  assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
  assert.equal(f.git('rev-parse', 'v0.0.3^{commit}'), f.commit)
})

test('an unpublished historical run without a Homebrew job also permits a safe retry', async t => {
  const f = fixture(t, { previousRuns: [{ withoutHomebrewJob: true }] })
  const result = await f.release()
  assert.equal(result.code, 0, result.output)
  assert.deepEqual(f.journals()[0].previousRuns[0].publicationJobs.map(job => job.name), [
    'Publish release and multiarch image',
  ])
  assert.equal(f.journals()[0].runId, 123)
})

test('multiple failed, cancelled, or timed-out unpublished runs are excluded even at the same commit', async t => {
  const f = fixture(t, { previousRuns: [
    { sameCommit: true },
    { conclusion: 'cancelled' },
    { conclusion: 'timed_out' },
  ] })
  const result = await f.release()
  assert.equal(result.code, 0, result.output)
  assert.deepEqual(f.journals()[0].previousRuns.map(run => run.id), [100, 101, 102])
  assert.equal(f.journals()[0].runId, 123)
})

test('a rolled-back CI failure can release the same version in a new invocation', async t => {
  const f = fixture(t, { scenario: 'ci-failure' })
  const failed = await f.release()
  assert.equal(failed.code, 1, failed.output)
  assert.match(failed.output, /Rollback complete/)
  writeFileSync(f.env.SQNSL_RELEASE_MOCK_STATE, JSON.stringify({
    ...f.readState(), scenario: 'success', registered: false, polls: 0,
    runId: 124, previousRuns: [{ id: 123, head_sha: f.commit }],
  }))
  const retried = await f.release()
  assert.equal(retried.code, 0, retried.output)
  const released = f.journals().find(journal => journal.outcome === 'released')
  assert.equal(released.runId, 124)
  assert.deepEqual(released.previousRuns.map(run => run.id), [123])
  assert.equal(f.git('rev-parse', 'v1.2.3^{commit}'), f.commit)
})

for (const [name, previousRun, options, message] of [
  ['an active historical run', { status: 'in_progress', conclusion: null }, {}, /Historical Release run/],
  ['a queued historical run', { status: 'queued', conclusion: null }, {}, /Historical Release run/],
  ['a rerun of a historical release', { run_attempt: 2 }, {}, /identity\/attempt changed/],
  ['historical image publication', { publicationStarted: true }, {}, /may have started publication/],
  ['historical Homebrew publication', { homebrewPublished: true }, {}, /may have started publication/],
  ['missing historical source publication job', { missingJobs: true }, {}, /Cannot identify publication jobs/],
  ['duplicate historical source publication jobs', { duplicatePublicationJob: true }, {}, /Cannot identify publication jobs/],
  ['duplicate historical Homebrew publication jobs', { duplicateHomebrewJob: true }, {}, /Cannot identify publication jobs/],
  ['inaccessible historical publication jobs', { jobsFailure: true }, {}, /HTTP 503/],
  ['a malformed historical commit', { head_sha: 'invalid' }, {}, /identity\/attempt changed/],
  ['a historical run rerun during verification', {}, { previousRerunOnRead: true }, /identity\/attempt changed/],
  ['a historical run rerun before tag creation', {}, { previousRerunBeforePush: true }, /identity\/attempt changed/],
  ['a new historical run before tag creation', {}, { previousAddedBeforePush: true }, /history changed before tag creation/],
]) {
  test(`retry rejects ${name} before creating release resources`, async t => {
    const f = fixture(t, { previousRuns: [previousRun], ...options })
    const result = await f.release()
    assert.equal(result.code, 1, result.output)
    assert.match(result.output, message)
    assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
    assert.throws(() => f.git('rev-parse', '--verify', 'refs/tags/v1.2.3'))
    assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
    assert.ok(!existsSync(join(f.root, '.git/sqnsl-release.lock')))
  })
}

test('a retry cancels and rolls back only the new owned run', async t => {
  const f = fixture(t, { previousRuns: [{ sameCommit: true }], scenario: 'running' })
  const result = await f.release(undefined, { signalOn: 'in_progress/pending' })
  assert.equal(result.code, 130, result.output)
  assert.match(result.output, /Rollback complete/)
  const writes = f.readState().calls.filter(call => call.method !== 'GET')
  assert.deepEqual(writes.map(call => call.endpoint), [
    'repos/synctune-open/sql-not-so-lite/actions/runs/123/cancel',
  ])
  assert.equal(f.journals()[0].runId, 123)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
})

test('an old run cannot be claimed when a retried tag has no newly registered workflow', async t => {
  const f = fixture(t, { previousRuns: [{ sameCommit: true }], neverRegisters: true })
  const result = await f.release(undefined, {
    extraEnv: { SQNSL_RELEASE_TIMEOUT_SECONDS: '0.5', SQNSL_RELEASE_ROLLBACK_TIMEOUT_SECONDS: '0.5' },
  })
  assert.equal(result.code, 2, result.output)
  assert.equal(f.journals()[0].runId, undefined)
  assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
  assert.ok(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'))
})

test('a historical rerun after tag push preserves the retry tag rather than canceling old work', async t => {
  const f = fixture(t, { previousRuns: [{}], previousRerunAfterPush: true })
  const result = await f.release()
  assert.equal(result.code, 2, result.output)
  assert.match(result.output, /identity\/attempt changed/)
  assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
  assert.ok(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'))
})

test('duplicate historical run identities cannot be treated as separate safe attempts', async t => {
  const f = fixture(t, { previousRuns: [{ id: 100 }, { id: 100 }] })
  const result = await f.release()
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /Duplicate Release run identities/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
})

test('help and invalid CLI arguments leave the checkout and GitHub untouched', async t => {
  const f = fixture(t)
  f.git('switch', '-c', 'feature-work')
  const help = await f.release(['--help'])
  assert.equal(help.code, 0, help.output)
  assert.match(help.output, /Usage:/)
  for (const args of [[], ['1.2.3', 'extra'], ['01.2.3'], ['v1.2.3-rc.1'], ['1.2.3\n']]) {
    const result = await f.release(args)
    assert.equal(result.code, 64, result.output)
    assert.match(result.output, /Usage:/)
  }
  assert.equal(f.git('branch', '--show-current'), 'feature-work')
  assert.equal(f.git('rev-parse', 'HEAD'), f.commit)
  assert.equal(f.readState().calls.length, 0)
  assert.equal(f.journals().length, 0)
})

for (const [name, options, message] of [
  ['existing GitHub release', { existingRelease: true }, /already exists/],
  ['existing GHCR image without a Git tag', { existingImage: true }, /already has.*GHCR/],
  ['missing package permissions', { noPackageAccess: true }, /read:packages/],
  ['disabled release workflow', { disabled: true }, /workflow is missing or disabled/],
  ['read-only repository access', { readOnly: true }, /Need push access/],
  ['successful historical run', { previousRuns: [{ conclusion: 'success' }] }, /Historical Release run/],
]) {
  test(`preflight rejects ${name} without mutating release resources`, async t => {
    const f = fixture(t, options)
    const result = await f.release()
    assert.equal(result.code, 1, result.output)
    assert.match(result.output, message)
    assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
    assert.throws(() => f.git('rev-parse', '--verify', 'refs/tags/v1.2.3'))
    assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
  })
}

test('preflight rejects existing prefixed and unprefixed Git versions', async t => {
  for (const existing of ['v1.2.3', '1.2.3']) {
    const f = fixture(t)
    f.git('tag', '--no-sign', '-a', existing, '-m', 'Existing release')
    f.git('push', 'origin', `refs/tags/${existing}`)
    const before = f.git('ls-remote', '--refs', 'origin', `refs/tags/${existing}`)
    const result = await f.release()
    assert.equal(result.code, 1, result.output)
    assert.match(result.output, /already exists/)
    assert.equal(f.git('ls-remote', '--refs', 'origin', `refs/tags/${existing}`), before)
    assert.equal(f.readState().calls.length, 0)
  }
})

test('version advancement compares numeric components, not strings or floating point', async t => {
  const older = fixture(t)
  older.git('tag', '--no-sign', '-a', 'v1.10.0', '-m', 'Newer version')
  older.git('push', 'origin', 'refs/tags/v1.10.0')
  const rejected = await older.release(['1.2.3'])
  assert.equal(rejected.code, 1, rejected.output)
  assert.match(rejected.output, /must be greater than v1.10.0/)
  const huge = fixture(t, { tag: 'v9007199254740993.0.0' })
  huge.git('tag', '--no-sign', '-a', 'v9007199254740992.99.0', '-m', 'Large prior version')
  huge.git('push', 'origin', 'refs/tags/v9007199254740992.99.0')
  const accepted = await huge.release()
  assert.equal(accepted.code, 0, accepted.output)
})

for (const changes of ['untracked', 'unstaged', 'staged']) {
  test(`a feature checkout with ${changes} changes is preserved without switching or stashing`, async t => {
    const f = fixture(t)
    f.git('switch', '-c', 'feature-work')
    f.git('config', 'merge.autoStash', 'true')
    const path = changes === 'untracked' ? 'uncommitted.txt' : 'version.go'
    writeFileSync(join(f.root, path), 'mock work\n')
    if (changes === 'staged') f.git('add', path)
    const before = f.git('status', '--porcelain')

    const result = await f.release()

    assert.equal(result.code, 1, result.output)
    assert.match(result.output, /Checkout is dirty/)
    assert.equal(f.git('branch', '--show-current'), 'feature-work')
    assert.equal(f.git('rev-parse', 'HEAD'), f.commit)
    assert.equal(f.git('status', '--porcelain'), before)
    assert.equal(readFileSync(join(f.root, path), 'utf8'), 'mock work\n')
    assert.equal(f.git('stash', 'list'), '')
    assert.equal(f.readState().calls.length, 0)
  })
}

test('unpushed local main commits are preserved and rejected', async t => {
  const ahead = fixture(t)
  writeFileSync(join(ahead.root, 'unreleased.txt'), 'mock work\n')
  ahead.git('add', 'unreleased.txt')
  ahead.git('commit', '--no-gpg-sign', '-m', 'Unreleased fixture work')
  const head = ahead.git('rev-parse', 'HEAD')
  const result = await ahead.release()
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /HEAD must equal current origin\/main/)
  assert.equal(ahead.git('rev-parse', 'HEAD'), head)
  assert.equal(ahead.readState().calls.length, 0)
})

test('a lock owned by another invocation is never removed', async t => {
  const f = fixture(t)
  f.git('switch', '-c', 'feature-work')
  const lock = join(f.root, '.git/sqnsl-release.lock')
  mkdirSync(lock)
  writeFileSync(join(lock, 'owner'), 'another-invocation')
  const result = await f.release()
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /Cannot acquire release lock/)
  assert.equal(readFileSync(join(lock, 'owner'), 'utf8'), 'another-invocation')
  assert.equal(f.git('branch', '--show-current'), 'feature-work')
  assert.equal(f.readState().calls.length, 0)
})

test('an active Git operation blocks release before switching branches', async t => {
  const f = fixture(t)
  f.git('switch', '-c', 'feature-work')
  const mergeHead = join(f.root, '.git/MERGE_HEAD')
  writeFileSync(mergeHead, `${f.commit}\n`)

  const result = await f.release()

  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /Finish the active Git operation first: MERGE_HEAD/)
  assert.equal(f.git('branch', '--show-current'), 'feature-work')
  assert.equal(readFileSync(mergeHead, 'utf8'), `${f.commit}\n`)
  assert.equal(f.readState().calls.length, 0)
})

test('tag pushes do not follow unrelated annotated tags from Git configuration', async t => {
  const f = fixture(t)
  f.git('config', 'push.followTags', 'true')
  f.git('tag', '--no-sign', '-a', 'scratch-tag', '-m', 'Unrelated tag')
  const result = await f.release()
  assert.equal(result.code, 0, result.output)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/scratch-tag'), '')
})

test('the first packaged release allows an absent GHCR package', async t => {
  const f = fixture(t, { firstRelease: true })
  const result = await f.release()
  assert.equal(result.code, 0, result.output)
  assert.deepEqual(f.journals()[0].baseline.images, [])
})

test('SIGINT cancels and waits for the exact owned run before deleting tags', async t => {
  const f = fixture(t, { scenario: 'running' })
  const result = await f.release(undefined, { signalOn: 'in_progress/pending' })
  assert.equal(result.code, 130, result.output)
  assert.match(result.output, /Rollback complete/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  const calls = f.readState().calls
  const cancel = calls.findIndex(call => call.method === 'POST')
  const jobs = calls.findIndex(call => call.endpoint.includes('/attempts/1/jobs'))
  assert.ok(cancel >= 0 && cancel < jobs)
  assert.equal(calls[cancel].endpoint, 'repos/synctune-open/sql-not-so-lite/actions/runs/123/cancel')
  assert.ok(calls.slice(cancel + 1, jobs).some(call => call.endpoint.endsWith('/actions/runs/123')))
  assert.ok(calls[jobs].remoteTag, 'Tag must still exist while publication is being checked')
  assert.equal(f.readState().cancelled, true)
})

test('a workflow timeout cancels the run and rolls back with a failure exit code', async t => {
  const f = fixture(t, { scenario: 'running' })
  const result = await f.release(undefined, {
    extraEnv: { SQNSL_RELEASE_TIMEOUT_SECONDS: '0.6' },
  })
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /Rollback complete/)
  assert.equal(f.readState().cancelled, true)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
})

test('a cancellation race with a terminal run is rechecked rather than treated as successful cancellation', async t => {
  const f = fixture(t, { scenario: 'cancel-race' })
  const result = await f.release(undefined, { signalOn: 'in_progress/pending' })
  assert.equal(result.code, 130, result.output)
  assert.match(result.output, /Cancellation request failed/)
  assert.match(result.output, /became terminal before cancellation/)
  assert.match(result.output, /Rollback complete/)
})

for (const [name, options, message] of [
  ['cancellation fails', { scenario: 'cancel-failure' }, /Cancellation request failed/],
  ['cancellation never reaches terminal state', { scenario: 'cancel-hangs' }, /deadline|timed out/],
  ['publication job data is inaccessible', { scenario: 'ci-failure', jobsFailure: true }, /HTTP 403/],
  ['the source publication job cannot be identified', { scenario: 'ci-failure', missingJobs: true }, /Cannot identify publication jobs/],
  ['source publication jobs have duplicate identities', { scenario: 'ci-failure', duplicatePublicationJob: true }, /Cannot identify publication jobs/],
  ['the run was rerun by another actor', { scenario: 'ci-failure', rerunOnRead: true }, /identity\/attempt changed/],
  ['multiple runs claim the tag', { scenario: 'ci-failure', concurrentRun: true }, /Multiple Release runs/],
  ['the run points to a different commit', { scenario: 'ci-failure', wrongHead: true }, /identity\/attempt changed/],
  ['remote tag ownership changes', { scenario: 'ci-failure', changeRemote: true }, /Remote v1.2.3 ownership changed/],
]) {
  test(`rollback is incomplete and preserves tags when ${name}`, async t => {
    const f = fixture(t, options)
    const result = await f.release(undefined, {
      signalOn: options.scenario.startsWith('cancel-') ? 'in_progress/pending' : undefined,
      extraEnv: { SQNSL_RELEASE_ROLLBACK_TIMEOUT_SECONDS: '2' },
    })
    assert.equal(result.code, 2, result.output)
    assert.match(result.output, message)
    assert.match(result.output, /Rollback incomplete/)
    assert.doesNotMatch(result.output, /Rollback complete:/)
    assert.ok(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'))
    assert.equal(f.journals()[0].outcome, 'rollback-incomplete')
    assert.ok(!f.readState().calls.some(call => call.method === 'DELETE'))
    if (options.changeRemote) {
      assert.equal(f.git('--git-dir', f.remote, 'rev-parse', 'refs/tags/v1.2.3'), f.commit)
    }
  })
}

for (const scenario of ['publish-failure', 'homebrew-failure']) {
  test(`${scenario} retains partially published GitHub and GHCR state for coordinated recovery`, async t => {
    const f = fixture(t, { scenario })
    const result = await f.release()
    assert.equal(result.code, 2, result.output)
    assert.match(result.output, /Publication started or may have started/)
    assert.match(result.output, /GitHub assets and GHCR version\/latest images/)
    assert.doesNotMatch(result.output, /Rollback complete:/)
    assert.ok(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'))
    const journal = f.journals()[0]
    assert.equal(journal.baseline.release, null)
    assert.equal(journal.after.release.tag_name, 'v1.2.3')
    assert.ok(journal.after.images.some(image => image.metadata.container.tags.includes('latest')))
    assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
  })
}

test('a local tag changed by another writer is preserved even when remote cleanup succeeds', async t => {
  const f = fixture(t, { scenario: 'ci-failure', changeLocal: true })
  const result = await f.release()
  assert.equal(result.code, 2, result.output)
  assert.match(result.output, /Local v1.2.3 ownership changed/)
  assert.equal(f.git('rev-parse', 'refs/tags/v1.2.3'), f.commit)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  assert.equal(f.journals()[0].remoteTagRemoved, true)
})

test('remote deletion denial is reported and the recovery tag is retained', async t => {
  const f = fixture(t, { scenario: 'ci-failure' })
  const hook = join(f.remote, 'hooks/pre-receive')
  writeFileSync(hook, '#!/bin/sh\nwhile read -r old new ref; do\n' +
    '  if [ "$new" = "0000000000000000000000000000000000000000" ]; then\n' +
    '    echo "mock: deletion denied" >&2\n    exit 1\n  fi\ndone\n')
  chmodSync(hook, 0o755)
  const result = await f.release()
  assert.equal(result.code, 2, result.output)
  assert.match(result.output, /deletion denied/)
  assert.match(result.output, /Rollback incomplete/)
  assert.equal(f.git('rev-parse', 'refs/tags/v1.2.3'), f.journals()[0].tagObject)
  assert.ok(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'))
})

test('resources created after initial preflight are checked again before pushing the tag', async t => {
  const f = fixture(t, { imageAfterPreflight: true })
  const result = await f.release()
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /already has.*GHCR/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  assert.equal(f.readState().published, undefined)
})

test('a concurrent draft release is detected even when the by-tag endpoint hides it', async t => {
  const f = fixture(t, { draftAfterPreflight: true })
  const result = await f.release(undefined, { extraEnv: { SQNSL_RELEASE_TIMEOUT_SECONDS: '0.5' } })
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /already exists.*GitHub releases/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  assert.equal(f.readState().published, undefined)
})

test('a tag replaced before run ownership is established cannot authorize cancellation', async t => {
  const f = fixture(t, { scenario: 'running', changeRemoteBeforeRegistration: true })
  const result = await f.release(undefined, { signalOn: 'in_progress/pending' })
  assert.equal(result.code, 2, result.output)
  assert.ok(!f.readState().calls.some(call => call.method !== 'GET'), result.output)
  assert.equal(f.git('--git-dir', f.remote, 'rev-parse', 'refs/tags/v1.2.3'), f.commit)
  assert.match(result.output, /ownership/)
})

test('the remote deletion lease protects a tag replaced between inspection and push', async t => {
  const f = fixture(t, { scenario: 'ci-failure' })
  const hook = join(f.root, '.git/hooks/pre-push')
  writeFileSync(hook, `#!/usr/bin/env node
const { readFileSync } = require('node:fs')
const { execFileSync } = require('node:child_process')
for (const row of readFileSync(0, 'utf8').trim().split('\\n')) {
  const [, localObject, remoteRef] = row.split(' ')
  if (/^0+$/.test(localObject)) {
    execFileSync('git', ['--git-dir', ${JSON.stringify(f.remote)}, 'update-ref', remoteRef, ${JSON.stringify(f.commit)}])
  }
}
`)
  chmodSync(hook, 0o755)
  const result = await f.release()
  assert.equal(result.code, 2, result.output)
  assert.match(result.output, /Rollback incomplete/)
  assert.equal(f.git('--git-dir', f.remote, 'rev-parse', 'refs/tags/v1.2.3'), f.commit)
  assert.equal(f.git('rev-parse', 'refs/tags/v1.2.3'), f.journals()[0].tagObject)
})

test('unknown workflow registration is bounded and never authorizes tag deletion', async t => {
  const f = fixture(t, { neverRegisters: true })
  const result = await f.release(undefined, {
    extraEnv: { SQNSL_RELEASE_TIMEOUT_SECONDS: '0.5', SQNSL_RELEASE_ROLLBACK_TIMEOUT_SECONDS: '0.5' },
  })
  assert.equal(result.code, 2, result.output)
  assert.match(result.output, /Rollback incomplete/)
  assert.ok(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'))
  assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
})

test('a hung GitHub command times out before creating release resources', async t => {
  const f = fixture(t, { hangAPI: true })
  const result = await f.release(undefined, {
    extraEnv: { SQNSL_RELEASE_COMMAND_TIMEOUT_SECONDS: '0.5' },
  })
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /timed out/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  assert.ok(!existsSync(join(f.root, '.git/sqnsl-release.lock')))
})

for (const [signal, code] of [['SIGTERM', 143], ['SIGHUP', 129]]) {
  test(`${signal} performs the same coordinated rollback as SIGINT`, async t => {
    const f = fixture(t, { scenario: 'running' })
    const result = await f.release(undefined, { signalOn: 'in_progress/pending', signal })
    assert.equal(result.code, code, result.output)
    assert.match(result.output, /Rollback complete/)
    assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  })
}

test('delayed workflow registration still selects only the new tag run', async t => {
  const f = fixture(t, { registrationDelay: 2 })
  const result = await f.release()
  assert.equal(result.code, 0, result.output)
  assert.match(result.output, /Waiting for the Release workflow/)
  assert.equal(f.journals()[0].runId, 123)
})

for (const [name, options] of [
  ['missing release checksums', { missingAssets: 'checksums.txt' }],
  ['missing release signature', { missingAssets: 'checksums.txt.sigstore.json' }],
  ['only a partial architecture image, not the canonical version image', { partialImageOnly: true }],
]) {
  test(`a successful workflow with ${name} is not reported as a verified release`, async t => {
    const f = fixture(t, options)
    const result = await f.release(undefined, {
      extraEnv: { SQNSL_RELEASE_TIMEOUT_SECONDS: '1' },
    })
    assert.equal(result.code, 2, result.output)
    assert.doesNotMatch(result.output, /v1.2.3 released:/)
    assert.match(result.output, /Rollback incomplete/)
    assert.ok(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'))
    assert.ok(!f.readState().calls.some(call => call.method !== 'GET'))
  })
}

test('a rejected tag push is conservatively retained when workflow absence cannot be proved', async t => {
  const f = fixture(t)
  const hook = join(f.remote, 'hooks/pre-receive')
  writeFileSync(hook, '#!/bin/sh\necho "mock: tag creation denied" >&2\nexit 1\n')
  chmodSync(hook, 0o755)
  const result = await f.release(undefined, {
    extraEnv: { SQNSL_RELEASE_ROLLBACK_TIMEOUT_SECONDS: '0.5' },
  })
  assert.equal(result.code, 2, result.output)
  assert.match(result.output, /tag creation denied/)
  assert.match(result.output, /Rollback incomplete/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', 'refs/tags/v1.2.3'), '')
  assert.equal(f.git('rev-parse', 'refs/tags/v1.2.3'), f.journals()[0].tagObject)
})

test('a lost GitHub connection while the workflow runs does not stop the release', async t => {
  const f = fixture(t, { outage: { requests: 5 } })
  const result = await f.release()
  assert.equal(result.code, 0, result.output)
  assert.match(result.output, /Connection problem, retrying/)
  assert.doesNotMatch(result.output, /rollback/i)
  assert.ok(!f.readState().calls.some(call => call.endpoint.endsWith('/cancel')))
  assert.ok(f.git('ls-remote', '--refs', 'origin', `refs/tags/${f.tag}`))
})

test('rollback waits out a lost GitHub connection and still removes the owned tag', async t => {
  const f = fixture(t, { scenario: 'running', outage: { requests: 5, afterCancel: true } })
  const result = await f.release(undefined, { signalOn: 'in_progress/pending' })
  assert.equal(result.code, 130, result.output)
  assert.match(result.output, /Connection problem, retrying/)
  assert.equal(f.git('ls-remote', '--refs', 'origin', `refs/tags/${f.tag}`), '')
})

test('an outage longer than the release deadline stops with the tag kept for recovery', async t => {
  const f = fixture(t, { outage: { requests: 100_000 } })
  const result = await f.release(undefined, {
    extraEnv: { SQNSL_RELEASE_TIMEOUT_SECONDS: '0.5', SQNSL_RELEASE_ROLLBACK_TIMEOUT_SECONDS: '0.5' },
  })
  assert.equal(result.code, 2, result.output)
  assert.ok(f.git('ls-remote', '--refs', 'origin', `refs/tags/${f.tag}`))
})

for (const [name, scenario, match, arrives, code] of [
  ['tag push lost before it arrives', 'success', 'push --porcelain origin [0-9a-f]', false, 0],
  ['tag push whose confirmation is lost', 'success', 'push --porcelain origin [0-9a-f]', true, 0],
  ['tag removal whose confirmation is lost', 'ci-failure', 'push --porcelain --force-with-lease', true, 1],
]) {
  test(`a ${name} is repeated safely`, async t => {
    const f = fixture(t, { scenario })
    const git = execFileSync('bash', ['-c', 'command -v git'], { env: { ...f.env, PATH: process.env.PATH }, encoding: 'utf8' }).trim()
    const marker = join(f.remote, '..', 'dropped')
    const shim = join(f.remote, '..', 'bin', 'git')
    writeFileSync(shim, `#!/usr/bin/env bash
if [[ "$*" =~ ${match.replaceAll(' ', '\\ ')} && ! -e '${marker}' ]]; then
  touch '${marker}'
  ${arrives ? `'${git}' "$@" >/dev/null 2>&1` : ':'}
  echo 'fatal: unable to access: Could not resolve host: github.com' >&2
  exit 128
fi
exec '${git}' "$@"
`, { mode: 0o755 })
    const result = await f.release()
    assert.equal(result.code, code, result.output)
    assert.ok(existsSync(marker))
    assert.match(result.output, /Connection problem, retrying/)
    assert.equal(Boolean(f.git('ls-remote', '--refs', 'origin', `refs/tags/${f.tag}`)), code === 0)
  })
}

test('a push URL for another repository is rejected before remote access', async t => {
  const f = fixture(t)
  f.git('switch', '-c', 'feature-work')
  f.git('config', 'remote.origin.pushurl', 'git@github.com:example/another-repository.git')
  const result = await f.release()
  assert.equal(result.code, 1, result.output)
  assert.match(result.output, /different push destination/)
  assert.equal(f.git('branch', '--show-current'), 'feature-work')
  assert.equal(f.readState().calls.length, 0)
})
