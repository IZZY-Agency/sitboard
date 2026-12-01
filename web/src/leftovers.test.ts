import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import App from './App.svelte';
import { card, project, snapshot } from './test/fixtures';
import { feedOf, recordActions, render, settle, text } from './test/render';
import type { Leftover, LeftoverPart, Leftovers, LeftoversSummary } from './contract.gen';
import type { CatchupClient, CatchupLoad } from './data/catchup';
import { branchHref, createLeftoversClient, generationOf, heldLine, leftoversLink, notSafeLine, prHref, readLeftovers, verdict, type LeftoversClient, type LeftoversLoad } from './data/leftovers';
import { clock } from './data/time';
import { LeftoversState } from './data/leftovers.svelte';

let r: ReturnType<typeof render> | null = null;
afterEach(() => {
  r?.destroy();
  r = null;
  vi.unstubAllGlobals();
});
beforeEach(() => localStorage.clear());

const P = 'p_000000000001';

function item(over: Partial<Leftover> = {}): Leftover {
  return {
    projectId: P,
    pullRequest: {
      forge: 'github' as const, host: 'github.com', repo: 'example-org/example-repo',
      number: 41,
      title: 'Retry the webhook',
      url: 'https://github.com/example-org/example-repo/pull/41',
      state: 'merged',
      checks: 'passing',
      review: 'approved',
      draft: false,
    },
    mergedAt: '2026-11-15T10:00:00Z',
    parts: [{ kind: 'branch', path: '', branch: 'fix-x', cardId: '', name: '', ignored: 0 }],
    waiting: false,
    ownSession: false,
    removeCommand: '',
    gitLines: [],
    ...over,
  };
}

const CMD = "~/'bin/sitboard' 'leftovers' 'remove' '--repo' ~/'projects/harbor' '--branch' 'fix-x' '--at' 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'";
const WT = "'git' '--git-dir' ~/'projects/harbor/.git' 'worktree' 'remove' ~/'projects/harbor/.worktrees/fix-x'";
const BR = "'git' '--git-dir' ~/'projects/harbor/.git' 'branch' '-D' 'fix-x'";
const wtPart = (ignored = 0): LeftoverPart => ({ kind: 'worktree', path: '~/projects/harbor/.worktrees/fix-x', branch: '', cardId: '', name: '', ignored });
const remotePart = (branch = 'fix-x'): LeftoverPart => ({ kind: 'remoteBranch', path: '', branch, cardId: '', name: '', ignored: 0 });
/** A row in the safe class: the remove command only. */
const safeRow = (over: Partial<Leftover> = {}) => item({ removeCommand: CMD, ...over });
/** A row outside it: why not, and plain git lines. */
const gitRow = (over: Partial<Leftover> = {}) => item({ parts: [wtPart(412), ...item().parts], notSafe: 'ignored', gitLines: [WT, BR], ...over });

/** A merged GitLab merge request, !5, as Leftovers lists it. */
function glItem(over: Partial<Leftover> = {}): Leftover {
  const host = 'gitlab.example.com';
  return item({
    pullRequest: { ...item().pullRequest, forge: 'gitlab', host, repo: 'example-group/example-project', number: 5, url: `https://${host}/example-group/example-project/-/merge_requests/5` },
    ...over,
  });
}

const ready = (items: Leftover[], over: Partial<Leftovers> = {}): Leftovers => ({ state: 'ready', asOf: '2026-11-17T10:00:00Z', items, held: [], partial: false, gitlabGenerations: {}, ...over });

describe('readLeftovers', () => {
  it('keeps what it can show and drops the rest', () => {
    const raw = {
      state: 'ready',
      asOf: '2026-11-17T10:00:00Z',
      partial: true,
      held: [{ reason: 'commits', count: 2 }, { reason: 'newReason', count: 1 }, { reason: 'stash', count: 0 }],
      items: [
        { ...item(), ownSession: true }, // not waiting: no session it waits for
        { ...item(), parts: [{ kind: 'somethingNew', path: 'x' }] }, // no part it knows
        { ...item(), pullRequest: { forge: 'github' as const, host: 'github.com', repo: 'r', number: 'x' } },
        { ...item(), pullRequest: { ...item().pullRequest, forge: 'gitlab' } }, // GitLab, on github.com
        { ...item(), pullRequest: { ...item().pullRequest, forge: 'bitbucket' } }, // a forge it does not know
        { ...item(), pullRequest: { ...item().pullRequest, host: 'ghe.example.com' } }, // another host
        { ...item(), waiting: true, ownSession: true, command: 'rm -rf ~', remoteCommand: 'x' }, // fields this page does not know are dropped
        null,
      ],
    };
    const l = readLeftovers(raw)!;
    expect(l.state).toBe('ready');
    expect(l.partial).toBe(true);
    expect(l.held).toEqual([{ reason: 'commits', count: 2 }]);
    expect(l.items).toHaveLength(2);
    expect(l.items[0].waiting).toBe(false);
    expect(l.items[0].ownSession).toBe(false);
    expect(l.items[1].waiting).toBe(true);
    expect(l.items[1].ownSession).toBe(true);
    expect(Object.keys(l.items[1])).not.toContain('command');
    expect(Object.keys(l.items[1])).not.toContain('remoteCommand');
  });
  it('keeps the lines to copy only in a shape that makes sense, and offers nothing otherwise', () => {
    const read = (it: unknown) => readLeftovers({ state: 'ready', items: [it], held: [] })!.items[0];
    const none = { removeCommand: '', gitLines: [] };
    // the three shapes the server sends
    expect(read(safeRow())).toMatchObject({ removeCommand: CMD, gitLines: [] });
    expect(read(safeRow()).notSafe).toBeUndefined();
    expect(read(gitRow())).toMatchObject({ removeCommand: '', notSafe: 'ignored', gitLines: [WT, BR] });
    expect(read(gitRow({ notSafe: 'noCommand', gitLines: [] }))).toMatchObject({ removeCommand: '', notSafe: 'noCommand', gitLines: [] });
    expect(read(item())).toMatchObject(none);
    // an older server without the fields: nothing to copy
    const old: Record<string, unknown> = { ...item() };
    delete old.removeCommand;
    delete old.gitLines;
    expect(read(old)).toMatchObject(none);
    // anything else: nothing to copy, and no reason either
    for (const odd of [
      safeRow({ notSafe: 'ignored' }), // a command and a reason
      safeRow({ gitLines: [BR] }), // a command and git lines
      gitRow({ notSafe: undefined }), // git lines without a reason
      gitRow({ notSafe: 'somethingNew' as Leftover['notSafe'] }), // a reason this page does not know
      gitRow({ gitLines: [WT, 7 as unknown as string] }), // a line that is not text
      gitRow({ gitLines: [WT, ''] }), // an empty line
      gitRow({ gitLines: 'x' as unknown as string[] }),
      gitRow({ gitLines: [WT, "'git' '--git-dir' ~/'h/.git' 'branch' '-D' 'a\nb'"] }), // a newline: a second command
      gitRow({ gitLines: [WT, `${BR}\u0007`] }), // a control character
      gitRow({ gitLines: [WT, `${BR}\u202e`] }), // a bidi override: what is shown is not what is run
      gitRow({ gitLines: [WT, `${BR}\u200b`] }), // an invisible character
      safeRow({ removeCommand: `${CMD}\r` }),
      safeRow({ removeCommand: 7 as unknown as string }),
      safeRow({ parts: [wtPart(), remotePart()] }), // a command on a row with no local branch
      gitRow({ parts: [remotePart()] }), // git lines on a row with no local branch
    ]) {
      const it = read(odd);
      expect(it).toMatchObject(none);
      expect(it.notSafe).toBeUndefined();
    }
  });
  it('drops a line with a character it would not show as it is: the same table of cases as the server', () => {
    const read = (it: unknown) => readLeftovers({ state: 'ready', items: [it], held: [] })!.items[0];
    const table = JSON.parse(readFileSync(join(process.cwd(), '../internal/leftover/testdata/unshown.json'), 'utf8')) as Record<'rejected' | 'accepted', Record<string, string>>;
    const ch = (cp: string) => String.fromCodePoint(parseInt(cp, 16));
    for (const [cp, name] of Object.entries(table.rejected)) {
      expect(read(gitRow({ gitLines: [WT, `${BR}${ch(cp)}`] })).gitLines, `U+${cp} ${name}`).toEqual([]);
      expect(read(safeRow({ removeCommand: `${CMD}${ch(cp)}` })).removeCommand, `U+${cp} ${name}`).toBe('');
    }
    for (const [cp, name] of Object.entries(table.accepted)) {
      expect(read(gitRow({ gitLines: [WT, `${BR}${ch(cp)}`] })).gitLines, `U+${cp} ${name}`).toEqual([WT, `${BR}${ch(cp)}`]);
    }
  });
  it('keeps a GitLab item on its own host, and drops one with no host or on github.com', () => {
    const l = readLeftovers({
      state: 'ready',
      asOf: '2026-11-17T10:00:00Z',
      partial: false,
      held: [],
      items: [
        glItem(),
        glItem({ pullRequest: { ...glItem().pullRequest, host: '' } }),
        glItem({ pullRequest: { ...glItem().pullRequest, host: 'github.com' } }),
        { ...glItem(), pullRequest: { ...glItem().pullRequest, host: 5 } },
      ],
    })!;
    expect(l.items).toHaveLength(1);
    expect(l.items[0].pullRequest).toMatchObject({ forge: 'gitlab', host: 'gitlab.example.com', number: 5 });
  });
  it('refuses a list in a state it does not know', () => {
    expect(readLeftovers({ state: 'later', items: [], held: [] })).toBeNull();
    expect(readLeftovers(null)).toBeNull();
  });
});

describe('the client', () => {
  it('reads 401 and 403 as a lost key, other failures as failed', async () => {
    for (const [status, kind] of [
      [401, 'unauthorized'],
      [403, 'unauthorized'],
      [500, 'failed'],
    ] as const) {
      const c = createLeftoversClient(async () => new Response('{}', { status }));
      expect(await c.load()).toMatchObject({ ok: false, kind });
    }
    const down = createLeftoversClient(async () => {
      throw new Error('down');
    });
    expect(await down.load()).toEqual({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
    const ok = createLeftoversClient(async () => new Response(JSON.stringify(ready([item()])), { status: 200 }));
    expect(await ok.load()).toMatchObject({ ok: true, leftovers: { state: 'ready' } });
  });
});

describe('words', () => {
  it('counts held-back work by reason', () => {
    expect(heldLine([])).toBe('');
    expect(
      heldLine([
        { reason: 'commits', count: 1 },
        { reason: 'changes', count: 2 },
      ]),
    ).toBe('3 not listed: 1 has commits after the merge, 2 have uncommitted changes.');
    expect(heldLine([{ reason: 'nested', count: 1 }])).toBe('1 not listed: 1 holds another checkout.');
    expect(heldLine([{ reason: 'nested', count: 2 }])).toBe('2 not listed: 2 hold another checkout.');
  });
  it('says in one line what sitboard checked, and promises nothing', () => {
    const wt: LeftoverPart = { kind: 'worktree', path: '~/projects/harbor/.worktrees/fix-x', branch: '', cardId: '', name: '', ignored: 0 };
    const ses: LeftoverPart = { kind: 'session', path: '', branch: '', cardId: 'claude:x', name: 'a', ignored: 0 };
    const remote: LeftoverPart = { kind: 'remoteBranch', path: '', branch: 'fix-x', cardId: '', name: '', ignored: 0 };
    // a worktree: its files and processes were checked
    expect(verdict(item({ parts: [wt, ...item().parts, remote] }))).toBe('merged · nothing uncommitted · not in use');
    expect(verdict(item({ parts: [wt, ses] }))).toBe('merged · nothing uncommitted · not in use');
    expect(verdict(item({ waiting: true, ownSession: true, parts: [ses, wt] }))).toBe('merged · nothing uncommitted · in use by its session');
    // the session in it is listed under another pull request; the one shown here sits elsewhere
    expect(verdict(item({ waiting: true, parts: [wt] }))).toBe('merged · nothing uncommitted · in use by a finished session');
    expect(verdict(item({ waiting: true, parts: [ses, wt] }))).toBe('merged · nothing uncommitted · in use by a finished session');
    // no worktree: only that the branch is not checked out
    expect(verdict(item())).toBe('merged · branch not checked out');
    expect(verdict(item({ parts: [...item().parts, remote] }))).toBe('merged · branch not checked out · branch still on GitHub');
    expect(verdict(item({ parts: [ses] }))).toBe('merged · finished');
    expect(verdict(item({ parts: [remote] }))).toBe('merged · branch still on GitHub');
    expect(verdict(item({ parts: [ses, remote] }))).toBe('merged · finished · branch still on GitHub');
    // the same words name GitLab for a merge request
    expect(verdict(glItem({ parts: [remote] }))).toBe('merged · branch still on GitLab');
  });
  it('words the status bar link: leftovers, held back, incomplete', () => {
    expect(leftoversLink({ items: 0, held: 0, partial: false })).toBe('');
    expect(leftoversLink({ items: 1, held: 0, partial: false })).toBe('1 leftover');
    expect(leftoversLink({ items: 2, held: 0, partial: false })).toBe('2 leftovers');
    expect(leftoversLink({ items: 0, held: 4, partial: false })).toBe('0 leftovers · 4 held');
    expect(leftoversLink({ items: 0, held: 0, partial: true })).toBe('0 leftovers · incomplete');
    expect(leftoversLink({ items: 3, held: 1, partial: true })).toBe('3 leftovers · 1 held · incomplete');
    // an older server's plain number, or nonsense: nothing to show
    expect(leftoversLink(2 as unknown as LeftoversSummary)).toBe('');
    expect(leftoversLink(undefined)).toBe('');
    expect(leftoversLink({ items: -1, held: 1.5, partial: 'yes' } as unknown as LeftoversSummary)).toBe('');
  });
  it('says in one line why a row has no remove command', () => {
    expect(notSafeLine(gitRow())).toBe('No remove command: its worktree holds 412 git-ignored entries.');
    expect(notSafeLine(gitRow({ parts: [wtPart(1), ...item().parts] }))).toBe('No remove command: its worktree holds 1 git-ignored entry.');
    expect(notSafeLine(gitRow({ notSafe: 'inUse' }))).toBe('No remove command: a session still sits in its worktree.');
    expect(notSafeLine(gitRow({ notSafe: 'noHead' }))).toBe('No remove command: no merged head is known for it.');
    expect(notSafeLine(gitRow({ notSafe: 'behind' }))).toBe('No remove command: its branch is behind the merged head.');
    expect(notSafeLine(gitRow({ notSafe: 'otherDisk' }))).toBe('No remove command: its worktree is on another disk than its repository.');
    expect(notSafeLine(gitRow({ notSafe: 'ignoreCase' }))).toBe('No remove command: its repository ignores case on a file system that tells cases apart.');
    expect(notSafeLine(gitRow({ notSafe: 'name' }))).toBe('No remove command: a branch name in its repository is not plain ASCII.');
    expect(notSafeLine(gitRow({ notSafe: 'hook' }))).toBe('No remove command: its repository runs a hook when a branch is deleted.');
    expect(notSafeLine(gitRow({ notSafe: 'namesake' }))).toBe('No remove command: another branch name in its repository differs from its own only in case.');
    expect(notSafeLine(gitRow({ notSafe: 'noCommand' }))).toBe('No remove command: sitboard cannot write its own command for it.');
    expect(notSafeLine(safeRow())).toBe('');
    expect(notSafeLine(item())).toBe('');
  });
  it('links a branch on the forge next to its pull request, every part of the name encoded', () => {
    const gh = 'https://github.com/example-org/example-repo/pull/41';
    expect(branchHref(gh, 'fix-x')).toBe('https://github.com/example-org/example-repo/tree/fix-x');
    expect(branchHref(gh, 'worker-a/fix x#1?')).toBe('https://github.com/example-org/example-repo/tree/worker-a/fix%20x%231%3F');
    expect(branchHref('https://gitlab.example.com/group/sub/repo/-/merge_requests/7', 'a/b')).toBe('https://gitlab.example.com/group/sub/repo/-/tree/a/b');
    for (const odd of ['', 'a//b', '/a', 'a/', '..', 'a/../b', '.', 'a/./b']) expect(branchHref(gh, odd)).toBe('');
    expect(branchHref('', 'fix-x')).toBe('');
    expect(branchHref('https://github.com/example-org/example-repo/issues/41', 'fix-x')).toBe('');
  });
  it('links a GitLab merge request only on a host the snapshot lists, at the address built for the row', () => {
    const hosts = ['gitlab.example.com'];
    expect(prHref(glItem(), hosts)).toBe('https://gitlab.example.com/example-group/example-project/-/merge_requests/5');
    expect(prHref(glItem())).toBe('');
    expect(prHref(glItem(), ['other.example.com'])).toBe('');
    expect(prHref(glItem({ pullRequest: { ...glItem().pullRequest, url: 'https://gitlab.example.com/other-group/other-project/-/merge_requests/5' } }), hosts)).toBe('');
    expect(prHref(glItem({ pullRequest: { ...glItem().pullRequest, url: 'https://gitlab.example.com/example-group/example-project/-/merge_requests/6' } }), hosts)).toBe('');
  });
  it('links only to a GitHub pull request', () => {
    expect(prHref(item())).toBe('https://github.com/example-org/example-repo/pull/41');
    expect(prHref(item({ pullRequest: { ...item().pullRequest, url: 'javascript:alert(1)' } }))).toBe('');
    // An address that is not the one for the row's own repository and number.
    expect(prHref(item({ pullRequest: { ...item().pullRequest, url: 'https://github.com/other-org/other-repo/pull/41' } }))).toBe('');
    expect(prHref(item({ pullRequest: { ...item().pullRequest, url: 'https://github.com/example-org/example-repo/pull/42' } }))).toBe('');
  });
});

function client(loads: LeftoversLoad[]) {
  let n = 0;
  const c: LeftoversClient = {
    async load() {
      n++;
      return loads.length > 1 ? loads.shift()! : loads[0];
    },
  };
  return { client: c, loads: () => n };
}

const summary = (s: number | Partial<LeftoversSummary>): LeftoversSummary => (typeof s === 'number' ? { items: s, held: 0, partial: false } : { items: 0, held: 0, partial: false, ...s });
const snap = (s: number | Partial<LeftoversSummary>) => snapshot([card({ id: 'claude:a' })], [project(P, 'harbor')], { leftovers: summary(s) });

function app(s: number | Partial<LeftoversSummary>, loads: LeftoversLoad[], catchup?: CatchupClient) {
  const f = feedOf({ conn: 'live', snapshot: snap(s) });
  const c = client(loads);
  r = render(App, { feed: f.feed, actions: recordActions().actions, leftovers: c.client, ...(catchup ? { catchup } : {}) });
  return { ...c, push: f.push };
}

const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector<T>(sel);
const link = () => [...document.querySelectorAll<HTMLButtonElement>('footer button')].find((b) => /leftover/.test(b.textContent ?? '')) ?? null;
const sheet = () => q('#leftovers-sheet');
async function open() {
  link()!.click();
  await settle();
  await settle();
}

describe('LeftoversState.forget', () => {
  it('drops the rows it refuses, and an answer still out, then loads again', async () => {
    const answers: ((l: LeftoversLoad) => void)[] = [];
    const lo = new LeftoversState(() => ({ load: () => new Promise<LeftoversLoad>((res) => answers.push(res)) }));
    const first = lo.refresh();
    answers[0]({ ok: true, leftovers: ready([item(), glItem()]) });
    await first;
    const late = lo.refresh(); // made before the login went
    const keep = (it: Leftover) => it.pullRequest.forge !== 'gitlab';
    lo.forget(keep);
    expect(lo.data!.items.map((it) => it.pullRequest.number)).toEqual([41]);
    expect(answers.length).toBe(3); // loaded again
    answers[1]({ ok: true, leftovers: ready([item(), glItem()]) });
    await late;
    expect(lo.data!.items.map((it) => it.pullRequest.number)).toEqual([41]);
    answers[2]({ ok: true, leftovers: ready([item()]) });
    await Promise.resolve();
    await Promise.resolve();
    expect(lo.status).toBe('ready');
    // With nothing out, nothing is loaded.
    lo.forget(keep);
    expect(answers.length).toBe(3);
  });
});

describe('a GitLab row', () => {
  // The generation the snapshot and the list carry for the sample site.
  const gens = { 'gitlab.example.com': 'run.0.1' };
  const gl = (hosts: string[]) => {
    const f = feedOf({ conn: 'live', snapshot: snapshot([card({ id: 'claude:a' })], [project(P, 'harbor')], { leftovers: summary(1), gitlabHosts: hosts, gitlabGenerations: gens }) });
    r = render(App, { feed: f.feed, actions: recordActions().actions, leftovers: client([{ ok: true, leftovers: ready([glItem({ parts: [...item().parts, { kind: 'remoteBranch', path: '', branch: 'fix-x', cardId: '', name: '', ignored: 0 }] })], { gitlabGenerations: gens }) }]).client });
  };
  it('names GitLab and the merge request with its !, and links it on a host the snapshot lists', async () => {
    gl(['gitlab.example.com']);
    await settle();
    await open();
    const a = sheet()!.querySelector<HTMLAnchorElement>('a.num')!;
    expect(a.href).toBe('https://gitlab.example.com/example-group/example-project/-/merge_requests/5');
    expect(text(a)).toContain('!5');
    expect(text(a)).toContain('on GitLab');
    expect(text(sheet())).toContain('branch fix-x (opens in a new tab) still on GitLab');
    expect(sheet()!.querySelector<HTMLAnchorElement>('a.br')!.href).toBe('https://gitlab.example.com/example-group/example-project/-/tree/fix-x');
    expect(text(sheet())).not.toContain('GitHub, opens');
    expect(text(sheet())).not.toContain('on GitHub');
  });
  it('shows no row for a host the snapshot does not list: a logged-out host leaves the sheet', async () => {
    gl([]);
    await settle();
    await open();
    expect(sheet()!.querySelector('a.num')).toBeNull();
    expect(text(sheet())).not.toContain('!5');
    expect(text(sheet())).not.toContain('example-project');
  });
  it('never brings back a row loaded before its host logged out, after another login and a failed refresh', async () => {
    vi.useFakeTimers();
    try {
      const glSnap = (hosts: string[]) => snapshot([card({ id: 'claude:a' })], [project(P, 'harbor')], { leftovers: summary(2), gitlabHosts: hosts, gitlabGenerations: gens });
      const f = feedOf({ conn: 'live', snapshot: glSnap(['gitlab.example.com']) });
      r = render(App, {
        feed: f.feed,
        actions: recordActions().actions,
        leftovers: client([
          { ok: true, leftovers: ready([item(), glItem({ parts: [{ kind: 'branch', path: '', branch: 'private-gl-branch', cardId: '', name: '', ignored: 0 }] })], { gitlabGenerations: gens }) },
          { ok: false, kind: 'failed', message: 'sitboard did not answer' },
        ]).client,
      });
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      expect(text(sheet())).toContain('private-gl-branch');
      f.push({ conn: 'live', snapshot: glSnap([]) }); // the login went
      await vi.advanceTimersByTimeAsync(10);
      expect(text(sheet())).not.toContain('private-gl-branch');
      f.push({ conn: 'live', snapshot: glSnap(['gitlab.example.com']) }); // another login
      await vi.advanceTimersByTimeAsync(10);
      expect(text(sheet())).not.toContain('private-gl-branch');
      await vi.advanceTimersByTimeAsync(60_000); // the refresh fails: the list as it was
      expect(text(sheet()!.querySelector('[role=alert]'))).toContain('as it was');
      expect(text(sheet())).toContain('#41');
      expect(text(sheet())).not.toContain('private-gl-branch');
      expect(text(sheet())).not.toContain('!5');
    } finally {
      vi.useRealTimers();
    }
  });
  it('links a row under a subfolder only when the listed entry names that subfolder', async () => {
    const sub = (hosts: string[]) => {
      const base = glItem();
      const it = glItem({ pullRequest: { ...base.pullRequest, repo: 'gitlab/example-group/example-project', url: 'https://gitlab.example.com/gitlab/example-group/example-project/-/merge_requests/5' } });
      const f = feedOf({ conn: 'live', snapshot: snapshot([card({ id: 'claude:a' })], [project(P, 'harbor')], { leftovers: summary(1), gitlabHosts: hosts, gitlabGenerations: gens }) });
      r = render(App, { feed: f.feed, actions: recordActions().actions, leftovers: client([{ ok: true, leftovers: ready([it], { gitlabGenerations: gens }) }]).client });
    };
    sub(['gitlab.example.com/gitlab']);
    await settle();
    await open();
    expect(sheet()!.querySelector<HTMLAnchorElement>('a.num')!.href).toBe('https://gitlab.example.com/gitlab/example-group/example-project/-/merge_requests/5');
    r!.destroy();
    r = null;
    // The same row, its host listed without the subfolder, still shows but a path outside the mount never links.
    sub(['gitlab.example.com/other']);
    await settle();
    await open();
    expect(sheet()!.querySelector('a.num')).toBeNull();
  });
});

describe('the status bar link', () => {
  it('is there only while there is a leftover, and loads nothing until opened', async () => {
    const c = app(0, [{ ok: true, leftovers: ready([]) }]);
    await settle();
    expect(link()).toBeNull();
    r!.destroy();
    const c2 = app(1, [{ ok: true, leftovers: ready([item()]) }]);
    await settle();
    expect(text(link())).toBe('1 leftover');
    expect(link()!.getAttribute('aria-expanded')).toBe('false');
    expect(c.loads() + c2.loads()).toBe(0);
  });

  it('stays when every candidate is held back or the look was incomplete, and the sheet says so', async () => {
    app({ held: 4 }, [{ ok: true, leftovers: ready([], { held: [{ reason: 'inUse', count: 3 }, { reason: 'nested', count: 1 }] }) }]);
    await settle();
    expect(text(link())).toBe('0 leftovers · 4 held');
    await open();
    expect(text(sheet())).toContain('Nothing to list.');
    expect(text(sheet())).not.toContain('Nothing left over.');
    expect(text(sheet())).toContain('Held back: 4 not listed: 3 are in use, 1 holds another checkout.');
    r!.destroy();
    app({ partial: true }, [{ ok: true, leftovers: ready([], { partial: true }) }]);
    await settle();
    expect(text(link())).toBe('0 leftovers · incomplete');
    await open();
    expect(text(sheet())).toContain('GitHub or GitLab may not have given every pull or merge request');
  });

  it('goes with the sheet when the next look has nothing to say', async () => {
    const c = app({ held: 1 }, [{ ok: true, leftovers: ready([], { held: [{ reason: 'commits', count: 1 }] }) }]);
    await settle();
    await open();
    expect(sheet()).not.toBeNull();
    c.push({ conn: 'live', snapshot: snap(0) });
    await settle();
    expect(sheet()).toBeNull();
    expect(link()).toBeNull();
  });

  it('is off while the page is older than the server', async () => {
    const c = app(1, [{ ok: true, leftovers: ready([item()]) }]);
    await settle();
    await open();
    expect(sheet()).not.toBeNull();
    c.push({ conn: 'outdated', snapshot: snap(1) });
    await settle();
    expect(sheet()).toBeNull();
    expect(link()).toBeNull();
  });
});

describe('the sheet', () => {
  it('opens as a dialog with its title focused, and Escape gives focus back', async () => {
    const c = app(1, [{ ok: true, leftovers: ready([item()]) }]);
    await settle();
    await open();
    expect(sheet()!.getAttribute('role')).toBe('dialog');
    expect(link()!.getAttribute('aria-expanded')).toBe('true');
    expect(link()!.getAttribute('aria-controls')).toBe('leftovers-sheet');
    expect(document.activeElement?.id).toBe('leftovers-sheet-title');
    expect(c.loads()).toBe(1);
    expect(text(sheet()!.querySelector('h3'))).toContain('harbor');
    expect(text(sheet()!.querySelector('.verdict'))).toBe('merged · branch not checked out');
    expect(sheet()!.querySelector<HTMLAnchorElement>('a.num')!.href).toBe('https://github.com/example-org/example-repo/pull/41');
    sheet()!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await settle();
    expect(sheet()).toBeNull();
    expect(document.activeElement).toBe(link());
  });

  it('closes when focus leaves it', async () => {
    app(1, [{ ok: true, leftovers: ready([item()]) }]);
    await settle();
    await open();
    const outside = document.querySelector<HTMLButtonElement>('nav[aria-label="View"] button')!;
    sheet()!.dispatchEvent(new FocusEvent('focusout', { relatedTarget: outside, bubbles: true }));
    await settle();
    expect(sheet()).toBeNull();
  });

  it('closes when focus leaves the sheet and its trigger, from either: Shift+Tab twice', async () => {
    app(1, [{ ok: true, leftovers: ready([item()]) }]);
    await settle();
    await open();
    const outside = document.querySelector<HTMLButtonElement>('nav[aria-label="View"] button')!;
    // the first Shift+Tab: sheet to trigger, which stays
    sheet()!.dispatchEvent(new FocusEvent('focusout', { relatedTarget: link(), bubbles: true }));
    await settle();
    expect(sheet()).not.toBeNull();
    // the second: from the trigger out
    link()!.dispatchEvent(new FocusEvent('focusout', { relatedTarget: outside, bubbles: true }));
    await settle();
    expect(sheet()).toBeNull();
  });

  it('focuses its title every time it is opened, also when it is opened again while going away', async () => {
    app(1, [{ ok: true, leftovers: ready([item()]) }]);
    await settle();
    await open();
    sheet()!.querySelector<HTMLButtonElement>('button.close')!.focus();
    expect(document.activeElement?.id).not.toBe('leftovers-sheet-title');
    link()!.click(); // closes
    link()!.click(); // opens again before the first has settled
    await settle();
    await settle();
    expect(sheet()).not.toBeNull();
    expect(document.activeElement?.id).toBe('leftovers-sheet-title');
  });

  it('keeps its list when a refresh fails, and drops everything when the key is lost', async () => {
    vi.useFakeTimers();
    try {
      app(1, [
        { ok: true, leftovers: ready([item()]) },
        { ok: false, kind: 'failed', message: 'sitboard did not answer' },
        { ok: true, leftovers: ready([item()]) },
        { ok: false, kind: 'unauthorized' },
      ]);
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      expect(text(sheet())).toContain('#41');
      const at = clock('2026-11-17T10:00:00Z');
      expect(text(sheet()!.querySelector('.asof'))).toBe(`checked ${at}`);
      await vi.advanceTimersByTimeAsync(60_000); // the refresh fails
      expect(text(sheet()!.querySelector('[role=alert]'))).toContain('as it was');
      expect(text(sheet())).toContain('#41'); // the list stays
      expect(text(sheet()!.querySelector('.verdict'))).toBe('merged · branch not checked out');
      expect(text(sheet()!.querySelector('.asof'))).toBe(`checked ${at}, could not refresh`);
      await vi.advanceTimersByTimeAsync(60_000); // it loads again
      expect(sheet()!.querySelector('[role=alert]')).toBeNull();
      expect(text(sheet()!.querySelector('.asof'))).toBe(`checked ${at}`);
      expect(text(sheet())).toContain('#41');
      await vi.advanceTimersByTimeAsync(60_000); // the key is lost
      expect(text(sheet()!.querySelector('[role=alert]'))).toContain('lost its key');
      expect(text(sheet())).not.toContain('#41');
      expect(text(sheet())).not.toContain('harbor');
      expect(text(sheet())).not.toContain('fix-x');
    } finally {
      vi.useRealTimers();
    }
  });

  it('drops everything when the key is lost, also while a newer refresh is still out', async () => {
    vi.useFakeTimers();
    try {
      const f = feedOf({ conn: 'live', snapshot: snap(1) });
      // 1: answers at once. 2: answers 401 only after 3 started. 3: answers
      // with the list after that 401.
      const list = (): LeftoversLoad => ({ ok: true, leftovers: ready([item()]) });
      const answers: (() => Promise<LeftoversLoad>)[] = [
        async () => list(),
        () => new Promise((done) => setTimeout(() => done({ ok: false, kind: 'unauthorized' }), 90_000)),
        () => new Promise((done) => setTimeout(() => done(list()), 60_000)),
      ];
      let n = 0;
      r = render(App, { feed: f.feed, actions: recordActions().actions, leftovers: { load: () => answers[Math.min(n++, 2)]() } });
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      expect(text(sheet())).toContain('#41');
      await vi.advanceTimersByTimeAsync(60_000); // 2 starts
      await vi.advanceTimersByTimeAsync(60_000); // 3 starts
      expect(n).toBe(3);
      expect(text(sheet())).toContain('#41');
      await vi.advanceTimersByTimeAsync(30_000); // 2 answers: the key is lost
      expect(text(sheet()!.querySelector('[role=alert]'))).toContain('lost its key');
      expect(text(sheet())).not.toContain('#41');
      await vi.advanceTimersByTimeAsync(30_000); // 3 answers with the list: dropped
      expect(text(sheet()!.querySelector('[role=alert]'))).toContain('lost its key');
      expect(text(sheet())).not.toContain('#41');
    } finally {
      vi.useRealTimers();
    }
  });

  it('goes at once when Catch-up finds the key lost, and loads nothing more', async () => {
    vi.useFakeTimers();
    try {
      let lost = false;
      const cu: CatchupClient = {
        load: async (): Promise<CatchupLoad> => (lost ? { ok: false, kind: 'unauthorized' } : { ok: false, kind: 'failed', message: 'sitboard did not answer' }),
        markRead: async () => ({ ok: true }),
      } as unknown as CatchupClient;
      const c = app(1, [{ ok: true, leftovers: ready([item()]) }], cu);
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      expect(text(sheet())).toContain('#41');
      expect(c.loads()).toBe(1);
      lost = true;
      await vi.advanceTimersByTimeAsync(59_945); // Catch-up's next poll: 401
      expect(sheet()).toBeNull();
      expect(link()).toBeNull();
      await vi.advanceTimersByTimeAsync(180_000);
      expect(c.loads()).toBe(1);
      expect(document.body.textContent).not.toContain('#41');
    } finally {
      vi.useRealTimers();
    }
  });

  it('goes when an older Catch-up load answers 401 after a newer one started, and stays gone', async () => {
    vi.useFakeTimers();
    try {
      // 1: at once. 2 (at 60 s): 401 only at 150 s, after 3 started.
      // 3 (at 120 s): a plain failure at 200 s, after that 401.
      const failed = (): CatchupLoad => ({ ok: false, kind: 'failed', message: 'sitboard did not answer' });
      const answers: (() => Promise<CatchupLoad>)[] = [
        async () => failed(),
        () => new Promise((done) => setTimeout(() => done({ ok: false, kind: 'unauthorized' }), 90_000)),
        () => new Promise((done) => setTimeout(() => done(failed()), 80_000)),
      ];
      let n = 0;
      const cu = { load: () => answers[Math.min(n++, 2)](), markRead: async () => ({ ok: true }) } as unknown as CatchupClient;
      const c = app(1, [{ ok: true, leftovers: ready([item()]) }], cu);
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      expect(text(sheet())).toContain('#41');
      await vi.advanceTimersByTimeAsync(120_000); // 2 and 3 are out
      expect(n).toBe(3);
      expect(sheet()).not.toBeNull();
      await vi.advanceTimersByTimeAsync(30_000); // 2 answers 401
      expect(sheet()).toBeNull();
      expect(link()).toBeNull();
      await vi.advanceTimersByTimeAsync(60_000); // 3 answers: the lost key stays
      expect(link()).toBeNull();
      const loads = c.loads();
      await vi.advanceTimersByTimeAsync(180_000);
      expect(c.loads()).toBe(loads);
      expect(n).toBe(3); // Catch-up asks nothing more either
    } finally {
      vi.useRealTimers();
    }
  });

  it('shows paths and branch names exactly, and the clone a branch is in', async () => {
    const parts: LeftoverPart[] = [
      { kind: 'worktree', path: '~/projects/harbor/.worktrees/fix  x', branch: '', cardId: '', name: '', ignored: 0 },
      { kind: 'branch', path: '~/projects/harbor', branch: 'fix\u200bx ', cardId: '', name: '', ignored: 0 },
      { kind: 'remoteBranch', path: '', branch: 'fix\u202ex', cardId: '', name: '', ignored: 0 },
    ];
    const twin = item({ projectId: 'p_000000000002', parts: [{ kind: 'branch', path: '~/work/harbor', branch: 'fixx', cardId: '', name: '', ignored: 0 }] });
    app(2, [{ ok: true, leftovers: ready([item({ parts }), twin]) }]);
    await settle();
    await open();
    const [a, b] = [...sheet()!.querySelectorAll('section.pr')];
    const vals = [...a.querySelectorAll('.v')].map((x) => x.textContent);
    expect(vals).toEqual(['~/projects/harbor/.worktrees/fix  x', 'fix\\u{200b}x\\x20', 'branch fix\\u{202e}x (opens in a new tab) still on GitHub']);
    expect(a.querySelector('.where')!.textContent).toBe('in ~/projects/harbor');
    expect(b.querySelector('.v')!.textContent).toBe('fixx');
    expect(b.querySelector('.where')!.textContent).toBe('in ~/work/harbor');
    // shown as written: repeated spaces are not folded when drawn
    for (const el of [...sheet()!.querySelectorAll<HTMLElement>('.v, .where')]) expect(getComputedStyle(el).whiteSpace).toBe('pre-wrap');
  });

  it('says a worktree waits for its session, warns about ignored files, and has nothing to copy when the row has no lines', async () => {
    const waiting = item({
      waiting: true,
      ownSession: true,
      parts: [
        { kind: 'session', path: '', branch: '', cardId: 'claude:a', name: 'sample-agent', ignored: 0, idleSince: '2026-11-15T10:00:00Z' },
        { kind: 'worktree', path: '~/projects/harbor/.worktrees/fix-x', branch: '', cardId: '', name: '', ignored: 3 },
        ...item().parts,
      ],
    });
    const remote = item({ pullRequest: { ...item().pullRequest, number: 29, url: 'https://github.com/example-org/example-repo/pull/29' }, parts: [{ kind: 'remoteBranch', path: '', branch: 'gone-x', cardId: '', name: '', ignored: 0 }] });
    app(2, [{ ok: true, leftovers: ready([waiting, remote], { held: [{ reason: 'inUse', count: 1 }], partial: true }) }]);
    await settle();
    await open();
    const [a, b] = [...sheet()!.querySelectorAll('section.pr')];
    expect(text(a.querySelector('.verdict'))).toBe('merged · nothing uncommitted · in use by its session');
    expect(text(a.querySelector('.warn-ign'))).toBe('It holds 3 git-ignored files or folders (such as .env or node_modules).');
    expect(text(a)).toContain('~/projects/harbor/.worktrees/fix-x');
    expect(text(a)).toContain('sample-agent');
    expect(text(b)).toContain('branch gone-x (opens in a new tab) still on GitHub');
    expect(text(b.querySelector('.verdict'))).toBe('merged · branch still on GitHub');
    expect(b.querySelector<HTMLAnchorElement>('a.num')!.href).toMatch(/\/pull\/29$/);
    // Rows without lines: no command, no copy button, no instruction.
    expect(sheet()!.querySelector('code')).toBeNull();
    expect(sheet()!.querySelector('button.copy')).toBeNull();
    expect([...sheet()!.querySelectorAll('button')].map((x) => text(x))).toEqual(['CloseEsc']);
    expect(text(sheet())).not.toMatch(/\bgit \w|\/exit|sitboard leftovers|safe|remov(e|ing) it|copy/i);
    expect(text(sheet())).toContain('Held back: 1 not listed: 1 is in use.');
    expect(text(sheet())).toContain('may be incomplete');
    expect(text(sheet())).toContain('sitboard sees only your own processes');
  });

  it('offers the remove command on a safe row, copied with one button', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText } });
    app(1, [{ ok: true, leftovers: ready([safeRow()]) }]);
    await settle();
    await open();
    expect(text(sheet()!.querySelector('.sub'))).toBe('merged work still on this machine · nothing is deleted from this page');
    const row = sheet()!.querySelector('section.pr')!;
    expect([...row.querySelectorAll('code')].map((c) => c.textContent)).toEqual([CMD]);
    expect(row.querySelector('.why')).toBeNull();
    const copy = row.querySelector<HTMLButtonElement>('button.copy')!;
    expect(text(copy)).toBe('Copy remove command');
    copy.click();
    await settle();
    expect(writeText).toHaveBeenCalledWith(CMD);
    expect(text(copy)).toBe('Copied');
    expect(text(row.querySelector('[role="status"]'))).toBe('Copied to the clipboard');
  });

  it('selects the line when the clipboard is refused', async () => {
    vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText: () => Promise.reject(new Error('denied')) } });
    app(1, [{ ok: true, leftovers: ready([gitRow()]) }]);
    await settle();
    await open();
    const row = sheet()!.querySelector('section.pr')!;
    row.querySelectorAll<HTMLButtonElement>('button.copy')[1].click();
    await settle();
    expect(window.getSelection()!.toString()).toBe(BR);
    expect(text(row.querySelectorAll('button.copy')[1])).toBe('Selected line 2');
    expect(text(row.querySelectorAll('button.copy')[0])).toBe('Copy line 1');
    expect(text(row.querySelector('[role="status"]'))).toBe('Selected; copy it with your keyboard');
  });

  it('says why a row has no remove command and offers its plain git lines, one button each', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText } });
    app(2, [{ ok: true, leftovers: ready([gitRow(), gitRow({ notSafe: 'noCommand', gitLines: [] })]) }]);
    await settle();
    await open();
    const [a, b] = [...sheet()!.querySelectorAll('section.pr')];
    expect(text(a.querySelector('.why'))).toBe('No remove command: its worktree holds 412 git-ignored entries.');
    expect([...a.querySelectorAll('code')].map((c) => c.textContent)).toEqual([WT, BR]);
    const buttons = [...a.querySelectorAll<HTMLButtonElement>('button.copy')];
    expect(buttons.map((x) => text(x))).toEqual(['Copy line 1', 'Copy line 2']);
    buttons[1].click();
    await settle();
    expect(writeText).toHaveBeenCalledWith(BR);
    expect(text(buttons[1])).toBe('Copied line 2');
    expect(text(buttons[0])).toBe('Copy line 1');
    // a reason and no line it can write: the reason only
    expect(text(b.querySelector('.why'))).toBe('No remove command: sitboard cannot write its own command for it.');
    expect(b.querySelector('code')).toBeNull();
    expect(b.querySelector('button.copy')).toBeNull();
  });

  it('hides the lines to copy while the list could not refresh, and shows them again once it loads', async () => {
    vi.useFakeTimers();
    try {
      app(2, [
        { ok: true, leftovers: ready([safeRow(), gitRow()]) },
        { ok: false, kind: 'failed', message: 'sitboard did not answer' },
        { ok: true, leftovers: ready([safeRow(), gitRow()]) },
      ]);
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      expect(sheet()!.querySelectorAll('code')).toHaveLength(3);
      await vi.advanceTimersByTimeAsync(60_000); // the refresh fails
      expect(text(sheet()!.querySelector('[role=alert]'))).toContain('This is the list as it was, without its lines to copy until it loads again.');
      expect(sheet()!.querySelector('code')).toBeNull();
      expect(sheet()!.querySelector('button.copy')).toBeNull();
      expect(sheet()!.querySelector('.why')).toBeNull();
      expect(text(sheet())).toContain('#41'); // the list stays
      await vi.advanceTimersByTimeAsync(60_000); // it loads again
      expect(sheet()!.querySelectorAll('code')).toHaveLength(3);
    } finally {
      vi.useRealTimers();
    }
  });

  it('links a branch still on GitHub to its page there, in a new tab', async () => {
    app(1, [{ ok: true, leftovers: ready([item({ parts: [remotePart('worker-a/fix x')] })]) }]);
    await settle();
    await open();
    const a = sheet()!.querySelector<HTMLAnchorElement>('.part a')!;
    expect(a.href).toBe('https://github.com/example-org/example-repo/tree/worker-a/fix%20x');
    expect(a.target).toBe('_blank');
    expect(a.rel).toBe('noopener noreferrer');
    expect(text(a)).toBe('worker-a/fix x (opens in a new tab)');
    expect(text(sheet()!.querySelector('.part .v'))).toBe('branch worker-a/fix x (opens in a new tab) still on GitHub');
    // no address it can trust for the pull request: no link for its branch either
    r!.destroy();
    app(1, [{ ok: true, leftovers: ready([item({ pullRequest: { ...item().pullRequest, url: 'https://github.com/other-org/other-repo/pull/41' }, parts: [remotePart()] })]) }]);
    await settle();
    await open();
    expect(sheet()!.querySelector('.part a')).toBeNull();
    expect(text(sheet()!.querySelector('.part .v'))).toBe('branch fix-x still on GitHub');
  });

  it('gives every row its own identity: the same pull request in two clones, the same number in two repositories', async () => {
    const other = { ...item().pullRequest, repo: 'example-org/other-repo', url: 'https://github.com/example-org/other-repo/pull/41' };
    const twin = item({ projectId: 'p_000000000002' });
    app(3, [{ ok: true, leftovers: ready([item(), twin, item({ pullRequest: other })]) }]);
    await settle();
    await open();
    const rows = [...sheet()!.querySelectorAll('section.pr')];
    expect(rows).toHaveLength(3);
    const ids = rows.map((r) => r.querySelector('h3')!.id);
    expect(new Set(ids).size).toBe(3);
    rows.forEach((r, i) => expect(r.getAttribute('aria-labelledby')).toBe(ids[i]));
    expect(rows.map((r) => r.querySelector('a.num')!.getAttribute('href'))).toEqual([
      'https://github.com/example-org/example-repo/pull/41',
      'https://github.com/example-org/example-repo/pull/41',
      'https://github.com/example-org/other-repo/pull/41',
    ]);
  });

  it('says why it is empty: off without GitHub, or a load that failed', async () => {
    app(1, [{ ok: true, leftovers: { state: 'off', items: [], held: [], partial: false, gitlabGenerations: {} } }]);
    await settle();
    await open();
    expect(text(sheet())).toContain('--no-github');
    r!.destroy();
    app(1, [{ ok: false, kind: 'failed', message: 'sitboard did not answer' }]);
    await settle();
    await open();
    expect(text(sheet()!.querySelector('[role=alert]'))).toContain('Could not load leftovers: sitboard did not answer.');
  });
});

describe('the GitLab generations (#160 review 3: 4)', () => {
  const A = 'gitlab.example.com';
  const B = 'second.example.com';
  /** !n on GitLab site host. */
  const glAt = (host: string, n: number, over: Partial<Leftover> = {}): Leftover =>
    glItem({ pullRequest: { ...glItem().pullRequest, host, number: n, url: `https://${host}/example-group/example-project/-/merge_requests/${n}` }, ...over });
  const nums = (l: Leftovers | null) => l!.items.map((it) => it.pullRequest.number);

  it('readLeftovers keeps the string generations of the list, and none when absent or malformed', () => {
    const read = (g: unknown) => readLeftovers({ state: 'ready', items: [], held: [], partial: false, gitlabGenerations: g })?.gitlabGenerations;
    expect(read({ [A]: 'run.0.3', [B]: 4, '': 'run.0.1' })).toEqual({ [A]: 'run.0.3' });
    expect(read(undefined)).toEqual({});
    expect(read(['run.0.3'])).toEqual({});
    expect(read('run.0.3')).toEqual({});
    expect(readLeftovers({ state: 'ready', items: [], held: [], partial: false })?.gitlabGenerations).toEqual({});
    // Only a site's own entry counts, never one an object inherits.
    expect(generationOf({}, 'constructor')).toBeUndefined();
    expect(generationOf({ [A]: 'run.0.3' }, A)).toBe('run.0.3');
  });

  it("a site read under another login than the snapshot's shows none of its rows, and the list may be incomplete; other sites stay", async () => {
    let gens: Record<string, string> = { [A]: 'run.0.1', [B]: 'run.0.1' };
    const loads: LeftoversLoad[] = [
      { ok: true, leftovers: ready([item(), glAt(A, 5), glAt(B, 6)], { gitlabGenerations: { [A]: 'run.0.0', [B]: 'run.0.1' } }) }, // A older
      { ok: true, leftovers: ready([item(), glAt(A, 5), glAt(B, 6)], { gitlabGenerations: { [A]: 'run.0.2', [B]: 'run.0.1' } }) }, // A newer
      { ok: true, leftovers: ready([item(), glAt(A, 5), glAt(B, 6)], { gitlabGenerations: { [B]: 'run.0.1' } }) }, // A not asked
      { ok: true, leftovers: ready([item(), glAt(B, 6)], { gitlabGenerations: { [A]: 'run.0.0', [B]: 'run.0.1' } }) }, // nothing from A, under an old login
      { ok: true, leftovers: ready([item(), glAt('third.example.com', 7), glAt(B, 6)], { gitlabGenerations: { [B]: 'run.0.1' } }) }, // a site neither has
      { ok: true, leftovers: ready([item(), glAt(A, 5), glAt(B, 6)], { gitlabGenerations: { [A]: 'run.0.1', [B]: 'run.0.1' } }) },
    ];
    const lo = new LeftoversState(() => ({ load: async () => loads.shift()! }), () => gens);
    for (const want of [[41, 6], [41, 6], [41, 6], [41, 6], [41, 6], [41, 5, 6]]) {
      await lo.refresh();
      expect(nums(lo.data)).toEqual(want);
      expect(lo.data!.partial).toBe(want.length === 2);
    }
    gens = { [A]: 'run.0.2', [B]: 'run.0.1' };
    expect(lo.data!.items.length).toBe(3); // until revoked is called
  });

  it("revoked drops for good the rows of each site whose generation moved, says the list may be incomplete, and loads again at once", async () => {
    const answers: ((l: LeftoversLoad) => void)[] = [];
    let gens: Record<string, string> = { [A]: 'run.0.1', [B]: 'run.0.1' };
    const lo = new LeftoversState(() => ({ load: () => new Promise<LeftoversLoad>((res) => answers.push(res)) }), () => gens);
    const first = lo.refresh();
    answers[0]({ ok: true, leftovers: ready([item(), glAt(A, 5), glAt(B, 6)], { gitlabGenerations: { ...gens } }) });
    await first;
    const late = lo.refresh(); // made under the old login
    gens = { [B]: 'run.0.1' }; // A's login went
    lo.revoked();
    expect(nums(lo.data)).toEqual([41, 6]);
    expect(lo.data!.partial).toBe(true);
    expect(answers.length).toBe(3); // loaded again
    answers[1]({ ok: true, leftovers: ready([item(), glAt(A, 5), glAt(B, 6)], { gitlabGenerations: { [A]: 'run.0.1', [B]: 'run.0.1' } }) });
    await late;
    expect(nums(lo.data)).toEqual([41, 6]); // the answer out was dropped
    // A back under a new login: what was dropped stays dropped.
    gens = { [A]: 'run.0.2', [B]: 'run.0.1' };
    lo.revoked();
    expect(nums(lo.data)).toEqual([41, 6]);
    expect(answers.length).toBe(4);
  });

  it('a stale generation takes the held counts with it, until a current answer brings them back (#188 final check: 6)', async () => {
    const answers: ((l: LeftoversLoad) => void)[] = [];
    let gens: Record<string, string> = { [A]: 'run.0.1' };
    const lo = new LeftoversState(() => ({ load: () => new Promise<LeftoversLoad>((res) => answers.push(res)) }), () => gens);
    const held = [{ reason: 'stash' as const, count: 2 }];
    const first = lo.refresh();
    answers[0]({ ok: true, leftovers: ready([item(), glAt(A, 5)], { held, gitlabGenerations: { [A]: 'run.0.1' } }) });
    await first;
    expect(lo.data!.held).toEqual(held);
    gens = {}; // A's login went
    lo.revoked();
    expect(lo.data!.held).toEqual([]);
    expect(lo.data!.partial).toBe(true);
    answers[1]({ ok: false, kind: 'failed', message: 'no answer' });
    await settle();
    expect(lo.data!.held).toEqual([]); // a failed reload keeps them gone
    // An answer read under the old login, after it went: no held counts either.
    const stale = lo.refresh();
    answers[2]({ ok: true, leftovers: ready([item()], { held, gitlabGenerations: { [A]: 'run.0.1' } }) });
    await stale;
    expect(lo.data!.held).toEqual([]);
    const current = lo.refresh();
    answers[3]({ ok: true, leftovers: ready([item()], { held }) });
    await current;
    expect(lo.data!.held).toEqual(held);
  });

  it('forget says the list may be incomplete when it drops a row', async () => {
    const lo = new LeftoversState(() => ({ load: async () => ({ ok: true, leftovers: ready([item(), glItem()], { gitlabGenerations: { [A]: 'run.0.1' } }) }) }), () => ({ [A]: 'run.0.1' }));
    await lo.refresh();
    lo.forget((it) => it.pullRequest.forge !== 'gitlab');
    expect(lo.data!.partial).toBe(true);
  });

  it('a logout and the same login again on one site, seen only as a later snapshot, takes its rows away through a failed refresh, and leaves the other site\'s', async () => {
    vi.useFakeTimers();
    try {
      const glSnap = (gens: Record<string, string>, partial = false) =>
        snapshot([card({ id: 'claude:a' })], [project(P, 'harbor')], { leftovers: summary({ items: 2, partial }), gitlabHosts: [A, B], gitlabGenerations: gens });
      const f = feedOf({ conn: 'live', snapshot: glSnap({ [A]: 'run.0.1', [B]: 'run.0.1' }) });
      const c = client([
        {
          ok: true,
          leftovers: ready(
            [glAt(A, 5, { parts: [{ kind: 'branch', path: '', branch: 'private-gl-branch', cardId: '', name: '', ignored: 0 }] }), glAt(B, 6, { parts: [{ kind: 'branch', path: '', branch: 'second-gl-branch', cardId: '', name: '', ignored: 0 }] })],
            { gitlabGenerations: { [A]: 'run.0.1', [B]: 'run.0.1' } },
          ),
        },
        { ok: false, kind: 'failed', message: 'sitboard did not answer' },
      ]);
      r = render(App, { feed: f.feed, actions: recordActions().actions, leftovers: c.client });
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      expect(text(sheet())).toContain('private-gl-branch');
      expect(text(sheet())).toContain('second-gl-branch');
      // The host is listed all along: only its generation says the login went and came back.
      f.push({ conn: 'live', snapshot: glSnap({ [A]: 'run.0.3', [B]: 'run.0.1' }, true) });
      await vi.advanceTimersByTimeAsync(50); // the refresh it starts at once fails
      expect(c.loads()).toBe(2);
      expect(text(sheet())).not.toContain('private-gl-branch');
      expect(text(sheet())).not.toContain('!5');
      expect(text(sheet())).toContain('second-gl-branch');
      expect(text(sheet())).not.toContain('Nothing left over');
    } finally {
      vi.useRealTimers();
    }
  });

  it('a new site in the snapshot drops nothing and loads nothing', async () => {
    vi.useFakeTimers();
    try {
      const glSnap = (gens: Record<string, string>) =>
        snapshot([card({ id: 'claude:a' })], [project(P, 'harbor')], { leftovers: summary({ items: 1 }), gitlabHosts: [A, B], gitlabGenerations: gens });
      const f = feedOf({ conn: 'live', snapshot: glSnap({ [A]: 'run.0.1' }) });
      const c = client([{ ok: true, leftovers: ready([glAt(A, 5)], { gitlabGenerations: { [A]: 'run.0.1' } }) }]);
      r = render(App, { feed: f.feed, actions: recordActions().actions, leftovers: c.client });
      await vi.advanceTimersByTimeAsync(10);
      link()!.click();
      await vi.advanceTimersByTimeAsync(50);
      f.push({ conn: 'live', snapshot: glSnap({ [A]: 'run.0.1', [B]: 'run.0.1' }) });
      await vi.advanceTimersByTimeAsync(50);
      expect(c.loads()).toBe(1);
      expect(text(sheet())).toContain('!5');
      expect(text(sheet())).not.toContain('may be incomplete');
    } finally {
      vi.useRealTimers();
    }
  });

  it('a GitLab row of a host the snapshot does not list leaves the list one that may be incomplete', async () => {
    const f = feedOf({ conn: 'live', snapshot: snapshot([card({ id: 'claude:a' })], [project(P, 'harbor')], { leftovers: summary(1), gitlabHosts: [] }) });
    r = render(App, { feed: f.feed, actions: recordActions().actions, leftovers: client([{ ok: true, leftovers: ready([glItem()]) }]).client });
    await settle();
    link()!.click();
    await settle();
    expect(text(sheet())).not.toContain('!5');
    expect(text(sheet())).not.toContain('Nothing left over');
    expect(text(sheet())).toContain('Nothing to list');
  });
});
