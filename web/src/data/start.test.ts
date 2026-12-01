import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Paths, type IssueStartOptions, type IssueStartRequest, type Project, type RepoIssues } from '../contract.gen';
import { createStartClient, defaultChoice, modesOf, reconcile, startFolders, startKey, startRequest, withTool, type StartAnswer, type StartClient } from './start';
import { phaseLine, StartState, type StartPhase } from './start.svelte';
import * as words from './words';
import { START_LATE_PREVIEW, startButton, startHeld, startLate, startOpened, startPreview, startWaits, startWaitsTag, toolName, worktreeLabel } from './words';

type Call = { url: string; init?: RequestInit };

/** A fetch that records each call and answers with the next of answers (status, body, headers). */
function recorder(...answers: ([number, string, Record<string, string>?] | 'down')[]) {
  const calls: Call[] = [];
  const fetchFn = ((url: string, init?: RequestInit) => {
    calls.push({ url, init });
    const a = answers.shift() ?? 'down';
    if (a === 'down') return Promise.reject(new TypeError('network'));
    return Promise.resolve(new Response(a[1], { status: a[0], headers: a[2] }));
  }) as typeof fetch;
  return { calls, fetchFn };
}

const project = (id: string, name: string, key: string): Project =>
  ({ id, name, path: `~/projects/${name}`, issuesKey: key, repo: '', repoForge: '', repoHost: '', parentId: '', area: '', counts: { working: 0, needsYou: 0, inReview: 0, stale: 0 }, openIssues: { known: false, open: 0 } }) as Project;

const KEY = 'github|github.com|example-org/harbor';
const repo: RepoIssues = { forge: 'github', host: 'github.com', repo: 'example-org/harbor', key: KEY, state: 'ok', open: 3, issues: [], pinned: [] };
const OPTS: IssueStartOptions = {
  terminals: ['agterm', 'tmux', 'copy'],
  tools: [
    { tool: 'claude', modes: ['default', 'plan'] },
    { tool: 'codex', modes: ['default'] },
  ],
};
const REQ: IssueStartRequest = { forge: 'github', host: 'github.com', repo: 'example-org/harbor', key: KEY, number: 145, projectId: 'p_site00000001', tool: 'claude', mode: 'default', worktree: true, terminal: 'agterm' };
const CMD = "'claude' '--worktree' 'issue-145' 'Work on issue #145 of example-org/harbor.'";

describe('start choices', () => {
  const projects = [project('p1', 'harbor', KEY), project('p2', 'lumen-docs', 'github|github.com|example-org/lumen-docs'), project('p3', 'harbor-web', KEY), project('p4', 'loose', '')];

  it('offers as folders the projects whose issues key is the repository key, in board order', () => {
    expect(startFolders(KEY, projects).map((p) => p.id)).toEqual(['p1', 'p3']);
    expect(startFolders('github|github.com|example-org/lumen-docs', projects).map((p) => p.id)).toEqual(['p2']);
    expect(startFolders('', projects)).toEqual([]);
  });

  it('defaults to Claude Code, your setting, a worktree, the best terminal and the first folder', () => {
    expect(defaultChoice(OPTS, startFolders(KEY, projects))).toEqual({ projectId: 'p1', tool: 'claude', mode: 'default', worktree: true, terminal: 'agterm' });
  });

  it('defaults to the tool that is there when Claude Code is not, and to copy when no terminal is', () => {
    const codexOnly: IssueStartOptions = { terminals: ['copy'], tools: [{ tool: 'codex', modes: ['default'] }] };
    expect(defaultChoice(codexOnly, [projects[1]])).toEqual({ projectId: 'p2', tool: 'codex', mode: 'default', worktree: true, terminal: 'copy' });
  });

  it('has no choice without a tool or a folder', () => {
    expect(defaultChoice({ terminals: ['copy'], tools: [] }, [projects[0]])).toBeNull();
    expect(defaultChoice(OPTS, [])).toBeNull();
  });

  it('keeps the mode only when the new tool takes it', () => {
    const plan = { projectId: 'p1', tool: 'claude' as const, mode: 'plan' as const, worktree: true, terminal: 'agterm' as const };
    expect(modesOf(OPTS, 'codex')).toEqual(['default']);
    expect(withTool(plan, OPTS, 'codex')).toEqual({ ...plan, tool: 'codex', mode: 'default' });
    expect(withTool({ ...plan, mode: 'default' }, OPTS, 'claude').mode).toBe('default');
    expect(withTool(plan, OPTS, 'claude').mode).toBe('plan');
  });

  it('keeps a choice that is still there and gives the default for one that is gone (G8)', () => {
    const folders = startFolders(KEY, projects);
    const mine = { projectId: 'p3', tool: 'codex' as const, mode: 'default' as const, worktree: false, terminal: 'agterm' as const };
    expect(reconcile(null, OPTS, folders)).toEqual(defaultChoice(OPTS, folders));
    expect(reconcile(mine, OPTS, folders)).toEqual(mine);
    // p3 left the board: the first folder.
    expect(reconcile(mine, OPTS, folders.slice(0, 1))).toEqual({ ...mine, projectId: 'p1' });
    // Codex is gone: Claude Code, and its mode only when Claude Code takes it.
    const claudeOnly: IssueStartOptions = { terminals: ['tmux', 'copy'], tools: [{ tool: 'claude', modes: ['default'] }] };
    expect(reconcile(mine, claudeOnly, folders)).toEqual({ ...mine, tool: 'claude', terminal: 'tmux' });
    expect(reconcile({ ...mine, tool: 'claude', mode: 'plan' }, claudeOnly, folders)?.mode).toBe('default');
    // The terminal is never picked: always the best the server reports now.
    expect(reconcile({ ...mine, terminal: 'tmux' }, OPTS, folders)?.terminal).toBe('agterm');
    expect(reconcile(mine, { ...OPTS, tools: [] }, folders)).toBeNull();
    expect(reconcile(mine, OPTS, [])).toBeNull();
  });

  it('builds the request from ids and choices only', () => {
    const r = startRequest(repo, 145, { projectId: 'p_site00000001', tool: 'claude', mode: 'default', worktree: true, terminal: 'agterm' });
    expect(r).toEqual(REQ);
    expect(startRequest(repo, 145, { projectId: 'p1', tool: 'codex', mode: 'default', worktree: false, terminal: 'copy' })).toMatchObject({ tool: 'codex', worktree: false, terminal: 'copy' });
    expect(Object.keys(r).sort()).toEqual(['forge', 'host', 'key', 'mode', 'number', 'projectId', 'repo', 'terminal', 'tool', 'worktree']);
  });

  it('keys an issue by its list key and number', () => {
    expect(startKey(KEY, 145)).toBe(`${KEY}#145`);
  });
});

describe('createStartClient', () => {
  afterEach(() => vi.useRealTimers());

  it('gives up on a start that gets no answer within 20 seconds, and on an answer that never ends (G9)', async () => {
    vi.useFakeTimers();
    let signal: AbortSignal | undefined;
    const silent = ((_url: string, init?: RequestInit) => {
      signal = init?.signal ?? undefined;
      return new Promise<Response>(() => {});
    }) as typeof fetch;
    let got: StartAnswer | undefined;
    void createStartClient(silent).start(REQ).then((a) => (got = a));
    await vi.advanceTimersByTimeAsync(19_999);
    expect(got).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1);
    expect(got).toEqual({ ok: false, kind: 'late' });
    expect(signal?.aborted).toBe(true);
    // The headers came, the body never ends.
    const endless = (() => Promise.resolve(new Response(new ReadableStream({ start() {} }), { status: 200 }))) as typeof fetch;
    got = undefined;
    void createStartClient(endless).start(REQ).then((a) => (got = a));
    await vi.advanceTimersByTimeAsync(20_000);
    expect(got).toEqual({ ok: false, kind: 'late' });
  });

  it('answers in time as before, with nothing left to fire (G9)', async () => {
    vi.useFakeTimers();
    const r = recorder([200, JSON.stringify({ terminal: 'agterm', command: CMD, opened: 'new', note: '' })]);
    expect(await createStartClient(r.fetchFn).start(REQ)).toEqual({ ok: true, started: { terminal: 'agterm', command: CMD, opened: 'new', note: '' } });
    expect(vi.getTimerCount()).toBe(0);
  });
  it('reads the options with a GET', async () => {
    const r = recorder([200, JSON.stringify(OPTS)]);
    expect(await createStartClient(r.fetchFn).options()).toEqual({ ok: true, options: OPTS });
    expect(r.calls[0].url).toBe(Paths.issueStartOptions);
    expect(r.calls[0].init?.method ?? 'GET').toBe('GET');
  });

  it('says when the options cannot be read', async () => {
    expect(await createStartClient(recorder('down').fetchFn).options()).toEqual({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
    expect(await createStartClient(recorder([403, '']).fetchFn).options()).toEqual({ ok: false, kind: 'unauthorized' });
    expect(await createStartClient(recorder([500, '']).fetchFn).options()).toEqual({ ok: false, kind: 'failed', message: 'sitboard answered 500' });
    for (const body of ['{"terminals":"x"}', '{"terminals":["bash","copy"],"tools":[]}', '{"terminals":["copy"],"tools":[{"tool":"claude","modes":["bypassPermissions"]}]}'])
      expect(await createStartClient(recorder([200, body]).fetchFn).options()).toEqual({ ok: false, kind: 'failed', message: 'sitboard sent something unreadable' });
  });

  it('posts the request as JSON and answers what opened', async () => {
    const r = recorder([200, JSON.stringify({ terminal: 'agterm', command: CMD, opened: 'new', note: '' })]);
    expect(await createStartClient(r.fetchFn).start(REQ)).toEqual({ ok: true, started: { terminal: 'agterm', command: CMD, opened: 'new', note: '' } });
    expect(r.calls[0].url).toBe(Paths.issueStart);
    expect(r.calls[0].init?.method).toBe('POST');
    expect(JSON.parse(String(r.calls[0].init?.body))).toEqual(REQ);
  });

  const start = async (status: number, body: string, headers?: Record<string, string>): Promise<StartAnswer> => createStartClient(recorder([status, body, headers]).fetchFn).start(REQ);

  it('turns the hold into a wait of the seconds the server gives', async () => {
    expect(await start(429, 'a start was asked for a moment ago: wait a little', { 'Retry-After': '42' })).toEqual({ ok: false, kind: 'held', seconds: 42, why: 'recent' });
    expect(await start(429, 'another start is under way\n', { 'Retry-After': '5' })).toEqual({ ok: false, kind: 'held', seconds: 5, why: 'busy' });
    expect(await start(429, '')).toEqual({ ok: false, kind: 'held', seconds: 5, why: '' });
  });

  it('reads what a start opened and its note, and nothing else', async () => {
    const maybe = { terminal: 'agterm', command: CMD, opened: 'maybe', note: 'agterm did not answer: a new session may be open, waiting for Enter' };
    expect(await start(200, JSON.stringify({ ...maybe, extra: 1 }))).toEqual({ ok: true, started: maybe });
    const none = { terminal: 'copy', command: CMD, opened: 'none', note: 'no agterm window is open' };
    expect(await start(200, JSON.stringify(none))).toEqual({ ok: true, started: none });
    for (const bad of [{ ...maybe, opened: 'typed' }, { ...maybe, opened: undefined }, { ...maybe, note: 3 }, { ...maybe, note: undefined }])
      expect(await start(200, JSON.stringify(bad))).toEqual({ ok: false, kind: 'failed', message: 'sitboard sent something unreadable' });
  });

  it('reads an answer only as its request allows (G5)', async () => {
    const a = (terminal: string, opened: string) => JSON.stringify({ terminal, command: CMD, opened, note: '' });
    const unreadable = { ok: false, kind: 'failed', message: 'sitboard sent something unreadable' };
    for (const [t, o] of [['tmux', 'new'], ['agterm', 'none'], ['copy', 'new'], ['copy', 'maybe']]) expect(await start(200, a(t, o))).toEqual(unreadable);
    for (const [t, o] of [['copy', 'none'], ['agterm', 'new'], ['agterm', 'maybe']]) expect(await start(200, a(t, o))).toMatchObject({ ok: true });
    const preview = (body: string) => createStartClient(recorder([200, body]).fetchFn).start({ ...REQ, terminal: 'copy' });
    expect(await preview(a('agterm', 'new'))).toEqual(unreadable);
    expect(await preview(a('copy', 'none'))).toMatchObject({ ok: true });
  });

  it('takes only a one-line command and note with nothing unseen in them (G4)', async () => {
    const ok = { terminal: 'agterm', command: CMD, opened: 'new', note: '' };
    for (const bad of ['', '   ', `${CMD}\n'rm'`, `${CMD}\t`, `'claude' '\u202e'`, `'claude\u200b'`, `'claude' '\x1b[2J'`, `'claude'\u00a0'x'`, `'claude' 'a\\b'`])
      expect(await start(200, JSON.stringify({ ...ok, command: bad }))).toEqual({ ok: false, kind: 'failed', message: 'sitboard sent something unreadable' });
    for (const bad of ['line\nbreak', 'look \u202eereh'])
      expect(await start(200, JSON.stringify({ ...ok, note: bad }))).toEqual({ ok: false, kind: 'failed', message: 'sitboard sent something unreadable' });
    expect(await start(200, JSON.stringify({ ...ok, note: 'the new session is open but could not be shown in front' }))).toMatchObject({ ok: true });
  });
  it('takes a command of printable ASCII only, and a note by the Leftovers sheet\'s table of unshown characters (F2)', async () => {
    const ok = { terminal: 'agterm', command: CMD, opened: 'new', note: '' };
    const unreadable = { ok: false, kind: 'failed', message: 'sitboard sent something unreadable' };
    const table = JSON.parse(readFileSync(join(process.cwd(), '../internal/leftover/testdata/unshown.json'), 'utf8')) as Record<'rejected' | 'accepted', Record<string, string>>;
    const ch = (cp: string) => String.fromCodePoint(parseInt(cp, 16));
    for (const [cp, name] of Object.entries(table.rejected)) {
      expect(await start(200, JSON.stringify({ ...ok, command: ch(cp) })), `command U+${cp} ${name} alone`).toEqual(unreadable);
      expect(await start(200, JSON.stringify({ ...ok, command: `${CMD} ${ch(cp)}` })), `command U+${cp} ${name}`).toEqual(unreadable);
      expect(await start(200, JSON.stringify({ ...ok, note: `look ${ch(cp)} here` })), `note U+${cp} ${name}`).toEqual(unreadable);
    }
    for (const [cp, name] of Object.entries(table.accepted)) {
      // The command takes U+0020 to U+007E only (the backslash is refused), so of the accepted ones only the space and the tilde.
      const ascii = parseInt(cp, 16) >= 0x20 && parseInt(cp, 16) <= 0x7e;
      expect(await start(200, JSON.stringify({ ...ok, command: `${CMD} ${ch(cp)}x` })), `command U+${cp} ${name}`).toEqual(ascii ? { ok: true, started: { ...ok, command: `${CMD} ${ch(cp)}x` } } : unreadable);
      expect(await start(200, JSON.stringify({ ...ok, note: `look ${ch(cp)} here` })), `note U+${cp} ${name}`).toEqual({ ok: true, started: { ...ok, note: `look ${ch(cp)} here` } });
    }
    for (const bad of ['\u2800', '\u2800\u2800 \u2800', ' \u3164 ', `${CMD} 'caf\u00e9'`, `${CMD} '\u2801'`])
      expect(await start(200, JSON.stringify({ ...ok, command: bad })), JSON.stringify(bad)).toEqual(unreadable);
  });

  it('shows nothing of a 503 body: a terminal that made nothing answers 200 now', async () => {
    expect(await start(503, 'agterm not found')).toEqual({ ok: false, kind: 'failed', message: 'sitboard answered 503' });
  });

  it('names a refusal, and says when the page holds an old view', async () => {
    expect(await start(409, 'an agent is seen on this issue')).toEqual({ ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true });
    expect(await start(404, 'the issue is not listed')).toEqual({ ok: false, kind: 'refused', message: 'the issue is no longer listed', stale: true });
    expect(await start(404, 'unknown project')).toEqual({ ok: false, kind: 'refused', message: 'that folder is no longer on the board', stale: true });
    expect(await start(404, 'unknown repository')).toEqual({ ok: false, kind: 'refused', message: 'its repository is no longer on the board', stale: true });
    expect(await start(409, 'that folder is not a checkout of the repository')).toEqual({ ok: false, kind: 'refused', message: 'that folder is not a checkout of the repository', stale: true });
    expect(await start(409, 'claude is not on this machine')).toEqual({ ok: false, kind: 'refused', message: 'Claude Code is not on this machine', stale: true });
    expect(await start(409, 'the issue list changed')).toEqual({ ok: false, kind: 'refused', message: 'the issue list changed: it is read again', stale: true });
    expect(await start(409, 'the project changed: look again')).toEqual({ ok: false, kind: 'refused', message: 'that folder changed on the board: look again', stale: true });
    expect(await start(400, 'bad tool')).toEqual({ ok: false, kind: 'refused', message: 'sitboard did not accept this start', stale: false });
  });

  it('says when sitboard did not answer, lost the key, or failed', async () => {
    expect(await createStartClient(recorder('down').fetchFn).start(REQ)).toEqual({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
    expect(await start(401, '')).toEqual({ ok: false, kind: 'unauthorized' });
    expect(await start(500, 'could not start')).toEqual({ ok: false, kind: 'failed', message: 'sitboard could not start it' });
    expect(await start(200, '{"terminal":"agterm"}')).toEqual({ ok: false, kind: 'failed', message: 'sitboard sent something unreadable' });
  });
});

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

/** A start client whose answers the test hands out one by one. */
/** A client whose answers the test gives; previews (copy requests) answer CMD at once unless manual. */
function scripted(manual = false) {
  const sent: IssueStartRequest[] = [];
  const copies: IssueStartRequest[] = [];
  const answers: ReturnType<typeof deferred<StartAnswer>>[] = [];
  let optionReads = 0;
  const opt = deferred<Awaited<ReturnType<StartClient['options']>>>();
  const client: StartClient = {
    options: () => {
      optionReads++;
      return opt.promise;
    },
    start: (req) => {
      if (!manual && req.terminal === 'copy') {
        copies.push(req);
        return Promise.resolve({ ok: true, started: { terminal: 'copy', command: CMD, opened: 'none', note: '' } });
      }
      sent.push(req);
      const d = deferred<StartAnswer>();
      answers.push(d);
      return d.promise;
    },
  };
  return { client, sent, copies, answers, opt, reads: () => optionReads };
}

describe('StartState', () => {
  const key = startKey(KEY, 145);

  it("keeps each issue's choices until its result or the choices are closed (G8)", () => {
    const st = new StartState(() => scripted().client);
    const mine = { projectId: 'p3', tool: 'codex' as const, mode: 'default' as const, worktree: false, terminal: 'agterm' as const };
    expect(st.draft(key)).toBeUndefined();
    st.setDraft(key, mine);
    expect(st.draft(key)).toEqual(mine);
    expect(st.draft(startKey(KEY, 146))).toBeUndefined();
    st.dismiss(key);
    expect(st.draft(key)).toBeUndefined();
  });

  it('reads the options once while a read is out', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    expect(s.optionsStatus).toBe('idle');
    const a = s.loadOptions();
    const b = s.loadOptions();
    expect(s.optionsStatus).toBe('loading');
    c.opt.resolve({ ok: true, options: OPTS });
    await Promise.all([a, b]);
    expect(c.reads()).toBe(1);
    expect(s.optionsStatus).toBe('ready');
    expect(s.options).toEqual(OPTS);
  });

  it('keeps why the options could not be read', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    c.opt.resolve({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
    await s.loadOptions();
    expect(s.optionsStatus).toBe('failed');
    expect(s.optionsError).toBe('sitboard did not answer');
  });

  it('shows a start in flight and sends it once however often it is pressed', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const first = s.start(key, REQ, '~/projects/harbor');
    expect(s.phase(key)).toEqual({ phase: 'sending', req: REQ, line: CMD, folder: '~/projects/harbor' });
    expect(await s.start(key, REQ, '~/projects/harbor')).toBeNull();
    expect(c.sent).toHaveLength(1);
    c.answers[0].resolve({ ok: true, started: { terminal: 'agterm', command: CMD, opened: 'new', note: '' } });
    expect(await first).toEqual({ phase: 'started', terminal: 'agterm', tool: 'claude', number: 145, command: CMD, folder: '~/projects/harbor', opened: 'new', note: '' });
    expect(s.phase(key)?.phase).toBe('started');
  });

  it('says a session may be open, and sends nothing again, when a start gets no answer in time (G9)', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    c.answers[0].resolve({ ok: false, kind: 'late' });
    expect(await p).toEqual({ phase: 'started', terminal: 'agterm', tool: 'claude', number: 145, command: CMD, folder: '~/projects/harbor', opened: 'maybe', note: startLate('agterm') });
    expect(startLate('agterm')).toBe('sitboard did not answer within 20 seconds: look in agterm before you start again');
    expect(c.sent).toHaveLength(1);
  });

  it('says a preview got no answer in time (G9)', async () => {
    const c = scripted(true);
    const s = new StartState(() => c.client);
    const p = s.preview(REQ);
    c.answers[0].resolve({ ok: false, kind: 'late' });
    await p;
    expect(s.previewFailed(REQ)).toBe(START_LATE_PREVIEW);
    expect(START_LATE_PREVIEW).toBe('sitboard did not answer within 20 seconds');
  });

  it('answers the command to copy when the start asked for copy', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    expect(await s.start(key, { ...REQ, terminal: 'copy' }, '~/projects/harbor')).toEqual({ phase: 'copy', command: CMD, folder: '~/projects/harbor', why: '' });
    expect(c.sent).toHaveLength(0);
    expect(c.copies).toHaveLength(1);
  });

  it('says the terminal could not open when a start asked for one answers copy', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const p = s.start(key, { ...REQ, terminal: 'tmux' }, '~/projects/harbor');
    c.answers[0].resolve({ ok: true, started: { terminal: 'copy', command: CMD, opened: 'none', note: '' } });
    expect(await p).toEqual({ phase: 'copy', command: CMD, folder: '~/projects/harbor', why: 'tmux could not open a session now' });
    expect(c.sent).toHaveLength(1);
  });

  it("gives the server's note as why a terminal made nothing", async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    c.answers[0].resolve({ ok: true, started: { terminal: 'copy', command: CMD, opened: 'none', note: 'no agterm window is open' } });
    expect(await p).toEqual({ phase: 'copy', command: CMD, folder: '~/projects/harbor', why: 'no agterm window is open' });
    expect(c.sent).toHaveLength(1);
  });

  it('keeps a session that may be open, and its note', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    const note = 'agterm did not answer: a new session may be open, waiting for Enter';
    c.answers[0].resolve({ ok: true, started: { terminal: 'agterm', command: CMD, opened: 'maybe', note } });
    expect(await p).toEqual({ phase: 'started', terminal: 'agterm', tool: 'claude', number: 145, command: CMD, folder: '~/projects/harbor', opened: 'maybe', note });
  });

  it('holds a start until the server says it may go, without sending', async () => {
    let now = 1_000_000;
    const c = scripted();
    const s = new StartState(() => c.client, () => now);
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    c.answers[0].resolve({ ok: false, kind: 'held', seconds: 42, why: 'recent' });
    expect(await p).toEqual({ phase: 'held', until: 1_042_000, seconds: 42, why: 'recent' });
    now = 1_041_001;
    expect(await s.start(key, REQ, '~/projects/harbor')).toEqual({ phase: 'held', until: 1_042_000, seconds: 1, why: 'recent' });
    expect(c.sent).toHaveLength(1);
    now = 1_042_000;
    void s.start(key, REQ, '~/projects/harbor');
    expect(c.sent).toHaveLength(2);
  });

  it('keeps a refusal and whether the list is old, a failure, and a lost key', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const a = s.start(key, REQ, '~/projects/harbor');
    c.answers[0].resolve({ ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true });
    expect(await a).toEqual({ phase: 'refused', message: 'an agent is on this issue now', stale: true });
    const b = s.start(key, REQ, '~/projects/harbor');
    c.answers[1].resolve({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
    expect(await b).toEqual({ phase: 'failed', message: 'sitboard did not answer' });
    const d = s.start(key, REQ, '~/projects/harbor');
    c.answers[2].resolve({ ok: false, kind: 'unauthorized' });
    expect(await d).toEqual({ phase: 'unauthorized' });
  });

  it('previews the command with a copy request, once per choice, and keeps only commands', async () => {
    const c = scripted(true);
    const s = new StartState(() => c.client);
    const a = s.preview(REQ);
    void s.preview({ ...REQ, terminal: 'tmux' }); // the same command: one request
    expect(c.sent).toEqual([{ ...REQ, terminal: 'copy' }]);
    expect(s.previewOf(REQ)).toBeUndefined();
    c.answers[0].resolve({ ok: true, started: { terminal: 'copy', command: CMD, opened: 'none', note: '' } });
    await a;
    expect(s.previewOf({ ...REQ, terminal: 'agterm' })).toBe(CMD);
    await s.preview(REQ);
    expect(c.sent).toHaveLength(1);
    const b = s.preview({ ...REQ, mode: 'plan' });
    c.answers[1].resolve({ ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true });
    await b;
    expect(s.previewOf({ ...REQ, mode: 'plan' })).toBeUndefined();
    // The refusal is the issue's feedback, as a start's is (F3); Try again clears it.
    expect([...s.issues]).toEqual([[startKey(REQ.key, REQ.number), { phase: 'refused', message: 'an agent is on this issue now', stale: true, preview: true }]]);
    void s.retryPreview({ ...REQ, mode: 'plan' });
    expect(s.issues.size).toBe(0);
    // A start's own refusal stays when a preview is asked again.
    const refused = { phase: 'refused' as const, message: 'sitboard did not accept this start', stale: false };
    s.issues.set(startKey(REQ.key, REQ.number), refused);
    void s.retryPreview({ ...REQ, mode: 'plan' });
    expect(s.phase(startKey(REQ.key, REQ.number))).toEqual(refused);
  });

  it("gives the preview's note as why when a copy is shown (no launcher, --no-state)", async () => {
    const c = scripted(true);
    const s = new StartState(() => c.client);
    const p = s.preview(REQ);
    const note = 'sitboard runs with --no-state: it writes no start ticket';
    c.answers[0].resolve({ ok: true, started: { terminal: 'copy', command: CMD, opened: 'none', note } });
    await p;
    expect(await s.start(key, { ...REQ, terminal: 'copy' }, '~/projects/harbor')).toEqual({ phase: 'copy', command: CMD, folder: '~/projects/harbor', why: note });
  });

  it('sends a start only for a choice whose command the server previewed (G2)', async () => {
    const c = scripted(true);
    const s = new StartState(() => c.client);
    expect(await s.start(key, REQ, '~/projects/harbor')).toBeNull();
    expect(await s.start(key, { ...REQ, terminal: 'copy' }, '~/projects/harbor')).toBeNull();
    const p = s.preview(REQ);
    c.answers[0].resolve({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
    await p;
    expect(await s.start(key, REQ, '~/projects/harbor')).toBeNull();
    expect(c.sent).toHaveLength(1);
  });

  it('keeps the approved line while a start is out, and flags an answer with another command (G3)', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    expect(s.phase(key)).toEqual({ phase: 'sending', req: REQ, line: CMD, folder: '~/projects/harbor' });
    c.answers[0].resolve({ ok: true, started: { terminal: 'agterm', command: "'claude' 'other'", opened: 'new', note: '' } });
    expect(await p).toMatchObject({ phase: 'started', command: "'claude' 'other'", differs: true });
    const q = s.start(key, { ...REQ, terminal: 'tmux' }, '~/projects/harbor');
    c.answers[1].resolve({ ok: true, started: { terminal: 'copy', command: "'claude' 'other'", opened: 'none', note: '' } });
    expect(await q).toMatchObject({ phase: 'copy', differs: true });
  });

  it('shows a failed preview, retries it, and reads the list and options again on a stale refusal (G6)', async () => {
    const c = scripted(true);
    const s = new StartState(() => c.client);
    let stale = 0;
    s.onstale = () => stale++;
    const p = s.preview(REQ);
    c.answers[0].resolve({ ok: false, kind: 'refused', message: 'the issue list changed: it is read again', stale: true });
    await p;
    expect(s.previewFailed(REQ)).toBe('the issue list changed: it is read again');
    expect(stale).toBe(1);
    expect(c.reads()).toBe(1);
    await s.preview(REQ); // a failure is not asked again by itself
    expect(c.sent).toHaveLength(1);
    const r = s.retryPreview(REQ);
    expect(s.previewFailed(REQ)).toBeUndefined();
    c.answers[1].resolve({ ok: true, started: { terminal: 'copy', command: CMD, opened: 'none', note: '' } });
    await r;
    expect(s.previewOf(REQ)).toBe(CMD);
    const q = s.start(key, REQ, '~/projects/harbor');
    c.answers[2].resolve({ ok: false, kind: 'refused', message: 'that folder is not a checkout of the repository', stale: true });
    await q;
    expect(stale).toBe(2);
  });

  it('hands a lost key from the options, a preview or a start to the page, and drops what it keeps (G11)', async () => {
    for (const where of ['options', 'preview', 'start'] as const) {
      const c = scripted(where === 'preview');
      const s = new StartState(() => c.client);
      let lost = 0;
      s.onlost = () => lost++;
      const first = s.loadOptions();
      c.opt.resolve({ ok: true, options: OPTS });
      await first;
      s.setDraft(key, { projectId: 'p3', tool: 'codex', mode: 'default', worktree: false, terminal: 'agterm' });
      if (where === 'options') {
        // A second read, its answer given by hand.
        const again = deferred<Awaited<ReturnType<StartClient['options']>>>();
        c.client.options = () => again.promise;
        const p = s.loadOptions();
        again.resolve({ ok: false, kind: 'unauthorized' });
        await p;
      } else if (where === 'preview') {
        const plan = { ...REQ, mode: 'plan' as const };
        const failed = s.preview(plan);
        c.answers[0].resolve({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
        await failed;
        expect(s.previewFailed(plan)).toBe('sitboard did not answer');
        const p = s.preview(REQ);
        c.answers[1].resolve({ ok: false, kind: 'unauthorized' });
        await p;
        expect(s.previewFailed(plan)).toBeUndefined();
        expect(s.previewFailed(REQ)).toBeUndefined();
      } else {
        await s.preview(REQ);
        expect(s.previewOf(REQ)).toBe(CMD);
        const p = s.start(key, REQ, '~/projects/harbor');
        c.answers[0].resolve({ ok: false, kind: 'unauthorized' });
        await p;
        expect(s.previewOf(REQ)).toBeUndefined();
      }
      expect([where, lost]).toEqual([where, 1]);
      expect(s.options).toBeNull();
      expect(s.optionsStatus).toBe('unauthorized');
      expect(s.draft(key)).toBeUndefined();
      expect(s.phase(key)).toBeUndefined();
    }
  });

  it('drops every answer that was out when the key was lost: nothing shown, nothing read again, nothing held back (F11)', async () => {
    const started: StartAnswer = { ok: true, started: { terminal: 'agterm', command: CMD, opened: 'new', note: '' } };
    const stale: StartAnswer = { ok: false, kind: 'refused', message: 'an agent is on this issue now', stale: true };
    for (const answer of [started, stale]) {
      // The options.
      let c = scripted();
      let s = new StartState(() => c.client);
      let stales = 0;
      s.onstale = () => stales++;
      const read = s.loadOptions();
      s.lose();
      expect(s.options).toBeNull();
      expect(s.optionsStatus).toBe('unauthorized');
      // Read again after the loss: a new read, not the dropped one.
      const again = deferred<Awaited<ReturnType<StartClient['options']>>>();
      c.client.options = () => again.promise;
      const next = s.loadOptions();
      expect(next).not.toBe(read);
      c.opt.resolve({ ok: true, options: OPTS });
      await read;
      expect(s.options).toBeNull();
      expect(s.loadOptions()).toBe(next); // the dropped read's end does not end the new one
      again.resolve({ ok: true, options: { ...OPTS, terminals: ['tmux'] } });
      await next;
      expect(s.options).toEqual({ ...OPTS, terminals: ['tmux'] });

      // A preview.
      c = scripted(true);
      s = new StartState(() => c.client);
      s.onstale = () => stales++;
      const shown = s.preview(REQ);
      s.lose();
      c.answers[0].resolve(answer.ok ? { ok: true, started: { terminal: 'copy', command: CMD, opened: 'none', note: '' } } : answer);
      await shown;
      expect(s.previewOf(REQ)).toBeUndefined();
      expect(s.previewFailed(REQ)).toBeUndefined();
      void s.preview(REQ); // asked again: no longer counted as out
      expect(c.answers).toHaveLength(2);

      // A start.
      c = scripted();
      s = new StartState(() => c.client);
      s.onstale = () => stales++;
      await s.preview(REQ);
      const sent = s.start(key, REQ, '~/projects/harbor');
      expect(s.phase(key)?.phase).toBe('sending');
      s.lose();
      expect(s.phase(key)?.phase).toBe('sending'); // out still: a second click sends nothing
      c.answers[0].resolve(answer);
      expect(await sent).toBeNull();
      expect(s.phase(key)).toBeUndefined();
      expect([...s.issues.keys()]).toEqual([]);
      await s.preview(REQ);
      void s.start(key, REQ, '~/projects/harbor'); // no longer out: the issue can start again
      expect(c.sent).toHaveLength(2);
      expect(stales).toBe(0);
    }
  });

  it('ends a hold when its wait is over: Open again, the held words gone (G10)', async () => {
    const timers: { ms: number; fn: () => void }[] = [];
    const c = scripted();
    let now = 1_000_000;
    const s = new StartState(() => c.client, () => now, (ms, fn) => void timers.push({ ms, fn }));
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    expect(s.held(key)).toBe(false);
    c.answers[0].resolve({ ok: false, kind: 'held', seconds: 42, why: 'recent' });
    await p;
    expect(s.held(key)).toBe(true);
    expect(timers.map((t) => t.ms)).toEqual([42_000]);
    timers[0].fn();
    expect(s.held(key)).toBe(false);
    expect(s.phase(key)).toBeUndefined();
    // A wait that ends late: the clock passed it before its timer fired, and a new hold came meanwhile.
    const second = s.start(key, REQ, '~/projects/harbor');
    c.answers[1].resolve({ ok: false, kind: 'held', seconds: 42, why: 'recent' });
    await second;
    now = 1_042_000;
    const third = s.start(key, REQ, '~/projects/harbor');
    c.answers[2].resolve({ ok: false, kind: 'held', seconds: 5, why: 'busy' });
    await third;
    timers[1].fn(); // the second hold's timer, late: the third hold stays
    expect(s.held(key)).toBe(true);
    expect(s.phase(key)).toEqual({ phase: 'held', until: 1_047_000, seconds: 5, why: 'busy' });
    timers[2].fn();
    expect(s.held(key)).toBe(false);
  });

  it('says a hold that outlives its shown words, with the seconds that remain (F10)', async () => {
    const timers: { ms: number; fn: () => void }[] = [];
    const c = scripted();
    let now = 1_000_000;
    const s = new StartState(() => c.client, () => now, (ms, fn) => void timers.push({ ms, fn }));
    expect(s.holdNow(key)).toBeUndefined();
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    c.answers[0].resolve({ ok: false, kind: 'held', seconds: 42, why: 'recent' });
    await p;
    s.dismiss(key); // Cancel: the shown words go, the hold stays
    expect(s.phase(key)).toBeUndefined();
    now += 12_500;
    expect(s.holdNow(key)).toEqual({ phase: 'held', until: 1_042_000, seconds: 30, why: 'recent' });
    now = 1_041_200;
    expect(s.holdNow(key)?.seconds).toBe(1);
    now = 1_042_500; // past the wait, its timer not fired yet: never "0 seconds"
    expect(s.holdNow(key)?.seconds).toBe(1);
    timers[0].fn();
    expect(s.holdNow(key)).toBeUndefined();
  });

  it('says why and for how long the server holds a start (G10)', () => {
    // Until the owner's Enter in the new session no agent runs: the second click is told a start was asked for (F9).
    expect(startHeld('recent', 42)).toBe('A start was asked for a moment ago: sitboard takes the next one in 42 seconds.');
    expect(startHeld('recent', 1)).toBe('A start was asked for a moment ago: sitboard takes the next one in 1 second.');
    expect(startHeld('busy', 5)).toBe('Another start is under way: sitboard takes the next start in 5 seconds.');
    expect(startHeld('', 1)).toBe('sitboard holds starts for a moment: it takes the next start in 1 second.');
  });

  it('keeps a start in flight and its hold when the choices are dismissed (G1)', async () => {
    let now = 1_000_000;
    const c = scripted();
    const s = new StartState(() => c.client, () => now);
    await s.preview(REQ);
    const first = s.start(key, REQ, '~/projects/harbor');
    s.dismiss(key);
    expect(s.phase(key)).toEqual({ phase: 'sending', req: REQ, line: CMD, folder: '~/projects/harbor' });
    expect(await s.start(key, REQ, '~/projects/harbor')).toBeNull();
    expect(c.sent).toHaveLength(1);
    c.answers[0].resolve({ ok: false, kind: 'held', seconds: 42, why: 'busy' });
    await first;
    s.dismiss(key);
    expect(s.phase(key)).toBeUndefined();
    expect(await s.start(key, REQ, '~/projects/harbor')).toEqual({ phase: 'held', until: 1_042_000, seconds: 42, why: 'busy' });
    expect(c.sent).toHaveLength(1);
    now = 1_042_000;
    void s.start(key, REQ, '~/projects/harbor');
    expect(c.sent).toHaveLength(2);
  });

  it('forgets an issue once dismissed', async () => {
    const c = scripted();
    const s = new StartState(() => c.client);
    await s.preview(REQ);
    const p = s.start(key, REQ, '~/projects/harbor');
    c.answers[0].resolve({ ok: true, started: { terminal: 'tmux', command: CMD, opened: 'new', note: '' } });
    await p;
    s.dismiss(key);
    expect(s.phase(key)).toBeUndefined();
  });
});

describe('start words', () => {
  it('never says an agent runs, was started or is working: until the Enter in the new session none does (F9)', () => {
    const said: string[] = [words.START_LINK, words.NO_TERMINAL, words.START_LATE_PREVIEW, words.START_DIFFERS_COPY, words.START_DIFFERS_OPEN, words.NO_START_TOOL, words.START_UNAUTHORIZED];
    for (const tool of ['claude', 'codex'] as const)
      for (const t of ['agterm', 'tmux'] as const)
        for (const o of ['new', 'maybe'] as const) said.push(startOpened(t, o), startWaits(tool, o), startWaitsTag(t, o), worktreeLabel(tool, 145), startLate(t), words.notReady(t));
    for (const t of ['agterm', 'tmux', 'copy'] as const) said.push(startButton(t), startPreview(t, '~/projects/harbor'));
    for (const why of ['busy', 'recent', ''] as const) said.push(startHeld(why, 3));
    said.push(words.startAfter('~/projects/harbor', 145), words.noTerminalText('', '~/projects/harbor'));
    const phases: StartPhase[] = [
      { phase: 'sending', req: REQ, line: CMD, folder: '~/projects/harbor' },
      { phase: 'started', terminal: 'agterm', tool: 'claude', number: 145, command: CMD, folder: '~/projects/harbor', opened: 'new', note: '' },
      { phase: 'copy', command: CMD, folder: '~/projects/harbor', why: '' },
      { phase: 'held', until: 0, seconds: 3, why: 'recent' },
      { phase: 'unauthorized' },
    ];
    said.push(...phases.map(phaseLine));
    for (const w of said) expect(w, w).not.toMatch(/agent\b.{0,12}\b(start(ed|s)?|runs?|running|work(s|ing)?)\b|\b(started|running|ran)\b.{0,6}\bagent/i);
  });
  it('names tools and buttons, and says the new session waits for Enter', () => {
    expect(toolName('claude')).toBe('Claude Code');
    expect(toolName('codex')).toBe('Codex');
    expect(startButton('agterm')).toBe('Open in agterm');
    expect(startButton('copy')).toBe('Show command');
    expect(startOpened('agterm', 'new')).toBe('A new agterm session is open:');
    expect(startOpened('tmux', 'maybe')).toBe('A new tmux window may be open:');
    expect(startWaits('claude', 'new')).toBe('it shows the command and waits for your Enter there to start Claude Code; Ctrl-C there cancels.');
    expect(startWaits('codex', 'maybe')).toBe('if so, it shows the command and waits for your Enter there to start Codex; Ctrl-C there cancels.');
    expect(startWaitsTag('agterm', 'new')).toBe('waits in agterm');
    expect(startWaitsTag('tmux', 'maybe')).toBe('may wait in tmux');
    expect(startPreview('agterm', '~/projects/harbor')).toBe('A new agterm session in ~/projects/harbor shows this and runs it on your Enter:');
    expect(startPreview('copy', '~/projects/harbor')).toBe('The command to run in ~/projects/harbor:');
  });

  it('names the worktree as the tool uses it: Claude Code reuses issue-N, Codex names its own', () => {
    expect(worktreeLabel('claude', 145)).toBe('the worktree issue-145 (the one from an earlier start, if it exists)');
    expect(worktreeLabel('codex', 145)).toBe('a worktree of its own: Codex names its worktree itself');
  });
});
